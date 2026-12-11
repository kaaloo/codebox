package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/plugins"
)

const manualSelectSentinel = "__codebox_manual_entry__"

// FieldPromptResult separates non-secret plugin configuration fields from
// sensitive FieldSecret inputs so raw secrets can never be serialized into
// settings.json or .codebox/project.json.
type FieldPromptResult struct {
	Config  map[string]any
	Secrets map[string]string
}

// ConfigJSON encodes only the non-secret Config map into canonical JSON,
// double-checking that no secret-suggestive keys appear. Returns nil when
// no non-secret fields were collected.
func (r FieldPromptResult) ConfigJSON() (json.RawMessage, error) {
	if len(r.Config) == 0 {
		return nil, nil
	}
	if err := core.CheckNoSecretFields("configuration de plugin", r.Config, false); err != nil {
		return nil, err
	}
	data, err := json.Marshal(r.Config)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// FieldPromptOptions configures the declarative plugin field and picker
// renderers. Zero values fall back to the process streams and wizardHuhFn().
type FieldPromptOptions struct {
	IncludeAdvanced bool
	Existing        map[string]any
	UseHuh          *bool
	In              io.Reader
	// Reader optionally supplies a shared *bufio.Reader across multiple
	// line-mode prompts. When nil, line-mode reads directly from In (or
	// os.Stdin) without read-ahead buffering so consecutive prompts sharing an
	// unbuffered reader never lose unread lines.
	Reader         *bufio.Reader
	Out            io.Writer
	Err            io.Writer
	ReadSecretLine func(label string) (string, error)
}

func (o FieldPromptOptions) useHuh() bool {
	if o.UseHuh != nil {
		return *o.UseHuh
	}
	return wizardHuhFn()
}

func (o FieldPromptOptions) in() io.Reader {
	if o.In != nil {
		return o.In
	}
	return os.Stdin
}

func (o FieldPromptOptions) lineInput() io.Reader {
	if o.Reader != nil {
		return o.Reader
	}
	return o.in()
}

func (o FieldPromptOptions) out() io.Writer {
	if o.Out != nil {
		return o.Out
	}
	return os.Stdout
}

func (o FieldPromptOptions) errOut() io.Writer {
	if o.Err != nil {
		return o.Err
	}
	return os.Stderr
}

// PromptPluginFields renders a plugin's declarative FieldSpecs in either Huh
// interactive mode or line-mode fallback, validating every input and routing
// FieldSecret entries strictly into FieldPromptResult.Secrets.
func PromptPluginFields(ctx context.Context, meta plugins.PluginMeta, fields []plugins.FieldSpec, opts FieldPromptOptions) (FieldPromptResult, error) {
	res := FieldPromptResult{
		Config:  map[string]any{},
		Secrets: map[string]string{},
	}

	active := make([]plugins.FieldSpec, 0, len(fields))
	for _, f := range fields {
		if f.Advanced && !opts.IncludeAdvanced {
			continue
		}
		active = append(active, f)
	}
	if len(active) == 0 {
		if notice := strings.TrimSpace(meta.TrustNotice); notice != "" {
			if err := showPluginTrustNotice(meta.DisplayName, notice, opts); err != nil {
				return FieldPromptResult{}, err
			}
		}
		return res, nil
	}

	if opts.useHuh() {
		return promptPluginFieldsHuh(ctx, meta, active, opts)
	}
	return promptPluginFieldsLine(ctx, meta, active, opts)
}

func showPluginTrustNotice(displayName, notice string, opts FieldPromptOptions) error {
	if opts.useHuh() {
		title := displayName
		if title == "" {
			title = "Avertissement de sécurité"
		}
		note := huh.NewNote().
			Title(title).
			Description(notice).
			Next(true).
			NextLabel("Continuer")
		return huhRun(huh.NewForm(huh.NewGroup(note)))
	}
	_, _ = fmt.Fprintf(opts.errOut(), "Attention (%s) : %s\n", displayName, notice)
	return nil
}

func resolveSelectOptions(ctx context.Context, f plugins.FieldSpec, currentVal string, errOut io.Writer) ([]plugins.FieldOption, bool) {
	seen := make(map[string]bool, len(f.Options)+1)
	merged := make([]plugins.FieldOption, 0, len(f.Options)+1)
	for _, opt := range f.Options {
		if opt.Value == "" || seen[opt.Value] {
			continue
		}
		seen[opt.Value] = true
		merged = append(merged, opt)
	}
	allowManual := false
	if f.Discover != nil {
		allowManual = true
		discovered, err := f.Discover(ctx)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "Attention : détection automatique indisponible pour %s (%v) ; saisie manuelle disponible.\n", f.Label, err)
		} else {
			for _, opt := range discovered {
				if opt.Value == "" || seen[opt.Value] {
					continue
				}
				seen[opt.Value] = true
				merged = append(merged, opt)
			}
		}
	}
	current := strings.TrimSpace(currentVal)
	if allowManual && current != "" && !seen[current] && (f.Validate == nil || f.Validate(current) == nil) {
		merged = append([]plugins.FieldOption{{
			Value:       current,
			Label:       current,
			Description: "valeur actuelle",
		}}, merged...)
	}
	return merged, allowManual
}

func initialFieldValue(f plugins.FieldSpec, existing map[string]any) any {
	if f.Kind == plugins.FieldSecret {
		return ""
	}
	if existing != nil {
		if v, ok := existing[f.Key]; ok && v != nil {
			return v
		}
	}
	return f.Default
}

func formatFieldDefaultString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func initialFieldBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		lower := strings.ToLower(strings.TrimSpace(b))
		return lower == "true" || lower == "1" || lower == "o" || lower == "oui"
	default:
		return false
	}
}

func validateStringField(f plugins.FieldSpec, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if f.Required {
			return "", fmt.Errorf("le champ %q est requis", f.Label)
		}
		return "", nil
	}
	if f.Validate != nil {
		if err := f.Validate(trimmed); err != nil {
			return "", err
		}
	}
	return trimmed, nil
}

func validateIntField(f plugins.FieldSpec, raw string) (int, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if f.Required {
			return 0, false, fmt.Errorf("le champ %q est requis", f.Label)
		}
		return 0, false, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, false, fmt.Errorf("nombre entier attendu pour %q", f.Label)
	}
	if f.Validate != nil {
		if err := f.Validate(n); err != nil {
			return 0, false, err
		}
	}
	return n, true, nil
}

func promptPluginFieldsHuh(ctx context.Context, meta plugins.PluginMeta, fields []plugins.FieldSpec, opts FieldPromptOptions) (FieldPromptResult, error) {
	res := FieldPromptResult{
		Config:  map[string]any{},
		Secrets: map[string]string{},
	}

	if notice := strings.TrimSpace(meta.TrustNotice); notice != "" {
		if err := showPluginTrustNotice(meta.DisplayName, notice, opts); err != nil {
			return FieldPromptResult{}, err
		}
	}

	for _, f := range fields {
		initVal := initialFieldValue(f, opts.Existing)
		switch f.Kind {
		case plugins.FieldBool:
			val := initialFieldBool(initVal)
			confirm := huh.NewConfirm().
				Title(f.Label).
				Description(f.Description).
				Affirmative("Oui").
				Negative("Non").
				Value(&val)
			if err := huhRun(huh.NewForm(huh.NewGroup(confirm))); err != nil {
				return FieldPromptResult{}, err
			}
			if f.Validate != nil {
				if err := f.Validate(val); err != nil {
					return FieldPromptResult{}, err
				}
			}
			res.Config[f.Key] = val

		case plugins.FieldInt:
			raw := formatFieldDefaultString(initVal)
			spec := f
			input := huh.NewInput().
				Title(f.Label).
				Description(f.Description).
				Value(&raw).
				Validate(func(s string) error {
					_, _, err := validateIntField(spec, s)
					return err
				})
			if err := huhRun(huh.NewForm(huh.NewGroup(input))); err != nil {
				return FieldPromptResult{}, err
			}
			if n, set, err := validateIntField(spec, raw); err != nil {
				return FieldPromptResult{}, err
			} else if set {
				res.Config[f.Key] = n
			}

		case plugins.FieldSecret:
			var secret string
			spec := f
			desc := f.Description
			if desc == "" {
				desc = "Saisie masquée. Le secret est enregistré dans le trousseau, jamais dans un fichier JSON."
			}
			input := huh.NewInput().
				Title(f.Label).
				Description(desc).
				EchoMode(huh.EchoModePassword).
				Value(&secret).
				Validate(func(s string) error {
					_, err := validateStringField(spec, s)
					return err
				})
			if err := huhRun(huh.NewForm(huh.NewGroup(input))); err != nil {
				return FieldPromptResult{}, err
			}
			cleaned, err := validateStringField(spec, secret)
			if err != nil {
				return FieldPromptResult{}, err
			}
			if cleaned != "" {
				res.Secrets[f.Key] = cleaned
			}

		case plugins.FieldSelect:
			initial := strings.TrimSpace(formatFieldDefaultString(initVal))
			options, allowManual := resolveSelectOptions(ctx, f, initial, opts.errOut())
			if len(options) == 0 {
				val, err := promptTextFieldHuh(f, initial)
				if err != nil {
					return FieldPromptResult{}, err
				}
				if val != "" {
					res.Config[f.Key] = val
				}
				continue
			}
			chosen := initial
			huhOpts := make([]huh.Option[string], 0, len(options)+1)
			matchedDefault := false
			for _, opt := range options {
				label := opt.Label
				if label == "" {
					label = opt.Value
				}
				if opt.Description != "" {
					label = label + " — " + opt.Description
				}
				huhOpts = append(huhOpts, huh.NewOption(label, opt.Value))
				if opt.Value == chosen {
					matchedDefault = true
				}
			}
			if allowManual {
				huhOpts = append(huhOpts, huh.NewOption("Saisir une autre valeur…", manualSelectSentinel))
			}
			if !matchedDefault {
				chosen = options[0].Value
			}
			sel := huh.NewSelect[string]().
				Title(f.Label).
				Description(f.Description).
				Options(huhOpts...).
				Value(&chosen)
			if err := huhRun(huh.NewForm(huh.NewGroup(sel))); err != nil {
				return FieldPromptResult{}, err
			}
			if chosen == manualSelectSentinel {
				val, err := promptTextFieldHuh(f, initial)
				if err != nil {
					return FieldPromptResult{}, err
				}
				if val != "" {
					res.Config[f.Key] = val
				}
				continue
			}
			cleaned, err := validateStringField(f, chosen)
			if err != nil {
				return FieldPromptResult{}, err
			}
			if cleaned != "" {
				res.Config[f.Key] = cleaned
			}

		default: // FieldString, FieldURL
			val, err := promptTextFieldHuh(f, formatFieldDefaultString(initVal))
			if err != nil {
				return FieldPromptResult{}, err
			}
			if val != "" {
				res.Config[f.Key] = val
			}
		}
	}

	return res, nil
}

func promptTextFieldHuh(f plugins.FieldSpec, initial string) (string, error) {
	raw := initial
	spec := f
	input := huh.NewInput().
		Title(f.Label).
		Description(f.Description).
		Value(&raw).
		Validate(func(s string) error {
			_, err := validateStringField(spec, s)
			return err
		})
	if err := huhRun(huh.NewForm(huh.NewGroup(input))); err != nil {
		return "", err
	}
	return validateStringField(spec, raw)
}

func promptPluginFieldsLine(ctx context.Context, meta plugins.PluginMeta, fields []plugins.FieldSpec, opts FieldPromptOptions) (FieldPromptResult, error) {
	res := FieldPromptResult{
		Config:  map[string]any{},
		Secrets: map[string]string{},
	}
	if notice := strings.TrimSpace(meta.TrustNotice); notice != "" {
		_, _ = fmt.Fprintf(opts.errOut(), "Attention (%s) : %s\n", meta.DisplayName, notice)
	}

	reader := opts.lineInput()
	useProcessStdin := opts.Reader == nil && opts.In == nil
	for _, f := range fields {
		initVal := initialFieldValue(f, opts.Existing)
		switch f.Kind {
		case plugins.FieldBool:
			val, err := promptBoolLine(reader, opts.out(), opts.errOut(), f, initialFieldBool(initVal))
			if err != nil {
				return FieldPromptResult{}, err
			}
			res.Config[f.Key] = val

		case plugins.FieldInt:
			n, set, err := promptIntLine(reader, opts.out(), opts.errOut(), f, formatFieldDefaultString(initVal))
			if err != nil {
				return FieldPromptResult{}, err
			}
			if set {
				res.Config[f.Key] = n
			}

		case plugins.FieldSecret:
			val, err := promptSecretLine(reader, opts.out(), opts.errOut(), f, useProcessStdin, opts.ReadSecretLine)
			if err != nil {
				return FieldPromptResult{}, err
			}
			if val != "" {
				res.Secrets[f.Key] = val
			}

		case plugins.FieldSelect:
			initial := strings.TrimSpace(formatFieldDefaultString(initVal))
			options, allowManual := resolveSelectOptions(ctx, f, initial, opts.errOut())
			if len(options) == 0 {
				val, err := promptStringLine(reader, opts.out(), opts.errOut(), f, initial)
				if err != nil {
					return FieldPromptResult{}, err
				}
				if val != "" {
					res.Config[f.Key] = val
				}
				continue
			}
			val, err := promptSelectLine(reader, opts.out(), opts.errOut(), f, options, allowManual, initial)
			if err != nil {
				return FieldPromptResult{}, err
			}
			if val != "" {
				res.Config[f.Key] = val
			}

		default: // FieldString, FieldURL
			val, err := promptStringLine(reader, opts.out(), opts.errOut(), f, formatFieldDefaultString(initVal))
			if err != nil {
				return FieldPromptResult{}, err
			}
			if val != "" {
				res.Config[f.Key] = val
			}
		}
	}
	return res, nil
}

const maxPromptLineBytes = 1 << 20

// readTrimmedLine reads a single newline-terminated line from r. When r is
// already a *bufio.Reader it reuses it directly; otherwise it reads byte-by-byte
// without read-ahead buffering so sequential prompts sharing an io.Reader never
// consume and discard subsequent lines.
func readTrimmedLine(r io.Reader) (string, bool, error) {
	if br, ok := r.(*bufio.Reader); ok {
		line, err := br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if line != "" {
					return strings.TrimSpace(line), true, nil
				}
				return "", true, io.EOF
			}
			return "", false, err
		}
		return strings.TrimSpace(line), false, nil
	}
	var b strings.Builder
	var buf [1]byte
	for {
		n, err := r.Read(buf[:])
		if n > 0 {
			if buf[0] == '\n' {
				return strings.TrimSpace(b.String()), false, nil
			}
			if b.Len() >= maxPromptLineBytes {
				return "", false, errors.New("ligne de saisie trop longue")
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if b.Len() > 0 {
					return strings.TrimSpace(b.String()), true, nil
				}
				return "", true, io.EOF
			}
			return "", false, err
		}
	}
}

func promptStringLine(reader io.Reader, out, errOut io.Writer, f plugins.FieldSpec, def string) (string, error) {
	if f.Description != "" {
		_, _ = fmt.Fprintln(out, f.Description)
	}
	for {
		if def != "" {
			_, _ = fmt.Fprintf(out, "%s [%s] : ", f.Label, def)
		} else {
			_, _ = fmt.Fprintf(out, "%s : ", f.Label)
		}
		raw, eof, err := readTrimmedLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) && def != "" {
				return validateStringField(f, def)
			}
			return "", fmt.Errorf("saisie interrompue pour %q : %w", f.Label, err)
		}
		if raw == "" {
			raw = def
		}
		val, verr := validateStringField(f, raw)
		if verr == nil {
			return val, nil
		}
		_, _ = fmt.Fprintf(errOut, "Entrée invalide : %v\n", verr)
		if eof {
			return "", verr
		}
	}
}

func promptIntLine(reader io.Reader, out, errOut io.Writer, f plugins.FieldSpec, def string) (int, bool, error) {
	if f.Description != "" {
		_, _ = fmt.Fprintln(out, f.Description)
	}
	for {
		if def != "" {
			_, _ = fmt.Fprintf(out, "%s [%s] : ", f.Label, def)
		} else {
			_, _ = fmt.Fprintf(out, "%s : ", f.Label)
		}
		raw, eof, err := readTrimmedLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) && def != "" {
				return validateIntField(f, def)
			}
			return 0, false, fmt.Errorf("saisie interrompue pour %q : %w", f.Label, err)
		}
		if raw == "" {
			raw = def
		}
		n, set, verr := validateIntField(f, raw)
		if verr == nil {
			return n, set, nil
		}
		_, _ = fmt.Fprintf(errOut, "Entrée invalide : %v\n", verr)
		if eof {
			return 0, false, verr
		}
	}
}

func promptBoolLine(reader io.Reader, out, errOut io.Writer, f plugins.FieldSpec, def bool) (bool, error) {
	if f.Description != "" {
		_, _ = fmt.Fprintln(out, f.Description)
	}
	hint := "o/N"
	if def {
		hint = "O/n"
	}
	for {
		_, _ = fmt.Fprintf(out, "%s (%s) : ", f.Label, hint)
		raw, eof, err := readTrimmedLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if f.Validate != nil {
					if verr := f.Validate(def); verr != nil {
						return false, verr
					}
				}
				return def, nil
			}
			return false, fmt.Errorf("saisie interrompue pour %q : %w", f.Label, err)
		}
		var val bool
		switch strings.ToLower(raw) {
		case "":
			val = def
		case "o", "oui", "y", "yes", "1", "true":
			val = true
		case "n", "non", "no", "0", "false":
			val = false
		default:
			_, _ = fmt.Fprintln(errOut, "Répondez par o (oui) ou n (non).")
			if eof {
				return false, fmt.Errorf("réponse booléenne invalide pour %q", f.Label)
			}
			continue
		}
		if f.Validate != nil {
			if verr := f.Validate(val); verr != nil {
				_, _ = fmt.Fprintf(errOut, "Entrée invalide : %v\n", verr)
				if eof {
					return false, verr
				}
				continue
			}
		}
		return val, nil
	}
}

func promptSecretLine(reader io.Reader, out, errOut io.Writer, f plugins.FieldSpec, useProcessStdin bool, customRead func(string) (string, error)) (string, error) {
	if f.Description != "" {
		_, _ = fmt.Fprintln(out, f.Description)
	}
	for {
		var raw string
		var eof bool
		var err error
		if customRead != nil {
			raw, err = customRead(f.Label)
			if err != nil {
				return "", err
			}
		} else {
			_, _ = fmt.Fprintf(out, "%s (saisie masquée lorsque le terminal le permet) : ", f.Label)
			if useProcessStdin && isTTY() {
				raw, err = readPassword()
				_, _ = fmt.Fprintln(out)
				if err != nil {
					return "", err
				}
			} else {
				raw, eof, err = readTrimmedLine(reader)
				if err != nil {
					return "", fmt.Errorf("saisie interrompue pour %q : %w", f.Label, err)
				}
			}
		}
		val, verr := validateStringField(f, raw)
		if verr == nil {
			return val, nil
		}
		_, _ = fmt.Fprintf(errOut, "Entrée invalide : %v\n", verr)
		if eof || customRead != nil {
			return "", verr
		}
	}
}

func promptSelectLine(reader io.Reader, out, errOut io.Writer, f plugins.FieldSpec, options []plugins.FieldOption, allowManual bool, def string) (string, error) {
	if f.Description != "" {
		_, _ = fmt.Fprintln(out, f.Description)
	}
	defaultIdx := 1
	for i, opt := range options {
		label := opt.Label
		if label == "" {
			label = opt.Value
		}
		if opt.Description != "" {
			_, _ = fmt.Fprintf(out, "  %d. %s — %s\n", i+1, label, opt.Description)
		} else {
			_, _ = fmt.Fprintf(out, "  %d. %s\n", i+1, label)
		}
		if opt.Value == def {
			defaultIdx = i + 1
		}
	}
	manualIdx := 0
	if allowManual {
		manualIdx = len(options) + 1
		_, _ = fmt.Fprintf(out, "  %d. Saisir une autre valeur…\n", manualIdx)
	}
	for {
		_, _ = fmt.Fprintf(out, "%s [%d] : ", f.Label, defaultIdx)
		raw, eof, err := readTrimmedLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return validateStringField(f, options[defaultIdx-1].Value)
			}
			return "", fmt.Errorf("saisie interrompue pour %q : %w", f.Label, err)
		}
		if raw == "" {
			return validateStringField(f, options[defaultIdx-1].Value)
		}
		if idx, nerr := strconv.Atoi(raw); nerr == nil {
			if idx >= 1 && idx <= len(options) {
				return validateStringField(f, options[idx-1].Value)
			}
			if allowManual && idx == manualIdx {
				return promptStringLine(reader, out, errOut, f, def)
			}
		}
		for _, opt := range options {
			if raw == opt.Value {
				return validateStringField(f, opt.Value)
			}
		}
		if allowManual {
			if val, verr := validateStringField(f, raw); verr == nil {
				return val, nil
			}
		}
		_, _ = fmt.Fprintf(errOut, "Choix invalide %q ; saisissez un numéro entre 1 et %d.\n", raw, maxChoiceIndex(len(options), allowManual))
		if eof {
			return "", fmt.Errorf("choix invalide %q pour %q", raw, f.Label)
		}
	}
}

func maxChoiceIndex(n int, allowManual bool) int {
	if allowManual {
		return n + 1
	}
	return n
}

// PluginPickerOption represents one compiled-in plugin candidate for a wizard
// selection screen, annotated with compatibility status against sibling axes.
type PluginPickerOption struct {
	Meta       plugins.PluginMeta
	Compatible bool
	Reason     string
}

// RuntimePickerOptions lists OS-compatible runtimes from reg.
func RuntimePickerOptions(reg *plugins.Registry) []PluginPickerOption {
	if reg == nil {
		return nil
	}
	rts := reg.Runtimes()
	out := make([]PluginPickerOption, 0, len(rts))
	for _, rt := range rts {
		out = append(out, PluginPickerOption{Meta: rt.Meta(), Compatible: true})
	}
	return out
}

// AgentPickerOptions lists OS-compatible agents from reg, marking agents
// incompatible with the selected runtime and isolation level using core's
// capability negotiation rules.
func AgentPickerOptions(reg *plugins.Registry, rt plugins.RuntimePlugin, iso plugins.Isolation) []PluginPickerOption {
	if reg == nil {
		return nil
	}
	if iso == "" {
		iso = plugins.IsolationFull
	}
	agents := reg.Agents()
	out := make([]PluginPickerOption, 0, len(agents))
	for _, ag := range agents {
		opt := PluginPickerOption{Meta: ag.Meta(), Compatible: true}
		if rt != nil {
			err := plugins.ValidateCompatibility(plugins.CompatibilityRequest{
				Runtime:   rt,
				Agent:     ag,
				Isolation: iso,
			})
			if err != nil {
				opt.Compatible = false
				opt.Reason = err.Error()
			}
		} else if iso == plugins.IsolationBackend && ag.Capabilities().RequiresFullIsolation {
			opt.Compatible = false
			opt.Reason = fmt.Sprintf("l'agent %s nécessite l'isolation full", ag.Meta().DisplayName)
		}
		out = append(out, opt)
	}
	return out
}

// ProviderPickerOptions lists OS-compatible inference provider kinds from reg,
// marking providers whose capabilities (such as host loopback) are unsupported
// by the selected runtime.
func ProviderPickerOptions(reg *plugins.Registry, rt plugins.RuntimePlugin, ag plugins.AgentPlugin) []PluginPickerOption {
	if reg == nil {
		return nil
	}
	providers := reg.Providers()
	out := make([]PluginPickerOption, 0, len(providers))
	for _, p := range providers {
		opt := PluginPickerOption{Meta: p.Meta(), Compatible: true}
		caps := p.Capabilities()
		if rt != nil && caps.RequiresHostLoop && !rt.Capabilities().SupportsHostLoopback {
			opt.Compatible = false
			opt.Reason = fmt.Sprintf("le fournisseur %s nécessite un accès loopback hôte non pris en charge par %s", p.Meta().DisplayName, rt.Meta().DisplayName)
		}
		if opt.Compatible && ag != nil && len(ag.Capabilities().SupportedProtocols) == 0 {
			opt.Compatible = false
			opt.Reason = fmt.Sprintf("l'agent %s ne déclare aucun protocole d'inférence", ag.Meta().DisplayName)
		}
		out = append(out, opt)
	}
	return out
}

// CredentialStorePickerOptions lists OS-compatible credential stores ordered by
// native priority first.
func CredentialStorePickerOptions(reg *plugins.Registry) []PluginPickerOption {
	if reg == nil {
		return nil
	}
	stores := core.OrderedCredentialStores(reg)
	out := make([]PluginPickerOption, 0, len(stores))
	for _, s := range stores {
		out = append(out, PluginPickerOption{Meta: s.Meta(), Compatible: true})
	}
	return out
}

// SecretSourcePickerOptions lists OS-compatible project secret sources.
func SecretSourcePickerOptions(reg *plugins.Registry) []PluginPickerOption {
	if reg == nil {
		return nil
	}
	sources := reg.SecretSources()
	out := make([]PluginPickerOption, 0, len(sources))
	for _, s := range sources {
		out = append(out, PluginPickerOption{Meta: s.Meta(), Compatible: true})
	}
	return out
}

// SelectPluginOption prompts the user to select one compatible plugin from
// options, surfacing French notes explaining any skipped incompatible options.
func SelectPluginOption(title, description string, options []PluginPickerOption, currentID string, opts FieldPromptOptions) (string, error) {
	compatible := make([]PluginPickerOption, 0, len(options))
	var skipped []string
	for _, opt := range options {
		if opt.Compatible {
			compatible = append(compatible, opt)
			continue
		}
		if opt.Reason != "" {
			skipped = append(skipped, fmt.Sprintf("%s : %s", opt.Meta.DisplayName, opt.Reason))
		}
	}
	if len(compatible) == 0 {
		if len(skipped) > 0 {
			return "", fmt.Errorf("aucun plugin compatible disponible (%s)", strings.Join(skipped, " ; "))
		}
		return "", errors.New("aucun plugin disponible pour cet axe dans ce binaire")
	}
	if len(skipped) > 0 {
		note := "Options masquées (incompatibles) : " + strings.Join(skipped, " ; ")
		if description != "" {
			description += "\n" + note
		} else {
			description = note
		}
	}

	fieldOpts := make([]plugins.FieldOption, 0, len(compatible))
	for _, opt := range compatible {
		fieldOpts = append(fieldOpts, plugins.FieldOption{
			Value:       opt.Meta.ID,
			Label:       opt.Meta.DisplayName,
			Description: opt.Meta.Description,
		})
	}
	field := plugins.FieldSpec{
		Key:         "plugin",
		Label:       title,
		Description: description,
		Kind:        plugins.FieldSelect,
		Required:    true,
		Default:     currentID,
		Options:     fieldOpts,
	}
	selOpts := opts
	selOpts.Existing = nil
	res, err := PromptPluginFields(context.Background(), plugins.PluginMeta{ID: "selector", DisplayName: title}, []plugins.FieldSpec{field}, selOpts)
	if err != nil {
		return "", err
	}
	id, _ := res.Config["plugin"].(string)
	if id == "" {
		return "", errors.New("aucun plugin sélectionné")
	}
	return id, nil
}

// MultiSelectPluginOptions prompts the user to select one or more compatible
// plugins from options in Huh or line mode.
func MultiSelectPluginOptions(title, description string, options []PluginPickerOption, preselected []string, opts FieldPromptOptions) ([]string, error) {
	compatible := make([]PluginPickerOption, 0, len(options))
	var skipped []string
	for _, opt := range options {
		if opt.Compatible {
			compatible = append(compatible, opt)
			continue
		}
		if opt.Reason != "" {
			skipped = append(skipped, fmt.Sprintf("%s : %s", opt.Meta.DisplayName, opt.Reason))
		}
	}
	if len(compatible) == 0 {
		if len(skipped) > 0 {
			return nil, fmt.Errorf("aucun plugin compatible disponible (%s)", strings.Join(skipped, " ; "))
		}
		return nil, errors.New("aucun plugin disponible pour cet axe dans ce binaire")
	}
	if len(skipped) > 0 {
		note := "Options masquées (incompatibles) : " + strings.Join(skipped, " ; ")
		if description != "" {
			description += "\n" + note
		} else {
			description = note
		}
	}

	preSet := make(map[string]bool, len(preselected))
	for _, id := range preselected {
		preSet[id] = true
	}

	if opts.useHuh() {
		selected := make([]string, 0, len(preselected))
		huhOpts := make([]huh.Option[string], 0, len(compatible))
		for _, opt := range compatible {
			label := opt.Meta.DisplayName
			if opt.Meta.Description != "" {
				label += " — " + opt.Meta.Description
			}
			o := huh.NewOption(label, opt.Meta.ID)
			if preSet[opt.Meta.ID] {
				o = o.Selected(true)
				selected = append(selected, opt.Meta.ID)
			}
			huhOpts = append(huhOpts, o)
		}
		desc := description
		if desc != "" {
			desc += "\n" + multiSelectKeyHint
		} else {
			desc = multiSelectKeyHint
		}
		ms := huh.NewMultiSelect[string]().
			Title(title).
			Description(desc).
			Options(huhOpts...).
			Value(&selected)
		if err := huhRun(huh.NewForm(huh.NewGroup(keepMultiSelectCursorOnResize(ms)))); err != nil {
			return nil, err
		}
		return selected, nil
	}

	out := opts.out()
	errOut := opts.errOut()
	if description != "" {
		_, _ = fmt.Fprintln(out, description)
	}
	var defNums []string
	for i, opt := range compatible {
		mark := " "
		if preSet[opt.Meta.ID] {
			mark = "x"
			defNums = append(defNums, strconv.Itoa(i+1))
		}
		if opt.Meta.Description != "" {
			_, _ = fmt.Fprintf(out, "  [%s] %d. %s — %s\n", mark, i+1, opt.Meta.DisplayName, opt.Meta.Description)
		} else {
			_, _ = fmt.Fprintf(out, "  [%s] %d. %s\n", mark, i+1, opt.Meta.DisplayName)
		}
	}
	reader := opts.lineInput()
	for {
		if len(defNums) > 0 {
			_, _ = fmt.Fprintf(out, "%s (numéros séparés par des virgules) [%s] : ", title, strings.Join(defNums, ","))
		} else {
			_, _ = fmt.Fprintf(out, "%s (numéros séparés par des virgules) : ", title)
		}
		raw, eof, err := readTrimmedLine(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				var defaults []string
				for _, opt := range compatible {
					if preSet[opt.Meta.ID] {
						defaults = append(defaults, opt.Meta.ID)
					}
				}
				return defaults, nil
			}
			return nil, fmt.Errorf("saisie interrompue pour %q : %w", title, err)
		}
		if raw == "" {
			var defaults []string
			for _, opt := range compatible {
				if preSet[opt.Meta.ID] {
					defaults = append(defaults, opt.Meta.ID)
				}
			}
			return defaults, nil
		}
		parts := strings.Split(raw, ",")
		seen := map[string]bool{}
		var chosen []string
		valid := true
		for _, part := range parts {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			if idx, nerr := strconv.Atoi(tok); nerr == nil && idx >= 1 && idx <= len(compatible) {
				id := compatible[idx-1].Meta.ID
				if !seen[id] {
					seen[id] = true
					chosen = append(chosen, id)
				}
				continue
			}
			matched := false
			for _, opt := range compatible {
				if opt.Meta.ID == tok {
					if !seen[tok] {
						seen[tok] = true
						chosen = append(chosen, tok)
					}
					matched = true
					break
				}
			}
			if !matched {
				_, _ = fmt.Fprintf(errOut, "Choix invalide %q ; saisissez des numéros entre 1 et %d.\n", tok, len(compatible))
				valid = false
				break
			}
		}
		if valid {
			return chosen, nil
		}
		if eof {
			return nil, fmt.Errorf("sélection invalide pour %q", title)
		}
	}
}
