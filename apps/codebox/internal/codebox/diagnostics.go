package codebox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// This file implements the P21 assembled diagnostics model. It is a
// read-only support report: probes are classified, values are non-secret,
// and missing configuration is reported as missing rather than invented.

// DiagnosticStatus is the display severity for one check.
type DiagnosticStatus string

const (
	DiagnosticOK     DiagnosticStatus = "ok"
	DiagnosticWarn   DiagnosticStatus = "warn"
	DiagnosticFailed DiagnosticStatus = "failed"
	DiagnosticInfo   DiagnosticStatus = "info"
)

// DiagnosticItem is one named check or fact in a section.
type DiagnosticItem struct {
	Name   string           `json:"name"`
	Value  string           `json:"value"`
	Detail string           `json:"detail,omitempty"`
	Status DiagnosticStatus `json:"status"`
}

// DiagnosticSection groups related checks without requiring callers to build
// the rendered text.
type DiagnosticSection struct {
	Title string           `json:"title"`
	Items []DiagnosticItem `json:"items"`
}

// DiagnosticsReport is the full read-only support report.
type DiagnosticsReport struct {
	Platform string              `json:"platform"`
	Fatal    bool                `json:"fatal"`
	Sections []DiagnosticSection `json:"sections"`
}

// Diagnostics collects the report. Network-facing and host-command probes
// are injectable; the production defaults never send a credential value.
type Diagnostics struct {
	Preflight             *SetupPreflight
	FS                    FS
	StateDir              string
	ProjectDir            string
	LookPath              func(string) (string, error)
	Run                   func(context.Context, string, ...string) (ExecResult, error)
	ProbeOpenAICompatible func(context.Context, string) CredentialProbe
	// ProbeProvider probes a resolved inference provider's own catalogue URL
	// with its validated credential. Tests inject a fake to verify both the
	// destination URL and key without network traffic.
	ProbeProvider        func(context.Context, InferenceProvider, string) CredentialProbe
	VerifyStore          func(context.Context) (string, error)
	ReadOpenAICompatible func(context.Context) (string, error)
	// ReadCredential probes one credential kind in the store chain (native
	// then the consented file fallback) and reports which store answered.
	// The value is discarded by the caller and never reaches the report.
	ReadCredential func(context.Context, CredentialKind) (string, string, error)
	// InspectHostDNS overrides host DNS inspection in tests. When nil, Collect
	// inspects macOS/Linux DNS resolvers via Run/FS for real platforms only.
	InspectHostDNS func(context.Context) HostDNSInfo
	// ProbeLocalServer probes a configured host-local OpenAI-compatible model
	// server (e.g. Ollama). Nil uses ProbeLocalModelServer.
	ProbeLocalServer func(context.Context, string) ([]string, error)
}

var diagnosticVersionPattern = regexp.MustCompile(`^(?:go)?v?\d+\.\d+(?:\.\d+)?(?:[-+][0-9A-Za-z.-]+)?$`)

// Collect builds the assembled support report. It does not install, write,
// start, stop, or authenticate as a side effect.
func (d Diagnostics) Collect(ctx context.Context) DiagnosticsReport {
	preflight := d.Preflight
	if preflight == nil {
		res := (SetupPreflighter{}).RunPreflight(ctx)
		preflight = &res
	}
	fs := d.FS
	if fs == nil {
		fs = DefaultFS
	}
	stateDir := d.StateDir
	if stateDir == "" {
		stateDir = DefaultStateDir()
	}
	projectDir := d.ProjectDir
	if projectDir == "" {
		projectDir = "."
	}

	report := DiagnosticsReport{Platform: preflight.Platform, Fatal: preflight.Fatal}
	report.Sections = append(report.Sections,
		d.hostSection(ctx, fs, *preflight),
		d.runtimeSection(ctx, fs, stateDir, projectDir, *preflight),
		d.toolchainSection(ctx),
		d.providerSection(ctx, fs, projectDir),
		d.projectSection(ctx, fs, stateDir, projectDir),
		d.credentialSection(ctx, fs, stateDir),
	)
	redactDiagnosticPaths(&report, d.ProjectDir, stateDir)
	return report
}

func redactDiagnosticPaths(report *DiagnosticsReport, projectDir, stateDir string) {
	replacements := map[string]string{
		os.Getenv("MSB_PATH"):           "$MSB_PATH",
		os.Getenv("MSB_LIBKRUNFW_PATH"): "$MSB_LIBKRUNFW_PATH",
		os.Getenv("MSB_HOME"):           "$MSB_HOME",
		os.Getenv("XDG_CONFIG_HOME"):    "$XDG_CONFIG_HOME",
		os.Getenv("XDG_STATE_HOME"):     "$XDG_STATE_HOME",
		os.Getenv("APPDATA"):            "$APPDATA",
		os.Getenv("USERPROFILE"):        "$USERPROFILE",
	}
	if home, err := os.UserHomeDir(); err == nil {
		replacements[home] = "~"
	}
	if configDir, err := os.UserConfigDir(); err == nil {
		replacements[configDir] = "$USER_CONFIG_DIR"
	}
	if stateDir != "" {
		replacements[stateDir] = "$CODEBOX_STATE_DIR"
	}
	if projectDir != "" {
		if absolute, err := filepath.Abs(projectDir); err == nil {
			replacements[absolute] = "<project>"
		}
		if project, err := DiscoverProject(projectDir); err == nil {
			replacements[project.Root] = "<project>"
		}
	}
	keys := make([]string, 0, len(replacements))
	for path := range replacements {
		if path != "" && filepath.IsAbs(path) {
			keys = append(keys, path)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for sectionIndex := range report.Sections {
		for itemIndex := range report.Sections[sectionIndex].Items {
			item := &report.Sections[sectionIndex].Items[itemIndex]
			for _, path := range keys {
				item.Value = strings.ReplaceAll(item.Value, path, replacements[path])
				item.Detail = strings.ReplaceAll(item.Detail, path, replacements[path])
			}
		}
	}
}

func (d Diagnostics) hostSection(ctx context.Context, fs FS, res SetupPreflight) DiagnosticSection {
	disk := humanFreeBytes(res.DiskFreeBytes)
	if res.DiskDetail != "" {
		disk = ui18n.T("diag.value.check_failed")
	}
	items := []DiagnosticItem{
		{Name: ui18n.T("diag.item.platform"), Value: res.Platform, Status: DiagnosticInfo},
		{Name: ui18n.T("diag.item.virtualization"), Value: yesNo(res.VirtualizationOK), Detail: res.VirtualizationDetail, Status: statusFor(res.VirtualizationOK)},
		{Name: ui18n.T("diag.item.free_disk_space"), Value: disk, Detail: res.DiskDetail, Status: statusFor(res.DiskOK)},
	}
	var hostDNS HostDNSInfo
	goos := ""
	if idx := strings.IndexByte(res.Platform, '/'); idx > 0 {
		goos = res.Platform[:idx]
	}
	if d.InspectHostDNS != nil {
		hostDNS = d.InspectHostDNS(ctx)
	} else if goos == "darwin" || goos == "linux" {
		run := d.Run
		if run == nil {
			run = (OSRunner{}).Run
		}
		hostDNS = InspectHostDNS(ctx, goos, run, fs)
	}
	if hostDNS.LinkLocalIPv6Only {
		detail := ui18n.T("diag.dns.link_local_detail")
		if goos == "darwin" {
			detail = ui18n.T("diag.dns.link_local_detail_darwin")
		}
		items = append(items, DiagnosticItem{
			Name:   ui18n.T("diag.item.host_dns"),
			Value:  strings.Join(hostDNS.Nameservers, ", "),
			Detail: detail,
			Status: DiagnosticWarn,
		})
	} else if len(hostDNS.Nameservers) > 0 {
		items = append(items, DiagnosticItem{
			Name:   ui18n.T("diag.item.host_dns"),
			Value:  strings.Join(hostDNS.Nameservers, ", "),
			Status: DiagnosticOK,
		})
	}
	return DiagnosticSection{Title: ui18n.T("diag.section.host"), Items: items}
}

func (d Diagnostics) runtimeSection(ctx context.Context, fs FS, stateDir, projectDir string, res SetupPreflight) DiagnosticSection {
	section := DiagnosticSection{Title: ui18n.T("diag.section.runtime")}
	section.Items = append(section.Items, DiagnosticItem{
		Name:   ui18n.T("diag.item.managed_msb_runtime"),
		Value:  yesNo(res.RuntimeInstalled),
		Detail: runtimeInstallDetail(res.RuntimeInstalled),
		Status: runtimeInstalledStatus(res.RuntimeInstalled),
	})
	externalConfigured := os.Getenv("MSB_PATH") != "" || os.Getenv("MSB_LIBKRUNFW_PATH") != ""
	if externalConfigured {
		if err := ValidateInstalledMSBRuntime(ctx); err != nil {
			section.Items = append(section.Items, DiagnosticItem{
				Name: ui18n.T("diag.item.explicit_msb_runtime"), Value: ui18n.T("diag.value.failed"), Detail: err.Error(), Status: DiagnosticFailed,
			})
		} else {
			section.Items = append(section.Items, DiagnosticItem{
				Name: ui18n.T("diag.item.explicit_msb_runtime"), Value: ui18n.T("diag.value.validated"), Detail: ui18n.T("diag.runtime.explicit_ok_detail"), Status: DiagnosticOK,
			})
		}
	} else if res.RuntimeInstalled {
		if err := ValidateInstalledMSBRuntime(ctx); err != nil {
			section.Items = append(section.Items, DiagnosticItem{
				Name: ui18n.T("diag.item.managed_runtime_integrity"), Value: ui18n.T("diag.value.failed"), Detail: err.Error(), Status: DiagnosticFailed,
			})
		} else {
			section.Items = append(section.Items, DiagnosticItem{
				Name: ui18n.T("diag.item.managed_runtime_integrity"), Value: ui18n.T("diag.value.validated"), Detail: ui18n.T("diag.runtime.integrity_ok_detail"), Status: DiagnosticOK,
			})
		}
	} else {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.selected_runtime"), Value: ui18n.T("diag.value.not_installed"), Detail: ui18n.T("diag.runtime.not_installed_doctor_detail"), Status: DiagnosticInfo,
		})
	}
	project, err := DiscoverProject(projectDir)
	if err != nil {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.project_instance"), Value: ui18n.T("diag.value.unavailable"), Detail: err.Error(), Status: DiagnosticWarn,
		})
		return section
	}
	state, err := readStoredInstanceMetadata(fs, stateDir, project.InstanceName())
	if err != nil {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.project_instance"), Value: project.InstanceName(), Detail: err.Error(), Status: DiagnosticWarn})
		return section
	}
	section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.project_instance"), Value: project.InstanceName(), Status: DiagnosticInfo})
	if state == nil {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.sandbox_state"), Value: ui18n.T("diag.value.none_masc"), Detail: ui18n.T("diag.runtime.no_instance_detail"), Status: DiagnosticInfo})
	} else {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.sandbox_state"), Value: ui18n.T("diag.value.configured_masc"), Detail: ui18n.T("diag.runtime.configured_detail"), Status: DiagnosticOK})
	}
	return section
}

func runtimeInstalledStatus(installed bool) DiagnosticStatus {
	if installed {
		return DiagnosticOK
	}
	return DiagnosticInfo
}

func runtimeInstallDetail(installed bool) string {
	if installed {
		return ui18n.T("diag.runtime.installed_detail")
	}
	return ui18n.T("diag.runtime.auto_download_detail")
}

func (d Diagnostics) toolchainSection(ctx context.Context) DiagnosticSection {
	section := DiagnosticSection{Title: ui18n.T("diag.section.toolchain")}
	for _, tool := range []string{"git", "go", "node", "opencode"} {
		section.Items = append(section.Items, d.toolItem(ctx, tool))
	}
	sdkVersion := MSBSDKVersion()
	sdkDetail := ui18n.T("diag.toolchain.sdk_detail")
	if sdkVersion == "" {
		sdkVersion = ui18n.T("diag.value.not_compiled")
		sdkDetail = ui18n.T("diag.toolchain.sdk_excluded_detail")
	}
	section.Items = append(section.Items, DiagnosticItem{
		Name:   ui18n.T("diag.item.msb_sdk"),
		Value:  sdkVersion,
		Detail: sdkDetail,
		Status: DiagnosticInfo,
	})
	return section
}

func (d Diagnostics) toolItem(ctx context.Context, tool string) DiagnosticItem {
	lookPath := d.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	path, err := lookPath(tool)
	if err != nil {
		status := DiagnosticFailed
		detail := ui18n.T("diag.toolchain.install_or_path")
		if tool == "go" {
			status, detail = DiagnosticInfo, ui18n.T("diag.toolchain.go_optional")
		}
		return DiagnosticItem{Name: tool, Value: ui18n.T("diag.value.not_found"), Detail: detail, Status: status}
	}
	run := d.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) (ExecResult, error) {
			return OSRunner{}.Run(ctx, name, args...)
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, runErr := run(probeCtx, path, versionProbeArgs(tool)...)
	value := ui18n.T("diag.value.found")
	status := DiagnosticOK
	detail := ""
	if runErr != nil || res.ExitCode != 0 {
		value = ui18n.T("diag.value.unusable")
		status = DiagnosticFailed
		if tool == "go" {
			status = DiagnosticInfo
		}
		detail = ui18n.Tf("diag.toolchain.version_probe_exit", map[string]any{"Code": res.ExitCode})
		if runErr != nil {
			detail = ui18n.T("diag.toolchain.version_probe_start_failed")
		}
	} else if version := firstVersionToken(res.Stdout + res.Stderr); version != "" {
		value = version
	} else {
		detail = ui18n.T("diag.toolchain.version_unrecognized")
	}
	return DiagnosticItem{Name: tool, Value: value, Detail: detail, Status: status}
}

// versionProbeArgs returns the arguments that make a tool print its version.
// Almost every tool accepts --version, but Go does not: `go --version` exits 2
// with a usage message, so a machine with a working Go was reported as
// "unusable". The per-tool spelling lives here so the probe stays one call.
func versionProbeArgs(tool string) []string {
	switch tool {
	case "go":
		// `go version` is the documented form; --version is not a Go flag.
		return []string{"version"}
	default:
		return []string{"--version"}
	}
}

func firstVersionToken(output string) string {
	for _, field := range strings.Fields(output) {
		token := strings.Trim(field, "()[],:;")
		if diagnosticVersionPattern.MatchString(token) {
			return token
		}
	}
	return ""
}

// unreachedFallbackItem reports that the consented file store holds kind even
// though the read path never consulted it, and names the two ways out. It is
// what turns "credential store denied" into an actionable line on a headless
// host: the value is already on disk, so the remedy is not to store it again.
//
// It only runs on the error path, and it reports presence, never a value: the
// file store's own Get result is discarded except for success.
func (d Diagnostics) unreachedFallbackItem(kind CredentialKind) (DiagnosticItem, bool) {
	file, err := NewFileCredentialStore()
	if err != nil {
		return DiagnosticItem{}, false
	}
	if !file.HasCredential(kind) {
		return DiagnosticItem{}, false
	}
	return DiagnosticItem{
		Name:   ui18n.T("diag.item.file_store_key"),
		Value:  ui18n.T("diag.value.present_unread"),
		Detail: ui18n.Tf("diag.provider.unreached_fallback_detail", map[string]any{"Kind": string(kind)}),
		Status: DiagnosticWarn,
	}, true
}

// resolveDiagnosticOpenAICompatibleProvider resolves the effective
// OpenAI-compatible provider and credential reference from user settings, the
// project manifest (validated against user settings), and CODEBOX_CREDENTIAL_REF.
// When the effective configuration connects only other platforms (e.g. Mistral
// or Local), configured is false so doctor never probes api.openai.com.
func (d Diagnostics) resolveDiagnosticOpenAICompatibleProvider(fs FS, projectDir string) (provider InferenceProvider, credRef string, configured bool, err error) {
	us, err := d.userSettings(fs)
	if err != nil {
		return InferenceProvider{}, "", false, err
	}
	settings := append([]ProviderSettings(nil), us.Providers...)
	credRef = strings.TrimSpace(us.CredentialRef)

	if project, perr := DiscoverProject(projectDir); perr == nil {
		manifest, merr := ReadProjectManifest(fs, ProjectManifestPath(project.Root))
		if merr != nil && !os.IsNotExist(merr) {
			return InferenceProvider{}, "", false, merr
		}
		if merr == nil {
			if len(manifest.Providers) > 0 {
				candidate := append([]ProviderSettings(nil), manifest.Providers...)
				if mref := strings.TrimSpace(manifest.CredentialRef); mref != "" {
					for i := range candidate {
						if candidate[i].Kind == ProviderOpenAICompatible && strings.TrimSpace(candidate[i].CredentialRef) == "" {
							candidate[i].CredentialRef = mref
						}
					}
					credRef = mref
				}
				if verr := ValidateProjectProviders(candidate, us.Providers); verr != nil {
					return InferenceProvider{}, "", false, verr
				}
				settings = candidate
			} else if mref := strings.TrimSpace(manifest.CredentialRef); mref != "" {
				if len(settings) == 0 {
					settings = DefaultProviderSettings()
				}
				for i := range settings {
					if settings[i].Kind == ProviderOpenAICompatible && strings.TrimSpace(settings[i].CredentialRef) == "" {
						settings[i].CredentialRef = mref
					}
				}
				credRef = mref
			}
		}
	}
	if envRef := strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")); envRef != "" {
		credRef = envRef
	}

	resolved, err := ResolveProviders(settings)
	if err != nil {
		return InferenceProvider{}, "", false, err
	}
	for _, p := range resolved {
		if p.Kind == ProviderOpenAICompatible {
			return p, credRef, true, nil
		}
	}
	return InferenceProvider{}, "", false, nil
}

func (d Diagnostics) providerSection(ctx context.Context, fs FS, projectDir string) DiagnosticSection {
	section := DiagnosticSection{Title: ui18n.T("diag.section.provider")}
	provider, credRef, configured, err := d.resolveDiagnosticOpenAICompatibleProvider(fs, projectDir)
	if err != nil {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.invalid"), Detail: ui18n.T("diag.provider.invalid_config_detail"), Status: DiagnosticFailed,
		})
		return section
	}
	if !configured {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.not_configured_masc"), Detail: ui18n.T("diag.provider.none_active_detail"), Status: DiagnosticInfo,
		})
		return section
	}

	// Validate credential destination before reading from the store or sending
	// any Bearer token. Redact credRef from errors so misconfigured settings
	// never leak arbitrary strings into the report.
	effectiveRef := strings.TrimSpace(provider.CredentialRef)
	if strings.TrimSpace(os.Getenv("CODEBOX_CREDENTIAL_REF")) != "" && credRef != "" {
		effectiveRef = credRef
	} else if effectiveRef == "" {
		effectiveRef = credRef
	}
	if effectiveRef != "" {
		if verr := ValidateProviderCredentialRef(provider, effectiveRef); verr != nil {
			section.Items = append(section.Items, DiagnosticItem{
				Name:   ui18n.T("diag.item.openai_endpoint"),
				Value:  ui18n.T("diag.value.invalid"),
				Detail: ui18n.Tf("diag.provider.ref_mismatch_detail", map[string]any{"Host": provider.Host}),
				Status: DiagnosticFailed,
			})
			return section
		}
	}

	read := func(rctx context.Context, kind CredentialKind, from string) (string, string, error) {
		if kind == CredentialOpenAICompatible && d.ReadOpenAICompatible != nil {
			v, rerr := d.ReadOpenAICompatible(rctx)
			return v, "keyring", rerr
		}
		if d.ReadCredential != nil {
			return d.ReadCredential(rctx, kind)
		}
		if d.ReadOpenAICompatible != nil {
			// When a test injects only ReadOpenAICompatible, do not fall through
			// to the real host keyring for host-bound references.
			return "", "", ErrCredentialNotFound
		}
		return readStoredWith(rctx, kind, from)
	}

	cfg := Config{
		CredentialRef: credRef,
		APIKey:        strings.TrimSpace(os.Getenv(OpenAICompatibleAPIKeyEnv)),
	}
	readCtx, cancelRead := context.WithTimeout(ctx, 3*time.Second)
	key, bindingSrc, _, _, resolveErr := resolveProviderWith(read, readCtx, cfg, provider, "")
	cancelRead()
	key = strings.TrimSpace(key)
	source := ui18n.T("diag.provider.source_keyring")
	if bindingSrc == bindingSourceEnv {
		source = ui18n.T("diag.provider.source_env")
	}

	if resolveErr != nil {
		if !errors.Is(resolveErr, ErrCredentialNotFound) && !errors.Is(resolveErr, ErrFileStoreAbsent) && !errors.Is(resolveErr, ErrFileStoreNotConsented) {
			var storeErr *StoreError
			if errors.As(resolveErr, &storeErr) {
				section.Items = append(section.Items, DiagnosticItem{
					Name:   ui18n.T("diag.item.openai_keyring"),
					Value:  storeErr.State,
					Detail: ui18n.Tf("diag.provider.store_read_failed_detail", map[string]any{"Kind": storeErr.Kind}),
					Status: DiagnosticWarn,
				})
			} else {
				section.Items = append(section.Items, DiagnosticItem{
					Name:   ui18n.T("diag.item.openai_keyring"),
					Value:  ui18n.T("diag.value.unverified"),
					Detail: ui18n.T("diag.provider.key_read_failed_detail"),
					Status: DiagnosticWarn,
				})
			}
			fallbackKind := CredentialOpenAICompatible
			if effectiveRef != "" {
				fallbackKind = CredentialKind(effectiveRef)
			}
			if item, ok := d.unreachedFallbackItem(fallbackKind); ok {
				section.Items = append(section.Items, item)
			}
		}
	}
	if key == "" {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.openai_key"), Value: ui18n.T("diag.value.not_configured_fem"), Detail: ui18n.T("diag.provider.key_missing_detail"), Status: DiagnosticWarn,
		})
		return section
	}
	section.Items = append(section.Items, DiagnosticItem{
		Name: ui18n.T("diag.item.openai_key"), Value: ui18n.T("diag.value.present_fem"), Detail: ui18n.Tf("diag.provider.key_present_detail", map[string]any{"Source": source}), Status: DiagnosticOK,
	})
	probe := d.ProbeProvider
	if probe == nil {
		if d.ProbeOpenAICompatible != nil {
			probe = func(ctx context.Context, _ InferenceProvider, value string) CredentialProbe {
				return d.ProbeOpenAICompatible(ctx, value)
			}
		} else {
			probe = func(ctx context.Context, target InferenceProvider, value string) CredentialProbe {
				return ValidateProviderKey(ctx, nil, target, value)
			}
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result := probe(probeCtx, provider, key)
	probeDetail := strings.ReplaceAll(result.Detail, key, "[redacted]")
	switch {
	case result.Rejected:
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.rejected"), Detail: probeDetail, Status: DiagnosticFailed})
	case result.Incompatible:
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.incompatible"), Detail: probeDetail, Status: DiagnosticFailed})
	case result.Unreachable:
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.unreachable"), Detail: probeDetail, Status: DiagnosticWarn})
	default:
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.openai_endpoint"), Value: ui18n.T("diag.value.verified"), Detail: ui18n.Tf("diag.provider.endpoint_verified_detail", map[string]any{"Host": provider.Host}), Status: DiagnosticOK})
	}
	return section
}

func (d Diagnostics) projectSection(ctx context.Context, fs FS, stateDir, projectDir string) DiagnosticSection {
	section := DiagnosticSection{Title: ui18n.T("diag.section.project")}
	project, err := DiscoverProject(projectDir)
	if err != nil {
		return DiagnosticSection{Title: section.Title, Items: []DiagnosticItem{{Name: ui18n.T("diag.item.project"), Value: ui18n.T("diag.value.unavailable"), Detail: err.Error(), Status: DiagnosticFailed}}}
	}
	manifestPath := ProjectManifestPath(project.Root)
	manifest, err := ReadProjectManifest(fs, manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return DiagnosticSection{Title: section.Title, Items: []DiagnosticItem{{Name: ui18n.T("diag.item.project"), Value: project.Name, Detail: ui18n.T("diag.project.no_manifest_detail"), Status: DiagnosticInfo}}}
		}
		return DiagnosticSection{Title: section.Title, Items: []DiagnosticItem{{Name: ui18n.T("diag.item.project"), Value: project.Name, Detail: err.Error(), Status: DiagnosticFailed}}}
	}
	runtimeName := manifest.Runtime
	if runtimeName == "" {
		runtimeName = ui18n.T("diag.project.default_runtime")
	}
	isolation := manifest.Isolation
	if isolation == "" {
		isolation = ui18n.T("diag.project.default_isolation")
	}
	section.Items = append(section.Items,
		DiagnosticItem{Name: ui18n.T("diag.item.project"), Value: project.Name, Detail: ui18n.T("diag.project.current_detail"), Status: DiagnosticInfo},
		DiagnosticItem{Name: ui18n.T("diag.item.declared_runtime"), Value: runtimeName, Status: DiagnosticInfo},
		DiagnosticItem{Name: ui18n.T("diag.item.declared_isolation"), Value: isolation, Status: DiagnosticInfo},
	)
	for _, p := range manifest.Providers {
		if p.Kind != ProviderLocal {
			continue
		}
		resolved, resolveErr := ResolveProvider(p)
		if resolveErr != nil {
			section.Items = append(section.Items, DiagnosticItem{
				Name: ui18n.T("diag.item.local_model_server"), Value: ui18n.T("diag.value.invalid"), Detail: resolveErr.Error(), Status: DiagnosticWarn,
			})
			break
		}
		probe := d.ProbeLocalServer
		if probe == nil {
			probe = func(pCtx context.Context, baseURL string) ([]string, error) {
				return ProbeLocalModelServer(pCtx, nil, baseURL)
			}
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		models, probeErr := probe(probeCtx, resolved.BaseURL)
		cancel()
		label := fmt.Sprintf("%s (%s)", resolved.Name, resolved.BaseURL)
		if probeErr != nil {
			section.Items = append(section.Items, DiagnosticItem{
				Name:   ui18n.T("diag.item.local_model_server"),
				Value:  label,
				Detail: ui18n.T("diag.project.local_server_unreachable_detail"),
				Status: DiagnosticWarn,
			})
		} else {
			section.Items = append(section.Items, DiagnosticItem{
				Name:   ui18n.T("diag.item.local_model_server"),
				Value:  label,
				Detail: ui18n.Tp("diag.project.local_server_reachable_detail", len(models), map[string]any{"Port": resolved.LocalPort}),
				Status: DiagnosticOK,
			})
		}
		break
	}
	if _, err := fs.ReadFile(ProjectUpdateJournalPath(project.Root)); err == nil {
		section.Items = append(section.Items, DiagnosticItem{
			Name: ui18n.T("diag.item.pending_project_update"), Value: ui18n.T("diag.value.recovery_needed"), Detail: ui18n.T("diag.project.pending_update_detail"), Status: DiagnosticWarn,
		})
	} else if !os.IsNotExist(err) {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.pending_project_update"), Value: ui18n.T("diag.value.unreadable"), Detail: err.Error(), Status: DiagnosticWarn})
	}

	packages, ids, localOnly, err := ReadProjectSkillDiagnosticState(fs, project.Root, stateDir, project.InstanceName())
	if err != nil {
		value := ui18n.T("diag.value.error")
		detail := err.Error()
		if len(ids) > 0 {
			value = ui18n.Tp("diag.project.selected_not_ready", len(ids), nil)
			detail = strings.Join(ids, ", ") + ": " + err.Error()
		}
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skills"), Value: value, Detail: detail, Status: DiagnosticFailed})
		if localOnly {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skill_storage"), Value: ui18n.T("diag.value.on_this_host"), Detail: ui18n.T("diag.project.skill_storage_local_detail"), Status: DiagnosticInfo})
		} else if len(ids) > 0 {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skill_storage"), Value: ui18n.T("diag.value.versioned"), Detail: ui18n.T("diag.project.skill_storage_versioned_detail"), Status: DiagnosticInfo})
		}
	} else if len(ids) == 0 {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skills"), Value: ui18n.T("diag.value.none_selected"), Status: DiagnosticInfo})
	} else {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skills"), Value: ui18n.Tp("diag.project.selected_count", len(ids), nil), Detail: strings.Join(ids, ", "), Status: DiagnosticOK})
		for _, pkg := range packages {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skill_artifact"), Value: pkg.ID, Detail: shortDigest(pkg.Lock.SHA256), Status: DiagnosticOK})
		}
		if localOnly {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skill_storage"), Value: ui18n.T("diag.value.on_this_host"), Detail: ui18n.T("diag.project.skill_storage_local_detail"), Status: DiagnosticInfo})
		} else {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.skill_storage"), Value: ui18n.T("diag.value.versioned"), Detail: ui18n.T("diag.project.skill_storage_versioned_detail"), Status: DiagnosticInfo})
		}
	}

	selected, err := ValidateMCPConnectorIDs(manifest.MCPConnectors)
	if err != nil {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.mcps"), Value: ui18n.T("diag.value.error"), Detail: err.Error(), Status: DiagnosticFailed})
	} else if len(selected) == 0 {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.mcps"), Value: ui18n.T("diag.value.none_selected"), Status: DiagnosticInfo})
	} else {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.mcps"), Value: ui18n.Tp("diag.project.selected_count", len(selected), nil), Detail: strings.Join(selected, ", "), Status: DiagnosticInfo})
		for _, choice := range MCPSelections() {
			if !containsMCPConnector(selected, choice.ID) {
				continue
			}
			if choice.Local {
				section.Items = append(section.Items, DiagnosticItem{Name: ui18n.Tf("diag.item.mcp_sandbox", map[string]any{"ID": choice.ID}), Value: ui18n.T("diag.value.selected"), Detail: ui18n.T("diag.project.mcp_sandbox_detail"), Status: DiagnosticInfo})
			} else {
				section.Items = append(section.Items, DiagnosticItem{Name: ui18n.Tf("diag.item.mcp_remote", map[string]any{"ID": choice.ID}), Value: ui18n.T("diag.value.selected"), Detail: ui18n.T("diag.project.mcp_remote_detail"), Status: DiagnosticInfo})
			}
		}
	}
	return section
}

func (d Diagnostics) credentialSection(ctx context.Context, fs FS, stateDir string) DiagnosticSection {
	section := DiagnosticSection{Title: ui18n.T("diag.section.credentials")}
	journal, err := ReadSetupJournal(fs, stateDir)
	verifyStore := d.VerifyStore
	if verifyStore == nil {
		verifyStore = func(ctx context.Context) (string, error) {
			return verifyCredentialStore(ctx, journal.StoreKind)
		}
	}
	storeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	storeKind, storeErr := verifyStore(storeCtx)
	cancel()
	if storeErr == nil {
		// The probe does not write, so it cannot promise a write will land.
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.keyring_availability"), Value: storeKind, Detail: ui18n.T("diag.cred.readonly_probe_ok_detail"), Status: DiagnosticOK})
	} else {
		var typed *StoreError
		if errors.As(storeErr, &typed) {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.keyring_availability"), Value: typed.State, Detail: ui18n.Tf("diag.cred.store_verify_failed_detail", map[string]any{"Kind": typed.Kind}), Status: DiagnosticWarn})
		} else {
			section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.keyring_availability"), Value: ui18n.T("diag.value.unverified"), Detail: ui18n.T("diag.cred.readonly_probe_failed_detail"), Status: DiagnosticWarn})
		}
	}
	if journal.StoreKind != "" {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.keyring"), Value: journal.StoreKind, Detail: ui18n.T("diag.cred.store_kind_only_detail"), Status: DiagnosticInfo})
	}
	// The inventory comes from the store, never from the journal: a setup
	// that finishes removes its journal, so the journal cannot prove that a
	// key is absent. Same read path and classification as 'auth status'.
	section.Items = append(section.Items, d.storedCredentialsItem(ctx))
	// The journal is reported as what it is: a resume marker, never an
	// inventory. It costs one read of the same small file already read
	// above; the extra read is what separates "absent" (no resume record)
	// from "present but at the first stage" (setup interrupted), which the
	// journal contents alone cannot distinguish.
	section.Items = append(section.Items, setupJournalItem(fs, stateDir, journal, err))
	if us, err := d.userSettings(fs); err != nil {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.user_settings"), Value: ui18n.T("diag.value.error"), Detail: err.Error(), Status: DiagnosticFailed})
	} else if us.CredentialRef != "" {
		section.Items = append(section.Items, DiagnosticItem{Name: ui18n.T("diag.item.default_key_ref"), Value: ui18n.T("diag.value.configured_fem"), Detail: ui18n.T("diag.cred.ref_omitted_detail"), Status: DiagnosticInfo})
	}
	return section
}

// storedCredentialsItem probes the credential store for every known kind and
// reports which ones hold a value. It reuses the runtime's own read path so
// doctor confirms exactly what a launch would confirm, instead of trusting the
// setup journal, which successful setup deletes. The value is discarded here:
// only kind names and the store that answered reach the report.
//
// Absence and unreadable are different claims, and the classification follows
// the read path's own semantics. A native keyring that refuses a read cannot
// distinguish "absent" from "locked", so that kind is named as unreadable and
// doctor declines to call the store empty. A host with no native keyring at
// all is not a failure: the run path resolves credentials from the consented
// file fallback there, so doctor still reports that inventory.
func (d Diagnostics) storedCredentialsItem(ctx context.Context) DiagnosticItem {
	detail := ui18n.T("diag.cred.read_from_keyring_detail")
	read := d.ReadCredential
	if read == nil {
		read = func(ctx context.Context, kind CredentialKind) (string, string, error) {
			return readStoredCredential(ctx, kind)
		}
	}
	var stored, unreadable, stores, absent []string
	// One deadline for the whole inventory, not one per kind: a keyring
	// daemon that is down would otherwise cost a timeout for every kind,
	// and a diagnostic must not take a multiple of its own budget to answer.
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for _, kind := range KnownCredentialKinds() {
		value, store, err := read(probeCtx, kind)
		switch {
		case err == nil && strings.TrimSpace(value) != "":
			stored = append(stored, string(kind))
			if store != "" && !slices.Contains(stores, store) {
				stores = append(stores, store)
			}
		case err == nil || IsCredentialNotFound(err):
			// The runtime's own read path collapses "native absent, fallback
			// missing or never consented" into ErrCredentialNotFound, so a
			// not-found outcome means the store genuinely holds nothing for
			// this kind. An empty value is an absence too, not a stored
			// credential. Anything else is a store that refused the read,
			// which is a different claim and is counted separately.
			absent = append(absent, string(kind))
		default:
			unreadable = append(unreadable, string(kind))
		}
	}
	if len(stored) == 0 && len(absent) == 0 {
		// Nothing was read at all, so nothing is known about the inventory.
		return DiagnosticItem{
			Name:   ui18n.T("diag.item.stored_keys"),
			Value:  ui18n.T("diag.value.not_read"),
			Status: DiagnosticWarn,
			Detail: ui18n.T("diag.cred.all_reads_refused_detail"),
		}
	}
	value := ui18n.T("diag.value.none_fem")
	status := DiagnosticInfo
	if len(stored) > 0 {
		value = strings.Join(stored, ", ")
		if len(stores) > 0 {
			detail = ui18n.Tf("diag.cred.read_from_stores_detail", map[string]any{
				"Stores": strings.Join(stores, " "+ui18n.T("diag.list.and")+" "),
			})
		}
		status = DiagnosticOK
	}
	if len(stored) == 0 && len(unreadable) == 0 {
		detail = ui18n.T("diag.cred.none_stored_detail")
	}
	if len(unreadable) > 0 {
		if len(stored) == 0 {
			value = ui18n.T("diag.value.unknown_fem_pl")
		} else {
			value = ui18n.Tf("diag.cred.partial_value", map[string]any{"Value": value})
		}
		return DiagnosticItem{
			Name:   ui18n.T("diag.item.stored_keys"),
			Value:  value,
			Status: DiagnosticWarn,
			Detail: ui18n.Tf("diag.cred.unreadable_detail", map[string]any{
				"Detail":     detail,
				"Unreadable": strings.Join(unreadable, ", "),
			}),
		}
	}
	return DiagnosticItem{Name: ui18n.T("diag.item.stored_keys"), Value: value, Detail: detail, Status: status}
}

// setupJournalItem reports the wizard's progress record as what it is: a
// resume marker. Its absence proves neither setup history nor credential absence.
func setupJournalItem(fs FS, stateDir string, journal SetupJournal, readErr error) DiagnosticItem {
	if readErr != nil {
		return DiagnosticItem{Name: ui18n.T("diag.item.setup_journal"), Value: ui18n.T("diag.value.error"), Detail: readErr.Error(), Status: DiagnosticFailed}
	}
	if _, err := fs.ReadFile(SetupJournalPath(stateDir)); err != nil {
		if os.IsNotExist(err) {
			return DiagnosticItem{Name: ui18n.T("diag.item.setup_journal"), Value: ui18n.T("diag.value.absent"), Detail: ui18n.T("diag.journal.absent_detail"), Status: DiagnosticInfo}
		}
		return DiagnosticItem{Name: ui18n.T("diag.item.setup_journal"), Value: ui18n.T("diag.value.unreadable"), Detail: ui18n.T("diag.journal.unreadable_detail"), Status: DiagnosticWarn}
	}
	value := string(journal.Stage)
	if value == "" {
		value = ui18n.T("diag.value.in_progress")
	}
	detail := ui18n.T("diag.journal.interrupted_detail")
	if len(journal.CredentialKinds) > 0 {
		detail = ui18n.Tf("diag.journal.interrupted_kinds_detail", map[string]any{
			"Kinds": strings.Join(journal.CredentialKinds, ", "),
		})
	}
	return DiagnosticItem{Name: ui18n.T("diag.item.setup_journal"), Value: value, Detail: detail, Status: DiagnosticWarn}
}

func verifyCredentialStore(ctx context.Context, preferred string) (string, error) {
	if preferred == "file" {
		store, err := NewFileCredentialStore()
		if err != nil {
			return "file", err
		}
		if err := store.Verify(ctx); err != nil {
			return store.Kind(), err
		}
		return store.Kind(), nil
	}
	store := DefaultCredentialStore()
	if store == nil {
		return "none", errors.New("native credential store is not supported on this platform")
	}
	if err := store.Verify(ctx); err != nil {
		return store.Kind(), err
	}
	return store.Kind(), nil
}

// ReadProjectSkillDiagnosticState validates only persisted project intent and
// reads the already-cached archives. It deliberately skips the launch loader:
// diagnostics must not acquire project locks or recover interrupted updates.
func ReadProjectSkillDiagnosticState(fs FS, projectRoot, stateDir, instance string) ([]SkillPackage, []string, bool, error) {
	manifest, err := ReadProjectManifest(fs, ProjectManifestPath(projectRoot))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		return nil, nil, false, err
	}
	lock, err := ReadLockfile(fs, ProjectLockPath(projectRoot))
	if err != nil {
		return nil, nil, false, err
	}
	if err := ValidateDependencySet(manifest, lock); err != nil {
		return nil, nil, false, err
	}
	ids, pins, localOnly := manifest.Skills, lock.Skills, manifest.SkillsLocalOnly
	if localOnly {
		path, err := LocalSkillSelectionsPath(stateDir, instance)
		if err != nil {
			return nil, nil, false, err
		}
		local, err := ReadLocalSkillSelections(fs, path)
		if err != nil {
			return nil, nil, false, err
		}
		ids, pins = local.Skills, local.Pins
	}
	packages, err := LoadLockedSkillPackages(ids, pins)
	if err != nil {
		return nil, append([]string(nil), ids...), localOnly, err
	}
	return packages, append([]string(nil), ids...), localOnly, nil
}

func (d Diagnostics) userSettings(fs FS) (UserSettings, error) {
	path, err := UserSettingsPath()
	if err != nil {
		return UserSettings{}, err
	}
	return ReadUserSettings(fs, path)
}

func shortDigest(digest string) string {
	if len(digest) <= 12 {
		return digest
	}
	return digest[:12]
}

func statusFor(ok bool) DiagnosticStatus {
	if ok {
		return DiagnosticOK
	}
	return DiagnosticFailed
}

func yesNo(ok bool) string {
	if ok {
		return ui18n.T("diag.value.ok")
	}
	return ui18n.T("diag.value.failed")
}

func humanFreeBytes(n int64) string {
	switch {
	case n < 0:
		return ui18n.T("diag.value.unknown_masc")
	case n >= 1<<30:
		return ui18n.Tf("diag.size.gib", map[string]any{"Value": fmt.Sprintf("%.1f", float64(n)/(1<<30))})
	case n >= 1<<20:
		return ui18n.Tf("diag.size.mib", map[string]any{"Value": fmt.Sprintf("%.1f", float64(n)/(1<<20))})
	default:
		return ui18n.Tf("diag.size.b", map[string]any{"Value": n})
	}
}

// DiagnosticSummaryPath returns a stable human-readable value for support
// logs; it contains no secret material.
func (r DiagnosticsReport) SummaryPath() string {
	var failed []string
	for _, section := range r.Sections {
		for _, item := range section.Items {
			if item.Status == DiagnosticFailed {
				failed = append(failed, section.Title+"/"+item.Name)
			}
		}
	}
	if len(failed) == 0 {
		return ui18n.T("diag.value.ok")
	}
	return ui18n.Tf("diag.summary.failed", map[string]any{"Items": strings.Join(failed, ", ")})
}
