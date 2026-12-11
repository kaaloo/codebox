package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// secretsWrappedError attaches a localized user-facing message while preserving
// error unwrapping semantics for errors.Is / errors.As.
type secretsWrappedError struct {
	msg string
	err error
}

func (e secretsWrappedError) Error() string { return e.msg }
func (e secretsWrappedError) Unwrap() error { return e.err }

type projectSecretsImportOptions struct {
	Root     string
	Profile  string
	Files    []string
	Apply    bool
	Yes      bool
	Fallback bool
}

type projectSecretsFile struct {
	Component   string
	Parsed      codebox.ProjectDotenv
	Preview     codebox.ProjectSecretImportResult
	Fingerprint [32]byte
}

var projectSecretsTTYFn = func() bool { return wizardHuhFn() }
var projectSecretsConfirmFn = huhConfirm
var projectSecretsStateDirFn = codebox.DefaultStateDir
var projectSecretsCredentialStoreFn = func(fallback bool) (codebox.CredentialStore, error) {
	if fallback {
		return codebox.ConsentFileStore()
	}
	store := codebox.DefaultCredentialStore()
	if store == nil {
		return nil, errors.New(ui18n.T("secrets.error.no_native_store"))
	}
	return store, nil
}
var projectSecretsStoreFactoryFn = codebox.NewProjectSecretStore

func parseProjectSecretsImportArgs(args []string) (projectSecretsImportOptions, error) {
	opts := projectSecretsImportOptions{Root: "."}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--root", "--profile", "--file":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, errors.New(ui18n.Tf("secrets.error.flag_requires_value", map[string]any{"Flag": a}))
			}
			i++
			value := args[i]
			switch a {
			case "--root":
				if seen[a] {
					return opts, errors.New(ui18n.Tf("secrets.error.flag_once", map[string]any{"Flag": a}))
				}
				opts.Root = value
			case "--profile":
				if seen[a] {
					return opts, errors.New(ui18n.Tf("secrets.error.flag_once", map[string]any{"Flag": a}))
				}
				opts.Profile = value
			case "--file":
				opts.Files = append(opts.Files, value)
			}
			seen[a] = true
		case "--apply", "--yes", "--fallback":
			if seen[a] {
				return opts, errors.New(ui18n.Tf("secrets.error.flag_once", map[string]any{"Flag": a}))
			}
			seen[a] = true
			switch a {
			case "--apply":
				opts.Apply = true
			case "--yes":
				opts.Yes = true
			case "--fallback":
				opts.Fallback = true
			}
		default:
			return opts, errors.New(ui18n.Tf("secrets.import.error.unknown_flag", map[string]any{"Flag": a}))
		}
	}
	if opts.Yes && !opts.Apply {
		return opts, errors.New(ui18n.T("secrets.import.error.yes_requires_apply"))
	}
	return opts, nil
}

func secretsCmd(args []string) (int, error) {
	return secretsCmdWithInvocation(InvocationContext{}, args)
}

func secretsCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		printSecretsUsage()
		return 0, nil
	}
	switch args[0] {
	case "import":
		return projectSecretsImportCmd(args[1:])
	case "bindings":
		return secretsBindingsCmd(args[1:])
	case "profile":
		return secretsProfileCmd(args[1:])
	case "login", "logout", "check", "init", "push", "members":
		return secretsRemoteCmdWithInvocation(inv, args)
	default:
		return 2, errors.New(ui18n.Tf("secrets.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
	}
}

func printSecretsUsage() {
	fmt.Println(ui18n.T("secrets.usage"))
}

func projectSecretsImportCmd(args []string) (int, error) {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			printSecretsUsage()
			return 0, nil
		}
	}
	opts, err := parseProjectSecretsImportArgs(args)
	if err != nil {
		return 2, err
	}
	tty := projectSecretsTTYFn()
	if !opts.Apply && opts.Yes {
		return 2, errors.New(ui18n.T("secrets.import.error.yes_requires_apply"))
	}
	if opts.Apply && !opts.Yes && !tty {
		return 2, errors.New(ui18n.T("secrets.import.error.noninteractive_requires_yes"))
	}
	project, err := codebox.DiscoverProject(opts.Root)
	if err != nil {
		return 1, err
	}
	if opts.Profile == "" {
		if !tty {
			return 2, errors.New(ui18n.T("secrets.import.error.noninteractive_requires_profile"))
		}
		opts.Profile, err = projectSecretsAskProfile()
		if err != nil {
			return 1, err
		}
	}
	if !codebox.IsValidProjectSecretProfile(opts.Profile) {
		return 2, errors.New(ui18n.T("secrets.import.error.invalid_profile"))
	}
	if strings.EqualFold(opts.Profile, "production") || strings.EqualFold(opts.Profile, "prod") {
		fmt.Fprintln(os.Stderr, ui18n.T("secrets.import.warn_production_profile"))
	}
	if opts.Apply && opts.Fallback {
		fmt.Fprintln(os.Stderr, ui18n.T("secrets.import.warn_fallback"))
	}
	if len(opts.Files) == 0 {
		if !tty {
			return 2, errors.New(ui18n.T("secrets.import.error.noninteractive_requires_file"))
		}
		candidates, err := discoverProjectDotenvFiles(project.Root)
		if err != nil {
			return 1, err
		}
		opts.Files, err = projectSecretsSelectFiles(candidates)
		if err != nil {
			return 1, err
		}
	}
	files, err := readProjectSecretsFiles(project.Root, opts.Files)
	if err != nil {
		return 1, err
	}
	credentialStore, err := projectSecretsCredentialStoreFn(opts.Fallback)
	if err != nil {
		return 1, err
	}
	store, err := projectSecretsStoreFactoryFn(project.Root, projectSecretsStateDirFn(), credentialStore)
	if err != nil {
		return 1, err
	}
	ctx := context.Background()
	if opts.Apply {
		// An earlier explicit import may have stopped between writing its
		// journal and cleanup. Apply runs that recovery before showing a new
		// preview; preview-only commands remain read-only.
		if err := store.Recover(ctx); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.recover_failed", map[string]any{"Err": err}),
				err: err,
			}
		}
	}
	for i := range files {
		file := &files[i]
		preview, err := store.Preview(ctx, opts.Profile, file.Component, file.Parsed.Values)
		if err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.preview_failed", map[string]any{
					"Component": file.Component,
					"Err":       err,
				}),
				err: err,
			}
		}
		file.Preview = preview
		printProjectSecretsPreview(project.Root, opts.Profile, *file, preview)
	}
	if !opts.Apply {
		fmt.Println(ui18n.T("secrets.import.preview_only"))
		return 0, nil
	}
	if !opts.Yes {
		description := ui18n.T("secrets.import.confirm.description")
		if opts.Fallback {
			description = ui18n.T("secrets.import.confirm.description_fallback")
		}
		confirm, err := projectSecretsConfirmFn(ui18n.T("secrets.import.confirm.title"), description, false)
		if err != nil {
			return 1, err
		}
		if !confirm {
			fmt.Println(ui18n.T("secrets.import.cancelled"))
			return 0, nil
		}
	}
	// The user may have edited a dotenv file while reviewing a TTY preview.
	// Re-read every source and fail closed before the first store write.
	freshFiles, err := readProjectSecretsFiles(project.Root, opts.Files)
	if err != nil {
		return 1, secretsWrappedError{
			msg: ui18n.Tf("secrets.import.error.recheck_files", map[string]any{"Err": err}),
			err: err,
		}
	}
	for i := range files {
		if i >= len(freshFiles) || files[i].Component != freshFiles[i].Component || files[i].Fingerprint != freshFiles[i].Fingerprint {
			return 1, errors.New(ui18n.Tf("secrets.import.error.changed_after_preview", map[string]any{"Component": files[i].Component}))
		}
		freshFiles[i].Preview = files[i].Preview
	}
	files = freshFiles
	for _, file := range files {
		result, err := store.ImportIfRevision(ctx, opts.Profile, file.Component, file.Parsed.Values, file.Preview.Revision)
		if err != nil {
			if result.Committed {
				return 1, secretsWrappedError{
					msg: ui18n.Tf("secrets.import.error.cleanup_pending", map[string]any{
						"Component": file.Component,
						"Err":       err,
					}),
					err: err,
				}
			}
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.import_failed", map[string]any{
					"Component": file.Component,
					"Err":       err,
				}),
				err: err,
			}
		}
		fmt.Println(ui18n.Tf("secrets.import.stored_component", map[string]any{
			"Component": file.Component,
			"Added":     result.Added,
			"Replaced":  result.Replaced,
			"Unchanged": result.Unchanged,
			"Removed":   result.Removed,
		}))
	}
	fmt.Println(ui18n.T("secrets.import.done"))
	return 0, nil
}

func projectSecretsAskProfile() (string, error) {
	var profile string
	err := huhRun(huh.NewForm(huh.NewGroup(
		huh.NewInput().
			Title(ui18n.T("secrets.import.profile_prompt.title")).
			Description(ui18n.T("secrets.import.profile_prompt.description")).
			Value(&profile),
	)))
	return strings.TrimSpace(profile), err
}

func projectSecretsSelectFiles(candidates []string) ([]string, error) {
	if len(candidates) == 0 {
		return nil, errors.New(ui18n.T("secrets.import.error.no_candidates"))
	}
	options := make([]huh.Option[string], len(candidates))
	for i, candidate := range candidates {
		options[i] = huh.NewOption(candidate, candidate)
	}
	var selected []string
	err := huhRun(huh.NewForm(huh.NewGroup(
		newDotenvFilesMultiSelect(options, &selected),
	)))
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, errors.New(ui18n.T("secrets.import.error.none_selected"))
	}
	return selected, nil
}

// newDotenvFilesMultiSelect carries the selection keys in the description for
// the same reason as the init wizard's MultiSelects (#156): Enter only
// confirms the list.
func newDotenvFilesMultiSelect(options []huh.Option[string], value *[]string) *huh.MultiSelect[string] {
	return huh.NewMultiSelect[string]().
		Title(ui18n.T("secrets.import.files_prompt.title")).
		Description(ui18n.T("secrets.import.files_prompt.description")).
		Options(options...).
		Value(value)
}

func discoverProjectDotenvFiles(root string) ([]string, error) {
	var candidates []string
	skipDirs := map[string]bool{
		".git": true, ".codebox": true, "node_modules": true, "vendor": true,
		"dist": true, "build": true, "target": true, ".next": true,
		".venv": true, "venv": true, "coverage": true,
	}
	const maxScannedEntries, maxDepth, maxCandidates = 50000, 8, 256
	scanned := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		scanned++
		if scanned > maxScannedEntries {
			return errors.New(ui18n.Tf("secrets.import.error.too_many_entries", map[string]any{"Max": maxScannedEntries}))
		}
		if entry.IsDir() {
			if path != root && skipDirs[strings.ToLower(entry.Name())] {
				return filepath.SkipDir
			}
			if path != root {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				if strings.Count(rel, string(filepath.Separator)) >= maxDepth {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !codebox.IsProjectDotenvName(entry.Name()) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		candidates = append(candidates, filepath.ToSlash(rel))
		if len(candidates) > maxCandidates {
			return errors.New(ui18n.Tf("secrets.import.error.too_many_candidates", map[string]any{"Max": maxCandidates}))
		}
		return nil
	})
	if err != nil {
		return nil, secretsWrappedError{
			msg: ui18n.Tf("secrets.import.error.discover_failed", map[string]any{"Err": err}),
			err: err,
		}
	}
	sort.Strings(candidates)
	return candidates, nil
}

func readProjectSecretsFiles(root string, inputs []string) ([]projectSecretsFile, error) {
	seen := map[string]bool{}
	files := make([]projectSecretsFile, 0, len(inputs))
	for _, input := range inputs {
		if input == "" {
			return nil, errors.New(ui18n.T("secrets.import.error.empty_path"))
		}
		path := input
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.resolve_path", map[string]any{"Err": err}),
				err: err,
			}
		}
		before, err := os.Lstat(abs)
		if err != nil {
			return nil, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.read_file", map[string]any{
					"Path": input,
					"Err":  err,
				}),
				err: err,
			}
		}
		if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
			return nil, errors.New(ui18n.Tf("secrets.import.error.not_regular_file", map[string]any{"Path": input}))
		}
		canonical, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return nil, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.resolve_file", map[string]any{
					"Path": input,
					"Err":  err,
				}),
				err: err,
			}
		}
		rel, err := filepath.Rel(root, canonical)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, errors.New(ui18n.T("secrets.import.error.outside_root"))
		}
		component := filepath.ToSlash(rel)
		if seen[component] {
			return nil, errors.New(ui18n.Tf("secrets.import.error.duplicate_file", map[string]any{"Component": component}))
		}
		if !codebox.IsProjectDotenvName(filepath.Base(component)) {
			return nil, errors.New(ui18n.Tf("secrets.import.error.not_dotenv_name", map[string]any{"Component": component}))
		}
		file, err := os.Open(abs)
		if err != nil {
			return nil, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.open_file", map[string]any{
					"Component": component,
					"Err":       err,
				}),
				err: err,
			}
		}
		afterOpen, statErr := file.Stat()
		afterLstat, lstatErr := os.Lstat(abs)
		if statErr != nil || lstatErr != nil || afterLstat.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, afterOpen) || !os.SameFile(afterLstat, afterOpen) || !afterOpen.Mode().IsRegular() {
			file.Close()
			return nil, errors.New(ui18n.T("secrets.import.error.changed_during_open"))
		}
		if afterOpen.Size() > codebox.MaxProjectDotenvBytes {
			file.Close()
			return nil, errors.New(ui18n.Tf("secrets.import.error.too_large", map[string]any{"Component": component}))
		}
		data, readErr := io.ReadAll(io.LimitReader(file, codebox.MaxProjectDotenvBytes+1))
		closeErr := file.Close()
		if readErr != nil || closeErr != nil {
			return nil, errors.New(ui18n.Tf("secrets.import.error.read_failed", map[string]any{"Component": component}))
		}
		if len(data) > codebox.MaxProjectDotenvBytes {
			return nil, errors.New(ui18n.Tf("secrets.import.error.too_large", map[string]any{"Component": component}))
		}
		parsed, err := codebox.ParseProjectDotenv(data)
		if err != nil {
			return nil, secretsWrappedError{
				msg: ui18n.Tf("secrets.import.error.parse_failed", map[string]any{
					"Component": component,
					"Err":       err,
				}),
				err: err,
			}
		}
		seen[component] = true
		files = append(files, projectSecretsFile{Component: component, Parsed: parsed, Fingerprint: sha256.Sum256(data)})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Component < files[j].Component })
	return files, nil
}

func printProjectSecretsPreview(root, profile string, file projectSecretsFile, result codebox.ProjectSecretImportResult) {
	keys := make([]string, 0, len(file.Parsed.Values))
	for key := range file.Parsed.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fmt.Println(ui18n.Tf("secrets.import.preview.header", map[string]any{
		"Project":   displayProjectPath(root),
		"Profile":   profile,
		"Component": file.Component,
	}))
	fmt.Println(ui18n.Tf("secrets.import.preview.variables", map[string]any{"Keys": strings.Join(keys, ", ")}))
	fmt.Println(ui18n.Tf("secrets.import.preview.plan", map[string]any{
		"Added":     result.Added,
		"Replaced":  result.Replaced,
		"Unchanged": result.Unchanged,
		"Removed":   result.Removed,
	}))
	if len(file.Parsed.Duplicates) > 0 {
		fmt.Println(ui18n.Tf("secrets.import.preview.duplicates", map[string]any{"Duplicates": strings.Join(file.Parsed.Duplicates, ", ")}))
	}
}

func displayProjectPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return path
	}
	if rel == "." {
		return "~"
	}
	return "~" + string(filepath.Separator) + rel
}
