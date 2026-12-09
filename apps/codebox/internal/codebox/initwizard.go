package codebox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// The minimal project setup (P12b). This file owns the decisions and the
// files they produce; the CLI layer owns the prompts. Splitting them is what
// makes the flow testable without a terminal, and it is the shape P11's global
// setup already uses (setupwizard.go).
//
// What the setup collects is exactly what the launch path applies, and nothing
// else: where the project is, how the agent is isolated, which model and
// curated remote MCPs it uses, how much machine it gets, and which credential
// it may use. A question whose answer nothing reads is worse than no question:
// instance naming derives from the root, and the versioned location is the
// only supported storage mode.

// InitAnswers is one set of project-setup decisions.
type InitAnswers struct {
	// Root is the project directory. It is required and must exist; it is
	// canonicalized through the same discovery the launch path uses, so the
	// file this writes is the file the launch reads (a Git worktree root, not
	// a subdirectory of one).
	Root string
	// Runtime and Isolation are the agent placement choices. Empty means the
	// built-in default (Microsandbox, full) rather than "unset in the file".
	Runtime   Runtime
	Isolation Isolation
	// RuntimeConfig carries optional non-secret runtime-plugin JSON settings
	// collected from RuntimePlugin.ConfigFields.
	RuntimeConfig json.RawMessage
	// Model is the OpenCode model id. Empty keeps the built-in default.
	Model string
	// Models is the set of enabled models for this project. ModelsSet
	// distinguishes an explicit selection from an untouched default.
	Models    []string
	ModelsSet bool
	// CPUs and MemoryMB size the guest. Zero means the built-in default.
	CPUs     int
	MemoryMB int
	// CredentialRef names the credential this project may use (a P08
	// reference). Empty means the global default resolution applies.
	CredentialRef string
	// Providers records the provider/endpoint/reference choices for this
	// project. Empty is the legacy user-level provider contract.
	Providers []ProviderSettings
	// GitHubWorkflow records the user's project-init choice to approve the
	// optional GitHub binding on this host. It is not written to the manifest:
	// binding approval is a local trust decision (P09).
	GitHubWorkflow bool
	// GitHubRemote is the sanitized origin shown in the review. It is derived
	// from the host Git config and is not persisted by InitWizard.
	GitHubRemote GitHubRemote
	// Skills are catalogue IDs selected by this init invocation. SkillsSet
	// distinguishes an unchanged empty answer from an explicit deselection.
	Skills    []string
	SkillsSet bool
	// RetainedSkills lists selected IDs that are absent from the current
	// skill catalogue. Plan preserves their existing pins verbatim instead
	// of resolving them again, so a catalogue rotation cannot drop a pin
	// the project already carries. Only meaningful with SkillsSet.
	RetainedSkills []string
	// SkillsLocalOnly stores selections and pins outside the checkout. Its
	// boolean has a separate presence bit so a rerun preserves current mode.
	SkillsLocalOnly    bool
	SkillsLocalOnlySet bool
	// MCPConnectors is the selected curated remote connector set. MCPsSet
	// distinguishes an unchanged empty answer from explicit deselection.
	MCPConnectors []string
	MCPsSet       bool
	// KnownSkills is the catalogue inventory seen during the run, used only
	// to record 0/1 statistics for every skill (issue #181). It never reaches
	// the manifest.
	KnownSkills []string
	// GitHubCase records which of the four #169 situations applied (1..4).
	// Zero means "unknown" (non-interactive flags, unsupported runtime).
	GitHubCase int
	// Harness records the coding agent plugin ID chosen in the wizard.
	Harness string
	// AgentConfig carries optional non-secret agent-plugin JSON settings
	// collected from AgentPlugin.ConfigFields.
	AgentConfig json.RawMessage
	// Advanced records that the user opened the advanced settings.
	Advanced bool
	// Replace records explicit caller consent (`codebox init --replace`) to
	// overwrite an existing manifest, including regenerating an obsolete
	// pre-v9 manifest into v9.
	Replace bool
	// LocalServerApproved / LocalServerCleared record explicit interactive
	// changes to the host-local model server so initRun can update host
	// approval in settings.json accordingly (never persisted in project.json).
	LocalServerApproved bool
	LocalServerCleared  bool
}

// InitWizard validates project setup answers and writes what they imply.
// The seams keep every external dependency out of the flow: the model
// catalogue, the file system, and the review screen.
type InitWizard struct {
	FS FS
	// Registry optionally supplies the compiled/injected plugin registry so
	// Plan validates runtime, agent, isolation, loopback, GitHub, and skill
	// compatibility strictly via plugin capabilities instead of hardcoded IDs.
	Registry *plugin.Registry
	// HostResources enforces the detected host capacity ceiling and adds
	// interactive review warnings for allocations that leave little headroom.
	// Nil leaves the pure planner usable without host-dependent policy.
	HostResources *HostResources
	// StateDir contains host-local per-project settings used only when the
	// user explicitly selects local-only skill storage.
	StateDir string
	// ValidateModel checks a model against the provider catalogue (P10). Nil
	// skips validation; a rejection is an error (the answer must change), an
	// unreachable catalogue is a warning (the model is still recorded).
	ValidateModel func(model string) (warning string, err error)
	// Print receives the review screen. Nil means stdout.
	Print func(string)
	// ResolveSkills pins and caches selected catalogue entries. Nil selects
	// the production pinned catalogue; tests inject fixture content.
	ResolveSkills func(context.Context, []string) ([]ProjectSkill, map[string]SkillLock, error)
	// VerifySkills checks that each selected skill has a valid cached artifact.
	// Nil selects the normal verified-cache loader.
	VerifySkills func([]string, map[string]SkillLock) error
	// ProbeRemoteMCP probes a selected remote connector for the review
	// screen. Nil selects the production MCP initialize handshake; a probe
	// failure becomes a review warning, not an error.
	ProbeRemoteMCP func(context.Context, MCPConnector) error
	// ResolveDefaultModel returns the model reference that applies when the
	// user keeps the setup default (empty model answer). Nil uses the embedded
	// default, keeping the pure planner free of host state (#312).
	ResolveDefaultModel func() string
	// Expert marks an invocation that provided an init flag: the interactive
	// review keeps its technical detail (skill revisions, credential
	// reference) for those runs (#312).
	Expert bool
}

// Note on the FS seam: it carries the manifest and lockfile. Path validation
// (does the root exist, is it a directory, is it inside a worktree) uses the
// real filesystem, because those are host paths the user is asserting about
// rather than content this component owns.

func (w InitWizard) fs() FS {
	if w.FS != nil {
		return w.FS
	}
	return DefaultFS
}

func (w InitWizard) stateDir() string {
	if w.StateDir != "" {
		return w.StateDir
	}
	return DefaultStateDir()
}

func (w InitWizard) print(msg string) {
	if w.Print != nil {
		w.Print(msg)
		return
	}
	fmt.Print(msg)
}

// InitPlan is a validated set of answers: what will be written, and what the
// user should know before confirming.
type InitPlan struct {
	Answers InitAnswers
	// GuestCPUs and GuestMemoryMB are the effective values shown in review.
	// Zero-valued answer fields remain implicit in the manifest.
	GuestCPUs     int
	GuestMemoryMB int
	// ManifestPath and LockPath are the files Apply will write, in the
	// checkout. They are the same paths the launch path reads.
	ManifestPath string
	LockPath     string
	// ExistingManifest is the manifest already on disk, if any. Apply refuses
	// to replace it unless it is told to, so a re-run cannot silently discard
	// decisions someone else committed.
	ExistingManifest *ProjectManifest
	// ReplacingLegacyManifest is true when an obsolete pre-v9 manifest was
	// detected during `codebox init --replace` and will be replaced with v9.
	ReplacingLegacyManifest bool
	// Warnings are non-fatal notes shown in the review.
	Warnings            []string
	SkillEntries        []ProjectSkill
	SkillLocks          map[string]SkillLock
	LocalSkillsPath     string
	InstructionsPath    string
	InstructionsBefore  string
	InstructionsAfter   string
	InstructionsExisted bool
	InstructionsChanged bool
	// MCPChecks and FileChanges describe the interactive review. A local MCP
	// has no host endpoint to probe; it is described separately by the review.
	MCPChecks   []InitMCPCheck
	FileChanges []InitFileChange
	// DefaultModelName is the display name of the model that applies when no
	// model was chosen: the setup default, or the embedded default (#312).
	DefaultModelName string
	// RuntimeDisplayName, AgentDisplayName, and RuntimeWorkspaceSealed carry
	// plugin-supplied labels and workspace isolation capability for review
	// screens when InitWizard.Registry is configured.
	RuntimeDisplayName     string
	AgentDisplayName       string
	RuntimeWorkspaceSealed bool
	// Expert keeps technical detail in the interactive review for invocations
	// that provided an init flag (#312).
	Expert bool
	// These snapshots protect the file summary from changes made while the
	// review is open. AGENTS.md remains a deliberate merge, not a whole-file
	// precondition, so unrelated user text is preserved.
	lockfileSnapshot   reviewedFileSnapshot
	localSkillSnapshot reviewedFileSnapshot
}

type reviewedFileSnapshot struct {
	data    []byte
	existed bool
}

func readReviewedFileSnapshot(fs FS, path string) (reviewedFileSnapshot, error) {
	data, err := fs.ReadFile(path)
	if err == nil {
		return reviewedFileSnapshot{data: data, existed: true}, nil
	}
	if os.IsNotExist(err) {
		return reviewedFileSnapshot{}, nil
	}
	return reviewedFileSnapshot{}, err
}

func (s reviewedFileSnapshot) validateCurrent(fs FS, path string) error {
	current, err := readReviewedFileSnapshot(fs, path)
	if err != nil {
		return fmt.Errorf("impossible de relire %s avant Apply : %w", path, err)
	}
	if current.existed != s.existed || !bytes.Equal(current.data, s.data) {
		return fmt.Errorf("%s a changé après la revue ; relancez init pour revoir les fichiers actuels avant d'appliquer", path)
	}
	return nil
}

// InitMCPCheck is the result of one remote MCP handshake. Checked is false
// only when no probe is available, so a missing probe is never shown as a
// successful connection.
type InitMCPCheck struct {
	ID        string
	Endpoint  string
	Checked   bool
	Reachable bool
}

// InitFileChange is one file Apply will create or update. Local-only skill
// state lives outside the project and is identified as such in the review.
type InitFileChange struct {
	Path        string
	Description string
	Existed     bool
	Local       bool
}

type managedFileMutation struct {
	path  string
	mode  os.FileMode
	write func() error
}

type managedFileSnapshot struct {
	path   string
	data   []byte
	mode   os.FileMode
	exists bool
}

func applyManagedFileMutations(fs FS, mutations []managedFileMutation) error {
	snapshots := make([]managedFileSnapshot, len(mutations))
	for i, mutation := range mutations {
		snapshot := managedFileSnapshot{path: mutation.path, mode: mutation.mode}
		if info, err := os.Lstat(mutation.path); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s est un lien symbolique ; refus de remplacer des données gérées", mutation.path)
			}
			if info.Mode().IsRegular() {
				snapshot.mode = info.Mode().Perm()
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		data, err := fs.ReadFile(mutation.path)
		if err == nil {
			snapshot.data, snapshot.exists = data, true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("instantané de %s avant Apply : %w", mutation.path, err)
		}
		snapshots[i] = snapshot
	}
	for i, mutation := range mutations {
		if err := mutation.write(); err != nil {
			var rollbackErrors []string
			for j := i - 1; j >= 0; j-- {
				snapshot := snapshots[j]
				if snapshot.exists {
					if rollbackErr := atomicWrite(fs, snapshot.path, snapshot.data, snapshot.mode); rollbackErr != nil {
						rollbackErrors = append(rollbackErrors, fmt.Sprintf("restauration de %s : %v", snapshot.path, rollbackErr))
					}
				} else if rollbackErr := fs.Remove(snapshot.path); rollbackErr != nil && !os.IsNotExist(rollbackErr) {
					rollbackErrors = append(rollbackErrors, fmt.Sprintf("suppression de %s : %v", snapshot.path, rollbackErr))
				}
			}
			if len(rollbackErrors) > 0 {
				return fmt.Errorf("échec d'Apply (%v) et retour arrière incomplet : %s", err, strings.Join(rollbackErrors, "; "))
			}
			return err
		}
	}
	return nil
}

// subtractSkillIDs returns the elements of ids that do not appear in
// remove, preserving ids order.
func subtractSkillIDs(ids, remove []string) []string {
	if len(remove) == 0 {
		return ids
	}
	excluded := make(map[string]bool, len(remove))
	for _, id := range remove {
		excluded[id] = true
	}
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		if !excluded[id] {
			kept = append(kept, id)
		}
	}
	return kept
}

// Plan validates the answers and resolves what they imply. It reads only the
// existing manifest; nothing is written here, so a user can see the review and
// walk away.
func (w InitWizard) Plan(answers InitAnswers) (InitPlan, error) {
	plan := InitPlan{Answers: answers}
	plan.Expert = w.Expert
	fs := w.fs()

	given := strings.TrimSpace(answers.Root)
	if given == "" {
		return plan, fmt.Errorf("la racine du projet est requise")
	}
	// The same discovery the launch path uses, so the two cannot disagree: a
	// directory inside a Git worktree resolves to the worktree root, and
	// writing a manifest anywhere else would be a manifest nothing reads.
	pc, err := DiscoverProject(given)
	if err != nil {
		return plan, fmt.Errorf("racine du projet %s : %w", given, err)
	}
	info, err := os.Stat(pc.Root)
	if err != nil {
		return plan, fmt.Errorf("racine du projet %s : %w", given, err)
	}
	if !info.IsDir() {
		return plan, fmt.Errorf("la racine du projet %s n'est pas un dossier", pc.Root)
	}
	plan.Answers.Root = pc.Root
	// Warn only when the user named a directory that is genuinely INSIDE the
	// worktree: the same directory spelled differently (macOS /var for
	// /private/var, a Windows 8.3 short name) is not a surprise worth a
	// warning, and warning about it would be noise on every launch.
	// The absolute form comes first: a relative path never prefix-matches the
	// absolute root, so a relative nested root would lose the notice.
	if abs, err := filepath.Abs(strings.TrimSpace(answers.Root)); err == nil {
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			if resolved != pc.Root && strings.HasPrefix(resolved, pc.Root+string(filepath.Separator)) {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("la racine du projet est %s (et non %s) : le fichier de configuration couvre toute cette copie de travail", pc.Root, resolved))
			}
		}
	}

	var (
		rtPlugin              plugin.RuntimePlugin
		agPlugin              plugin.AgentPlugin
		rt                    Runtime
		supportsHostLoopback  bool
		supportsGitHub        bool
		sealedWorkspace       bool
		requiresReliableTools bool
	)
	if w.Registry != nil {
		var rerr error
		rtPlugin, rerr = w.Registry.ResolveRuntime(string(answers.Runtime))
		if rerr != nil {
			return plan, rerr
		}
		rt = Runtime(rtPlugin.Meta().ID)
		plan.RuntimeDisplayName = rtPlugin.Meta().DisplayName
		caps := rtPlugin.Capabilities()
		supportsHostLoopback = caps.SupportsHostLoopback
		supportsGitHub = caps.WorkspaceMode == plugin.WorkspaceSealed && caps.SecretTransport == plugin.SecretTransportProxy
		sealedWorkspace = caps.WorkspaceMode == plugin.WorkspaceSealed
	} else {
		runtimeName := answers.Runtime
		if runtimeName == "" {
			runtimeName = RuntimeMicrosandbox
		}
		var rerr error
		rt, rerr = parseRuntimeName(string(runtimeName))
		if rerr != nil {
			return plan, rerr
		}
		supportsHostLoopback = rt == RuntimeMicrosandbox
		supportsGitHub = rt == RuntimeMicrosandbox
		sealedWorkspace = rt == RuntimeMicrosandbox
	}
	plan.Answers.Runtime = rt
	plan.RuntimeWorkspaceSealed = sealedWorkspace
	if !supportsHostLoopback && w.hasHostLoopbackProvider(answers.Providers) {
		if rtPlugin != nil && rt != RuntimeAgentVM {
			return plan, fmt.Errorf("un serveur de modèles local nécessite un runtime prenant en charge l'accès loopback hôte (%s ne le prend pas en charge)", rtPlugin.Meta().DisplayName)
		}
		return plan, fmt.Errorf("un serveur de modèles local n'est pris en charge qu'avec Microsandbox")
	}
	if answers.GitHubWorkflow {
		if !supportsGitHub {
			if rtPlugin != nil && rt != RuntimeAgentVM {
				return plan, fmt.Errorf("le flux GitHub protégé de la sandbox exige un runtime avec workspace scellé et proxy de secrets (%s ne le prend pas en charge)", rtPlugin.Meta().DisplayName)
			}
			return plan, fmt.Errorf("le flux GitHub protégé de la sandbox exige le runtime microsandbox")
		}
		remote, err := ParseGitHubRemote(answers.GitHubRemote.URL)
		if err != nil || remote != answers.GitHubRemote {
			return plan, fmt.Errorf("le flux GitHub de la sandbox exige un remote origin GitHub.com")
		}
		plan.Answers.GitHubRemote = remote
	}

	iso := answers.Isolation
	if iso == "" {
		iso = IsolationFull
	}
	iso, err = ResolveIsolation(string(iso), "")
	if err != nil {
		return plan, err
	}
	plan.Answers.Isolation = iso

	var harness Harness
	if w.Registry != nil {
		var aerr error
		agPlugin, aerr = w.Registry.ResolveAgent(string(answers.Harness))
		if aerr != nil {
			return plan, aerr
		}
		harness = Harness(agPlugin.Meta().ID)
		plan.AgentDisplayName = agPlugin.Meta().DisplayName
		requiresReliableTools = agPlugin.Capabilities().RequiresReliableToolStream
		if iso == IsolationBackend && agPlugin.Capabilities().RequiresFullIsolation {
			if harness == HarnessPi {
				return plan, ValidateHarnessIsolation(harness, iso)
			}
			return plan, fmt.Errorf("%s exige l'isolation complète : choisissez l'isolation full ou un autre agent", agPlugin.Meta().DisplayName)
		}
		if rtPlugin != nil {
			if cerr := plugin.ValidateCompatibility(plugin.CompatibilityRequest{
				Runtime:   rtPlugin,
				Agent:     agPlugin,
				Isolation: plugin.Isolation(iso),
			}); cerr != nil {
				return plan, cerr
			}
		}
	} else {
		var herr error
		harness, herr = ResolveHarness(string(answers.Harness))
		if herr != nil {
			return plan, herr
		}
		if err := ValidateHarnessIsolation(harness, iso); err != nil {
			return plan, err
		}
		requiresReliableTools = harness == HarnessPi
	}
	plan.Answers.Harness = string(harness)
	// The recap names the model a project with no model answer will launch
	// with, and that fallback depends on the agent's tool-stream capability.
	resolvedDefault := w.resolveDefaultModel(requiresReliableTools)
	plan.DefaultModelName = initReviewModelName(resolvedDefault)

	if model := strings.TrimSpace(answers.Model); model != "" {
		plan.Answers.Model = model
		// A model the chosen agent cannot reliably stream tool calls with is
		// refused before anything is written (#347).
		if requiresReliableTools {
			if reason := PiUnsupportedModelReason(model); reason != "" {
				if harness == HarnessPi || agPlugin == nil {
					return plan, fmt.Errorf("%s. Ce modèle est écarté pour Pi : choisissez un autre modèle principal, ou OpenCode", reason)
				}
				return plan, fmt.Errorf("%s. Ce modèle est écarté pour %s : choisissez un autre modèle principal", reason, agPlugin.Meta().DisplayName)
			}
		}
		if w.ValidateModel != nil {
			warning, err := w.ValidateModel(model)
			if err != nil {
				return plan, err
			}
			if warning != "" {
				plan.Warnings = append(plan.Warnings, warning)
			}
		}
	} else if requiresReliableTools && resolvedDefault != "" {
		plan.Answers.Model = resolvedDefault
	}

	if answers.CPUs != 0 {
		if answers.CPUs < 0 || answers.CPUs > MaxSandboxCPUs {
			return plan, fmt.Errorf("les processeurs doivent être entre 1 et %d, reçu %d", MaxSandboxCPUs, answers.CPUs)
		}
	}
	if answers.MemoryMB != 0 {
		if answers.MemoryMB < 0 || answers.MemoryMB > MaxSandboxMemoryMB {
			return plan, fmt.Errorf("la mémoire doit être entre 1 et %d MiB, reçu %d", MaxSandboxMemoryMB, answers.MemoryMB)
		}
	}
	if w.HostResources != nil {
		cpus := resolvedCPUs(answers.CPUs)
		memoryMB := resolvedMemoryMB(answers.MemoryMB)
		if answers.CPUs == 0 {
			cpus = RecommendedDefaultGuestCPUs(w.HostResources.CPUs)
		}
		if answers.MemoryMB == 0 {
			memoryMB = RecommendedDefaultGuestMemoryMB(w.HostResources.MemoryMB)
		}
		if err := ValidateGuestResources(*w.HostResources, cpus, memoryMB); err != nil {
			return plan, err
		}
		plan.Warnings = append(plan.Warnings, GuestResourceWarnings(*w.HostResources, cpus, memoryMB)...)
		plan.GuestCPUs, plan.GuestMemoryMB = cpus, memoryMB
	} else {
		plan.GuestCPUs = resolvedCPUs(answers.CPUs)
		plan.GuestMemoryMB = resolvedMemoryMB(answers.MemoryMB)
	}

	plan.ManifestPath = ProjectManifestPath(pc.Root)
	plan.LockPath = ProjectLockPath(pc.Root)

	if existing, err := ReadProjectManifest(fs, plan.ManifestPath); err == nil {
		plan.ExistingManifest = &existing
	} else if errors.Is(err, ErrLegacySchema) && answers.Replace {
		plan.ReplacingLegacyManifest = true
		plan.Warnings = append(plan.Warnings, "un manifeste de projet obsolète (schéma antérieur à v9) sera remplacé par un nouveau manifeste v9")
	} else if !os.IsNotExist(err) {
		// A present-but-unreadable manifest is a real problem: the setup must
		// not present a review that quietly ignores it.
		return plan, err
	}

	// A rerun without skill flags preserves the prior selection and pin. An
	// explicit selection resolves now so the review can show the exact source
	// revision and content digest before Apply changes project files.
	selected := []string(nil)
	localOnly := false
	oldLocalOnly := false
	var lock Lockfile
	var existingPins map[string]SkillLock
	if plan.ExistingManifest != nil {
		if !answers.MCPsSet {
			plan.Answers.MCPConnectors = append([]string(nil), plan.ExistingManifest.MCPConnectors...)
		}
		if !answers.ModelsSet && len(answers.Models) == 0 && len(plan.ExistingManifest.Models) > 0 {
			plan.Answers.Models = append([]string(nil), plan.ExistingManifest.Models...)
		}
		selected = append(selected, plan.ExistingManifest.Skills...)
		oldLocalOnly = plan.ExistingManifest.SkillsLocalOnly
		localOnly = oldLocalOnly
		if oldLocalOnly {
			plan.LocalSkillsPath, err = LocalSkillSelectionsPath(w.stateDir(), pc.InstanceName())
			if err != nil {
				return plan, err
			}
			local, readErr := ReadLocalSkillSelections(fs, plan.LocalSkillsPath)
			if readErr != nil {
				return plan, readErr
			}
			selected = append([]string(nil), local.Skills...)
			plan.SkillLocks = local.Pins
			existingPins = local.Pins
		} else if len(plan.ExistingManifest.Skills) > 0 && !answers.SkillsSet {
			lock, err = ReadLockfile(fs, plan.LockPath)
			if err != nil {
				return plan, err
			}
			plan.SkillLocks = lock.Skills
			existingPins = lock.Skills
		} else if answers.SkillsSet && len(answers.RetainedSkills) > 0 {
			// A selection that retains out-of-catalogue pins needs the
			// lockfile even though the selection itself changed: the
			// retained pins are merged below, not resolved.
			lock, err = ReadLockfile(fs, plan.LockPath)
			if err != nil {
				return plan, err
			}
			existingPins = lock.Skills
		}
	}
	if answers.MCPsSet {
		connectors, err := ValidateMCPNewSelection(answers.MCPConnectors)
		if err != nil {
			return plan, err
		}
		plan.Answers.MCPConnectors = connectors
	}
	// Check every selected remote MCP for the interactive recap (#168, #171).
	// A failed handshake stays a warning: it must not prevent the user from
	// saving a configuration for a temporarily unavailable endpoint.
	// Withdrawn connectors are deliberately not contacted.
	for _, connector := range MCPConnectors() {
		if !containsMCPConnector(plan.Answers.MCPConnectors, connector.ID) {
			continue
		}
		check := InitMCPCheck{ID: connector.ID, Endpoint: connector.Endpoint}
		probe := w.ProbeRemoteMCP
		if probe == nil {
			probe = ProbeRemoteMCPFunc
		}
		if probe != nil {
			check.Checked = true
			if err := probe(context.Background(), connector); err != nil {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf(
					"le test d'accès à %s a échoué : %v", connector.Endpoint, err))
			} else {
				check.Reachable = true
			}
		}
		plan.MCPChecks = append(plan.MCPChecks, check)
	}
	if answers.SkillsLocalOnlySet {
		localOnly = answers.SkillsLocalOnly
	}
	if answers.SkillsSet {
		selected = append([]string(nil), answers.Skills...)
		// Retained skills are absent from the current catalogue, so they
		// cannot be resolved again: keep their existing pins verbatim and
		// resolve only the rest. The selection still lists them, so the
		// manifest, review, and managed instructions keep the pin the
		// project already carries.
		resolvable := selected
		if len(answers.RetainedSkills) > 0 {
			resolvable = subtractSkillIDs(selected, answers.RetainedSkills)
		}
		if len(resolvable) > 0 {
			if !sealedWorkspace {
				if err := validateProjectSkillRuntime(plan.Answers.Runtime, resolvable); err != nil {
					return plan, err
				}
			}
			resolve := w.ResolveSkills
			if resolve == nil {
				resolve = ResolveProjectSkills
			}
			plan.SkillEntries, plan.SkillLocks, err = resolve(context.Background(), resolvable)
			if err != nil {
				return plan, err
			}
		} else {
			plan.SkillLocks = map[string]SkillLock{}
		}
		for _, id := range answers.RetainedSkills {
			pin, ok := existingPins[id]
			if !ok {
				return plan, fmt.Errorf("le skill conservé %q n'a aucune révision existante à préserver", id)
			}
			if plan.SkillLocks == nil {
				plan.SkillLocks = map[string]SkillLock{}
			}
			plan.SkillLocks[id] = pin
		}
	}
	plan.Answers.Skills = selected
	plan.Answers.SkillsSet = answers.SkillsSet
	plan.Answers.SkillsLocalOnly = localOnly
	plan.Answers.SkillsLocalOnlySet = answers.SkillsLocalOnlySet
	if !sealedWorkspace {
		if err := validateProjectSkillRuntime(plan.Answers.Runtime, selected); err != nil {
			return plan, err
		}
	}
	if len(selected) > 0 && len(plan.SkillLocks) == 0 {
		return plan, fmt.Errorf("les skills sélectionnés n'ont aucune donnée de verrouillage pinnée")
	}
	if len(selected) > 0 {
		verifySkills := w.VerifySkills
		if verifySkills == nil {
			verifySkills = func(ids []string, locks map[string]SkillLock) error {
				_, err := LoadLockedSkillPackages(ids, locks)
				return err
			}
		}
		if err := verifySkills(selected, plan.SkillLocks); err != nil {
			return plan, err
		}
	}
	if localOnly {
		if plan.LocalSkillsPath == "" {
			plan.LocalSkillsPath, err = LocalSkillSelectionsPath(w.stateDir(), pc.InstanceName())
			if err != nil {
				return plan, err
			}
		}
	}
	// The managed zone is claimed only when this plan can change it: a
	// selection with pins or the Microsandbox standing guidance rewrites
	// the zone, and so does a stale zone left by an earlier versioned
	// setup (a local-only strip removes it, a merge refreshes it).
	instructionsPath := filepath.Join(pc.Root, "AGENTS.md")
	needsZone := !localOnly && (len(selected) > 0 || plan.Answers.Runtime == RuntimeMicrosandbox)
	if !needsZone {
		// No AGENTS.md at all reads as no zone; an unreadable or
		// non-regular entry fails closed, same as a zone, and the
		// validation below refuses it.
		needsZone = managedZoneAt(instructionsPath)
	}
	if needsZone {
		plan.InstructionsPath = instructionsPath
		if info, statErr := os.Lstat(plan.InstructionsPath); statErr == nil {
			if !info.Mode().IsRegular() {
				return plan, fmt.Errorf("%s n'est pas un fichier régulier ; refus de modifier les instructions gérées", plan.InstructionsPath)
			}
			plan.InstructionsExisted = true
			data, readErr := fs.ReadFile(plan.InstructionsPath)
			if readErr != nil {
				return plan, readErr
			}
			plan.InstructionsBefore = string(data)
		} else if !os.IsNotExist(statErr) {
			return plan, statErr
		}
		if localOnly {
			plan.InstructionsAfter, err = RemoveManagedInstructions(plan.InstructionsBefore)
		} else {
			plan.InstructionsAfter, err = MergeManagedInstructions(plan.InstructionsBefore, selected, plan.SkillLocks, plan.Answers.Runtime)
		}
		if err != nil {
			return plan, err
		}
		plan.InstructionsChanged = plan.InstructionsBefore != plan.InstructionsAfter
	}
	plan.lockfileSnapshot, err = readReviewedFileSnapshot(fs, plan.LockPath)
	if err != nil {
		return plan, err
	}
	plan.FileChanges = []InitFileChange{
		{Path: plan.ManifestPath, Description: "configuration du projet", Existed: plan.ExistingManifest != nil},
		{Path: plan.LockPath, Description: "références des dépendances du projet", Existed: plan.lockfileSnapshot.existed},
	}
	if localOnly {
		plan.localSkillSnapshot, err = readReviewedFileSnapshot(fs, plan.LocalSkillsPath)
		if err != nil {
			return plan, err
		}
		plan.FileChanges = append(plan.FileChanges, InitFileChange{
			Path: plan.LocalSkillsPath, Description: "skills conservés sur ce poste", Existed: plan.localSkillSnapshot.existed, Local: true,
		})
	}
	if plan.InstructionsChanged {
		description := "section codebox ajoutée"
		before, _ := managedSkillZone(plan.InstructionsBefore)
		if before != "" {
			description = "section codebox modifiée"
		}
		plan.FileChanges = append(plan.FileChanges, InitFileChange{
			Path: plan.InstructionsPath, Description: description, Existed: plan.InstructionsExisted,
		})
	}
	if !pc.IsGit {
		plan.Warnings = append(plan.Warnings, "ce dossier n'est pas un repo Git : le fichier de configuration dans .codebox/ ne sera pas versionné avec le projet")
	}
	return plan, nil
}

func (w InitWizard) hasHostLoopbackProvider(providers []ProviderSettings) bool {
	if w.Registry != nil {
		for _, ps := range providers {
			if p, err := w.Registry.Provider(strings.TrimSpace(string(ps.Kind))); err == nil {
				if p.Capabilities().RequiresHostLoop {
					return true
				}
				continue
			}
			if ps.Kind == ProviderLocal && strings.TrimSpace(ps.BaseURL) != "" {
				return true
			}
		}
		return false
	}
	return localProviderBaseURL(providers) != ""
}

// resolveDefaultModel is the model a project with no model answer launches
// with: the caller-provided setup default, or the embedded default when the
// seam is unset or empty. Agents requiring reliable tool streaming fall back
// to the first curated default that satisfies that contract (#347).
func (w InitWizard) resolveDefaultModel(requiresReliableTools bool) string {
	model := ""
	if w.ResolveDefaultModel != nil {
		model = strings.TrimSpace(w.ResolveDefaultModel())
	}
	if model != "" && PiUnsupportedModelReason(model) == "" {
		return model
	}
	if requiresReliableTools {
		if piDefault := piDefaultModelRef(); piDefault != "" {
			return piDefault
		}
	}
	if model != "" {
		return model
	}
	return defaultOpencodeModel
}

// FormatInteractiveInitReview is the concise, shared interactive recap (#171).
// The non-interactive FormatInitReview intentionally remains the detailed
// --yes output, including its pinned skill revisions and content digests.
func FormatInteractiveInitReview(plan InitPlan) string {
	var b strings.Builder
	a := plan.Answers
	row := func(label, value string) { fmt.Fprintf(&b, "  %-12s %s\n", label, value) }
	continuation := func(value string) { fmt.Fprintf(&b, "                %s\n", value) }
	fmt.Fprintf(&b, "Récapitulatif du projet : %s\n\n", filepath.Base(a.Root))

	if len(a.Skills) == 0 {
		row("Skills", "aucune sélectionnée")
	} else {
		names := make([]string, 0, len(a.Skills))
		for _, id := range a.Skills {
			names = append(names, strings.TrimPrefix(id, "official/"))
		}
		storage := "(avec le projet)"
		if a.SkillsLocalOnly {
			storage = "(sur ce poste)"
		}
		row("Skills", strings.Join(names, ", ")+"                "+storage)
		if plan.Expert {
			for _, id := range a.Skills {
				if lock := plan.SkillLocks[id]; lock.Revision != "" {
					continuation(fmt.Sprintf("%s : révision %s", id, lock.Revision))
				}
			}
		}
	}

	if len(a.MCPConnectors) == 0 {
		row("MCP", "aucun sélectionné")
	}
	checked := make(map[string]InitMCPCheck, len(plan.MCPChecks))
	for _, check := range plan.MCPChecks {
		checked[check.ID] = check
	}
	firstMCP := true
	writeMCP := func(id, detail string) {
		if firstMCP {
			row("MCP", detail)
			firstMCP = false
		} else {
			continuation(detail)
		}
	}
	for _, connector := range MCPConnectors() {
		if !containsMCPConnector(a.MCPConnectors, connector.ID) {
			continue
		}
		check := checked[connector.ID]
		status := "⚠️ accès non vérifié"
		if check.Checked {
			status = "⚠️ injoignable"
			if check.Reachable {
				status = "✅ joignable"
			}
		}
		writeMCP(connector.ID, fmt.Sprintf("%s → %s   %s", connector.ID, connector.Endpoint, status))
	}
	for _, choice := range BrowserMCPs() {
		if containsMCPConnector(a.MCPConnectors, choice.ID) {
			writeMCP(choice.ID, choice.ID+" — "+choice.Description+" ; installation au premier lancement")
		}
	}
	for _, id := range a.MCPConnectors {
		if reason, removed := RemovedMCPIDs[id]; removed {
			writeMCP(id, id+" : non repris — "+reason)
		}
	}

	if a.GitHubWorkflow {
		row("GitHub", "pull requests en draft sur "+a.GitHubRemote.Repo)
	} else {
		row("GitHub", "non (récupération par codebox workspace apply)")
		continuation("une autorisation déjà enregistrée sur ce poste reste inchangée")
	}

	isolation := "complète"
	if a.Isolation == IsolationBackend {
		isolation = "partielle"
	}
	cpuLabel := "processeurs"
	if plan.GuestCPUs == 1 {
		cpuLabel = "processeur"
	}
	runtimeName := plan.RuntimeDisplayName
	if runtimeName == "" {
		runtimeName = string(a.Runtime)
		if a.Runtime == RuntimeMicrosandbox {
			runtimeName = "Microsandbox"
		}
	}
	row("Sandbox", fmt.Sprintf("%s, isolation %s, %d %s, %s", runtimeName, isolation, plan.GuestCPUs, cpuLabel, formatInitReviewMemory(plan.GuestMemoryMB)))
	model := initReviewModelName(a.Model)
	if a.Model == "" && plan.DefaultModelName != "" {
		model = plan.DefaultModelName
	}
	agentLabel := plan.AgentDisplayName
	if agentLabel == "" {
		if resolved, err := ResolveHarness(a.Harness); err == nil {
			agentLabel = resolved.DisplayName()
		} else if trimmed := strings.TrimSpace(a.Harness); trimmed != "" {
			agentLabel = trimmed
		} else {
			agentLabel = DefaultHarness.DisplayName()
		}
	}
	row("Agent", agentLabel+", modèle "+model)
	if localSummary := formatLocalServerSummary(a.Providers); localSummary != "" {
		row("Serveur local", localSummary)
	}
	credential := "clé API compatible OpenAI globale (jamais sa valeur)"
	if plan.Expert && a.CredentialRef != "" {
		credential = fmt.Sprintf("référence %q (jamais sa valeur)", a.CredentialRef)
	} else if plan.Expert {
		credential = "clé API compatible OpenAI globale (référence, jamais sa valeur)"
	}
	row("Identifiant", credential)
	for _, warning := range plan.Warnings {
		fmt.Fprintf(&b, "Attention : %s\n", warning)
	}
	if plan.ExistingManifest != nil {
		b.WriteString("Attention : la configuration existante sera remplacée :\n")
		b.WriteString(formatManifestSummary(*plan.ExistingManifest))
	}

	b.WriteString("\nFichiers modifiés dans votre projet :\n")
	localChanges := make([]InitFileChange, 0, 1)
	for _, change := range plan.FileChanges {
		if change.Local {
			localChanges = append(localChanges, change)
			continue
		}
		writeInitFileChange(&b, a.Root, change)
	}
	if len(localChanges) > 0 {
		b.WriteString("Fichiers modifiés sur ce poste, hors du projet :\n")
		for _, change := range localChanges {
			writeInitFileChange(&b, a.Root, change)
		}
	}

	b.WriteString("\nL'initialisation ne démarre ni ne redémarre de sandbox.\n")
	b.WriteString("Au premier lancement : téléchargement de la sandbox, puis installation et démarrage. La durée dépend de votre connexion.\n")
	if len(a.Skills) > 0 {
		b.WriteString("Les skills sont installés dans la sandbox au premier lancement.\n")
	}
	if HasBrowserMCPSelection(a.MCPConnectors) {
		b.WriteString(BrowserDownloadNote + "\n")
	}
	if initPlanMayRequireRecreate(plan) {
		b.WriteString("Certains réglages (navigateur, serveur de modèles local, agent, isolation ou ressources) sont fixés à la création : sur une sandbox existante, le prochain lancement proposera de sauvegarder le travail puis de la recréer.\n")
	} else if len(a.MCPConnectors) > 0 {
		b.WriteString("Les changements de MCP prennent effet au prochain lancement ; cela peut redémarrer la sandbox sans effacer son contenu.\n")
	}
	return b.String()
}

// InitPlanReplacesCreationFixed reports whether replacing an existing project
// manifest changes a creation-fixed sandbox attribute (runtime, isolation,
// harness, browser MCP, local model server, or guest sizing) that requires
// recreating an existing sandbox at next launch (#563).
func InitPlanReplacesCreationFixed(plan InitPlan) bool {
	if plan.ExistingManifest == nil {
		return false
	}
	prev := *plan.ExistingManifest
	a := plan.Answers
	if HasBrowserMCPSelection(prev.MCPConnectors) != HasBrowserMCPSelection(a.MCPConnectors) {
		return true
	}
	prevRuntime := prev.Runtime
	if prevRuntime == "" {
		prevRuntime = string(RuntimeMicrosandbox)
	}
	curRuntime := string(a.Runtime)
	if curRuntime == "" {
		curRuntime = string(RuntimeMicrosandbox)
	}
	if prevRuntime != curRuntime {
		return true
	}
	prevIsolation := prev.Isolation
	if prevIsolation == "" {
		prevIsolation = string(IsolationFull)
	}
	curIsolation := string(a.Isolation)
	if curIsolation == "" {
		curIsolation = string(IsolationFull)
	}
	if prevIsolation != curIsolation {
		return true
	}
	prevHarness := prev.Harness
	if prevHarness == "" {
		prevHarness = string(HarnessOpenCode)
	}
	curHarness := a.Harness
	if curHarness == "" {
		curHarness = string(HarnessOpenCode)
	}
	if prevHarness != curHarness {
		return true
	}
	if prev.CPUs != a.CPUs {
		return true
	}
	if prev.MemoryMB != a.MemoryMB {
		return true
	}
	if localProviderBaseURL(prev.Providers) != localProviderBaseURL(a.Providers) {
		return true
	}
	return false
}

// initPlanMayRequireRecreate reports whether applying plan can require
// recreating an existing Microsandbox instance at next launch (#507).
func initPlanMayRequireRecreate(plan InitPlan) bool {
	a := plan.Answers
	return InitPlanReplacesCreationFixed(plan) || HasBrowserMCPSelection(a.MCPConnectors) || localProviderBaseURL(a.Providers) != ""
}

func localProviderBaseURL(providers []ProviderSettings) string {
	for _, p := range providers {
		if p.Kind == ProviderLocal {
			return strings.TrimSpace(p.BaseURL)
		}
	}
	return ""
}

func formatLocalServerSummary(providers []ProviderSettings) string {
	for _, p := range providers {
		if p.Kind != ProviderLocal {
			continue
		}
		resolved, err := ResolveProvider(p)
		if err != nil {
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = "Serveur local"
			}
			if strings.TrimSpace(p.BaseURL) != "" {
				return fmt.Sprintf("%s (%s)", name, strings.TrimSpace(p.BaseURL))
			}
			return name
		}
		if resolved.LocalPort > 0 {
			return fmt.Sprintf("%s (%s ; port du poste %d ouvert vers la sandbox)", resolved.Name, resolved.BaseURL, resolved.LocalPort)
		}
		return fmt.Sprintf("%s (%s)", resolved.Name, resolved.BaseURL)
	}
	return ""
}

func initReviewModelName(model string) string {
	if model == "" {
		return "par défaut de setup"
	}
	name := strings.TrimPrefix(model, string(ProviderOpenAICompatible)+"/")
	for _, choice := range DefaultOpenAICompatibleModels() {
		if model == choice.Ref() || model == choice.ID {
			return choice.Name
		}
	}
	return name
}

func formatInitReviewMemory(memoryMB int) string {
	if memoryMB > 0 && memoryMB%1024 == 0 {
		return strconv.Itoa(memoryMB/1024) + " Go"
	}
	return FormatMemorySize(memoryMB)
}

func writeInitFileChange(b *strings.Builder, root string, change InitFileChange) {
	marker := "+"
	if change.Existed {
		marker = "~"
	}
	fmt.Fprintf(b, "  %s %-32s %s\n", marker, initReviewPath(root, change.Path), change.Description)
}

// initReviewPath displays the user's home as ~ and project files relative to
// the worktree, avoiding machine-specific paths in the confirmation screen.
func initReviewPath(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(filepath.Join("~", rel))
		}
	}
	return path
}

// FormatInitInstructionsDiff returns only the managed AGENTS.md section.
// Everything outside that section is preserved and never copied into the diff.
func FormatInitInstructionsDiff(plan InitPlan) string {
	if !plan.InstructionsChanged {
		return ""
	}
	var b strings.Builder
	before, _ := managedSkillZone(plan.InstructionsBefore)
	after, _ := managedSkillZone(plan.InstructionsAfter)
	b.WriteString("Diff de la section codebox dans AGENTS.md (tout le texte hors de cette section est conservé à l'identique) :\n")
	b.WriteString("Si le filtre de copie exclut AGENTS.md, une autorisation fichier par fichier sera nécessaire pour le transmettre à la sandbox.\n")
	if before == "" {
		b.WriteString("  actuel : aucune section de skills gérée par codebox\n")
	} else {
		fmt.Fprintf(&b, "--- actuel ---\n%s", ensureReviewNewline(before))
	}
	if after == "" {
		b.WriteString("+++ proposé : suppression de la section gérée\n")
	} else {
		fmt.Fprintf(&b, "+++ proposé +++\n%s", ensureReviewNewline(after))
	}
	return b.String()
}

// FormatInitReview renders the confirmation screen: every decision the user
// is about to commit, plus what the guest will actually receive.
func FormatInitReview(plan InitPlan) string {
	var b strings.Builder
	a := plan.Answers
	b.WriteString("Récapitulatif de la configuration du projet :\n")
	fmt.Fprintf(&b, "  projet       %s\n", a.Root)
	fmt.Fprintf(&b, "  partage      %s runtime, isolation %s\n", a.Runtime, a.Isolation)
	if a.Isolation == IsolationFull {
		b.WriteString("               l'agent, son TUI et ses identifiants s'exécutent dans la sandbox\n")
	} else {
		b.WriteString("               l'agent s'exécute dans la sandbox et le TUI s'y attache depuis ce poste\n")
	}
	if a.Model != "" {
		fmt.Fprintf(&b, "  modèle       %s\n", a.Model)
	} else {
		b.WriteString("  modèle       celui par défaut\n")
	}
	if localSummary := formatLocalServerSummary(a.Providers); localSummary != "" {
		fmt.Fprintf(&b, "  serveur local %s\n", localSummary)
	}
	fmt.Fprintf(&b, "  ressources   %d processeurs, %s (fixés à la création de la sandbox)\n", plan.GuestCPUs, FormatMemorySize(plan.GuestMemoryMB))
	if a.CredentialRef != "" {
		fmt.Fprintf(&b, "  identifiant  référence %q\n", a.CredentialRef)
	} else {
		b.WriteString("  identifiant  clé API compatible OpenAI globale\n")
	}
	// No claim is made here about where the credential VALUE lives: the
	// manifest records a reference, and what each runtime then does with the
	// secret differs (Microsandbox proxies it, agent-vm hands it to the
	// guest). Promising "it stays on the host" would be false for agent-vm.
	b.WriteString("               (le manifeste enregistre la référence, jamais la valeur)\n")
	if a.GitHubWorkflow {
		fmt.Fprintf(&b, "  GitHub       l'agent peut push ses modifications sur une branche de %s et ouvrir une pull request en draft\n", a.GitHubRemote.Repo)
		b.WriteString("               l'autorisation est locale à ce poste et n'est pas écrite dans le projet\n")
	} else {
		b.WriteString("  GitHub       aucune autorisation pour ce projet ; une autorisation déjà enregistrée sur ce poste reste inchangée\n")
	}
	if len(a.MCPConnectors) == 0 {
		b.WriteString("  MCP          aucun sélectionné\n")
	} else {
		fmt.Fprintf(&b, "  MCP          %s\n", strings.Join(a.MCPConnectors, ", "))
		for _, id := range a.MCPConnectors {
			reason, removed := RemovedMCPIDs[id]
			if !removed {
				continue
			}
			fmt.Fprintf(&b, "               %s : %s\n", id, reason)
		}
		for _, choice := range MCPSelections() {
			if !containsMCPConnector(a.MCPConnectors, choice.ID) {
				continue
			}
			if choice.Local {
				fmt.Fprintf(&b, "               %s -> %s\n", choice.ID, choice.Description)
				continue
			}
			for _, connector := range MCPConnectors() {
				if connector.ID == choice.ID {
					fmt.Fprintf(&b, "               %s -> %s (%s; auth: %s)\n", connector.Name, connector.Endpoint, connector.Transport, connector.Credential)
					break
				}
			}
		}
	}
	if len(a.Skills) == 0 {
		b.WriteString("  skills       aucun skill de projet sélectionné\n")
	} else {
		storage := "versionnés dans .codebox/lock.json"
		if a.SkillsLocalOnly {
			storage = "propres à ce poste ; non partagés avec les clones du repo"
		}
		fmt.Fprintf(&b, "  skills       %s\n", storage)
		for _, id := range a.Skills {
			lock := plan.SkillLocks[id]
			fmt.Fprintf(&b, "               %s à %s (sha256:%s)\n", id, lock.Revision, lock.SHA256[:12])
		}
		b.WriteString("               les skills sélectionnés sont des artefacts d'instructions, pas une frontière de sécurité\n")
		if a.SkillsLocalOnly {
			b.WriteString("               une sélection locale n'ajoute aucune règle gérée à AGENTS.md\n")
		}
	}
	b.WriteString("  état         versionné dans .codebox/ (partagé avec les clones du repo)\n")
	fmt.Fprintf(&b, "  manifeste    %s\n", plan.ManifestPath)
	fmt.Fprintf(&b, "  lockfile     %s\n", plan.LockPath)
	if plan.LocalSkillsPath != "" {
		action := "l'ancienne sélection propre à ce poste sera supprimée après migration vers le stockage versionné"
		if a.SkillsLocalOnly {
			action = "identifiants et révisions sélectionnés stockés ici (mode 0600 ; non commités)"
			if len(a.Skills) == 0 {
				action = "sélection vide ; les révisions locales existantes seront effacées (mode 0600 ; non commitées)"
			}
		}
		fmt.Fprintf(&b, "  skills locaux %s (%s)\n", plan.LocalSkillsPath, action)
	}
	b.WriteString("\nTéléchargements et activation :\n")
	if len(plan.SkillEntries) > 0 {
		b.WriteString("  Les archives des skills sélectionnés sont résolues et vérifiées dans le cache du poste pour ces révisions ; la sandbox les installe à son prochain lancement.\n")
	} else if len(a.Skills) > 0 {
		b.WriteString("  Les révisions de skills existantes sont conservées ; la sandbox les synchronise à son prochain lancement.\n")
	} else {
		b.WriteString("  Aucune archive de skill de projet n'est sélectionnée.\n")
	}
	if HasBrowserMCPSelection(a.MCPConnectors) {
		b.WriteString("  Le profil de navigateur Debian pinné par hash et les paquets MCP sélectionnés se téléchargent dans la sandbox au premier lancement ; aucun navigateur du poste n'est utilisé.\n")
		b.WriteString("  DevTools n'écoute que sur la boucle locale de la sandbox. Passer à cette image, ou la quitter, sur une sandbox existante exige une recréation explicite ; init ne recrée jamais de sandbox.\n")
	}
	b.WriteString("  L'initialisation ne démarre ni ne redémarre de sandbox.\n")
	if initPlanMayRequireRecreate(plan) {
		b.WriteString("  Certains réglages (navigateur, serveur de modèles local, agent, isolation ou ressources) sont fixés à la création : sur une sandbox existante, le prochain lancement proposera de sauvegarder le travail puis de la recréer.\n")
	} else {
		b.WriteString("  Les changements de MCP gérés prennent effet au prochain lancement, ce qui peut redémarrer la sandbox sans effacer son contenu.\n")
	}
	if plan.RuntimeWorkspaceSealed || (plan.RuntimeDisplayName == "" && a.Runtime == RuntimeMicrosandbox) {
		b.WriteString("\nLa sandbox reçoit une copie filtrée du projet : fichiers .env, fichiers ignorés,\n" +
			"liens symboliques et fichiers signalés par la détection de secrets sont exclus par défaut ('codebox workspace status').\n")
	} else {
		b.WriteString("\nCe runtime MONTE le projet dans la sandbox : tout son contenu y est lisible,\n" +
			"y compris les secrets qu'il contient (un fichier .env bloque le démarrage).\n")
	}
	for _, warning := range plan.Warnings {
		fmt.Fprintf(&b, "\nAttention : %s\n", warning)
	}
	if plan.ExistingManifest != nil {
		b.WriteString("\nUn manifeste de projet existe déjà et sera REMPLACÉ :\n")
		b.WriteString(formatManifestSummary(*plan.ExistingManifest))
	} else if plan.ReplacingLegacyManifest {
		b.WriteString("\nUn manifeste de projet obsolète (schéma antérieur à v9) existe déjà et sera REMPLACÉ par un nouveau manifeste v9.\n")
	}
	if plan.InstructionsChanged {
		before, _ := managedSkillZone(plan.InstructionsBefore)
		after, _ := managedSkillZone(plan.InstructionsAfter)
		b.WriteString("\nDiff de la section gérée d'AGENTS.md (tout le texte hors de ce bloc est conservé octet pour octet) :\n")
		b.WriteString("Si le filtre de copie marque AGENTS.md comme ignoré ou de type secret, il n'atteindra la sandbox qu'après une autorisation fichier par fichier.\n")
		if before == "" {
			b.WriteString("  actuel : aucune section de skills gérée\n")
		} else {
			fmt.Fprintf(&b, "--- actuel ---\n%s", ensureReviewNewline(before))
		}
		if after == "" {
			b.WriteString("+++ proposé : suppression de la section gérée\n")
		} else {
			fmt.Fprintf(&b, "+++ proposé +++\n%s", ensureReviewNewline(after))
		}
	}
	return b.String()
}

func ensureReviewNewline(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		return s + "\n"
	}
	return s
}

func resolvedCPUs(cpus int) int {
	if cpus == 0 {
		return DefaultSandboxCPUs
	}
	return cpus
}

func resolvedMemoryMB(memory int) int {
	if memory == 0 {
		return DefaultSandboxMemoryMB
	}
	return memory
}

// formatManifestSummary lists the settings an existing manifest records, so
// the review shows what would be lost rather than only that something exists.
func formatManifestSummary(pm ProjectManifest) string {
	var lines []string
	add := func(label, value string) {
		if value != "" {
			lines = append(lines, fmt.Sprintf("    %-12s %s", label, value))
		}
	}
	add("projet", pm.Project)
	add("runtime", pm.Runtime)
	add("isolation", pm.Isolation)
	add("modèle", pm.Model)
	add("serveur local", formatLocalServerSummary(pm.Providers))
	if pm.CPUs > 0 {
		add("processeurs", fmt.Sprintf("%d", pm.CPUs))
	}
	if pm.MemoryMB > 0 {
		add("mémoire", fmt.Sprintf("%d MiB", pm.MemoryMB))
	}
	add("identifiant", pm.CredentialRef)
	add("stockage", pm.Storage)
	if len(pm.Skills) > 0 {
		add("skills", strings.Join(pm.Skills, ", "))
	}
	if pm.SkillsLocalOnly {
		add("stockage skills", "local-only")
	}
	if len(lines) == 0 {
		return "    (le manifeste existant ne définit rien)\n"
	}
	return strings.Join(lines, "\n") + "\n"
}

// Apply writes the reviewed plan. It refuses to replace an existing manifest
// unless replace is set: overwriting decisions that were committed on purpose
// is not something a re-run should do quietly.
func (w InitWizard) Apply(plan InitPlan, replace bool) error {
	fs := w.fs()
	return withProjectUpdateLock(fs, plan.Answers.Root, func() error {
		if err := ensureProjectStateDirectory(plan.Answers.Root); err != nil {
			return err
		}
		if err := recoverProjectUpdateLocked(fs, plan.Answers.Root); err != nil {
			return fmt.Errorf("récupération de la mise à jour de projet précédente : %w", err)
		}
		return w.applyLocked(plan, replace)
	})
}

func (w InitWizard) applyLocked(plan InitPlan, replace bool) error {
	fs := w.fs()
	if err := ensureProjectStateDirectory(plan.Answers.Root); err != nil {
		return err
	}
	// Re-read rather than trusting the plan's snapshot: a manifest created
	// between Plan and Apply must not be overwritten without consent, and the
	// guarantee would be only as strong as the snapshot.
	existingManifest, readErr := ReadProjectManifest(fs, plan.ManifestPath)
	if readErr == nil && !replace {
		return fmt.Errorf("%s existe déjà ; relancez avec l'option de remplacement, ou modifiez-le directement", plan.ManifestPath)
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		if !(errors.Is(readErr, ErrLegacySchema) && replace) {
			// An unreadable manifest must not be silently replaced either.
			return readErr
		}
	}
	// A lock or local selection created or edited after the review is not
	// covered by its file-change summary. Refuse it before any write, including
	// when --replace was supplied; replacement must not hide concurrent work.
	if err := plan.lockfileSnapshot.validateCurrent(fs, plan.LockPath); err != nil {
		return err
	}
	if plan.Answers.SkillsLocalOnly {
		if err := plan.localSkillSnapshot.validateCurrent(fs, plan.LocalSkillsPath); err != nil {
			return err
		}
	}
	// Validate the lock before writing any project file: a malformed or
	// unreadable lock must not leave a new manifest beside discarded pins.
	kept, err := ReadLockfile(fs, plan.LockPath)
	if err != nil {
		return err
	}
	if readErr == nil {
		if err := ValidateDependencySet(existingManifest, kept); err != nil {
			return fmt.Errorf("récupérez ou réparez le projet avant de réinitialiser : %w", err)
		}
	}
	dependencySetID := ""
	if readErr == nil {
		dependencySetID = existingManifest.DependencySetID
	} else if isUpdateID(kept.DependencySetID) {
		dependencySetID = kept.DependencySetID
	}
	if dependencySetID == "" {
		dependencySetID, err = newDependencySetID()
		if err != nil {
			return fmt.Errorf("création de l'identité de l'ensemble de dépendances : %w", err)
		}
	}
	instructionsChanged := false
	instructionsAfter := plan.InstructionsAfter
	instructionsPath := plan.InstructionsPath
	if instructionsPath == "" {
		// A managed zone can appear between Plan and Apply — the plan
		// left the path unclaimed because none existed. Re-check at apply
		// time so the committed manifest never contradicts the
		// instructions on disk: a zone that appeared is stripped or
		// refreshed on current content, and a non-regular AGENTS.md
		// holding one is refused.
		candidate := filepath.Join(plan.Answers.Root, "AGENTS.md")
		if managedZoneAt(candidate) {
			instructionsPath = candidate
		}
	}
	if instructionsPath != "" {
		if info, err := os.Lstat(instructionsPath); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("%s n'est pas un fichier régulier ; refus de modifier les instructions gérées", instructionsPath)
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
		current, err := fs.ReadFile(instructionsPath)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if plan.Answers.SkillsLocalOnly {
			instructionsAfter, err = RemoveManagedInstructions(string(current))
		} else {
			instructionsAfter, err = MergeManagedInstructions(string(current), plan.Answers.Skills, plan.SkillLocks, plan.Answers.Runtime)
		}
		if err != nil {
			return err
		}
		instructionsChanged = string(current) != instructionsAfter
	}
	var localSelection LocalSkillSelections
	if plan.Answers.SkillsLocalOnly {
		if plan.LocalSkillsPath == "" {
			return fmt.Errorf("le chemin de l'état local des skills n'a pas été résolu")
		}
		localSelection = LocalSkillSelections{Skills: append([]string(nil), plan.Answers.Skills...), Pins: cloneSkillLocks(plan.SkillLocks)}
	}
	// The manifest is secret-free by construction: a credential is referenced
	// by name, never written here. It also carries no host-absolute path, so a
	// teammate who clones the repository gets the same project identity.
	pm := ProjectManifest{
		Runtime:         string(plan.Answers.Runtime),
		Isolation:       string(plan.Answers.Isolation),
		Model:           plan.Answers.Model,
		Models:          append([]string(nil), plan.Answers.Models...),
		Harness:         string(plan.Answers.Harness),
		CPUs:            plan.Answers.CPUs,
		MemoryMB:        plan.Answers.MemoryMB,
		CredentialRef:   plan.Answers.CredentialRef,
		Providers:       append([]ProviderSettings(nil), plan.Answers.Providers...),
		SkillsLocalOnly: plan.Answers.SkillsLocalOnly,
		MCPConnectors:   append([]string(nil), plan.Answers.MCPConnectors...),
		DependencySetID: dependencySetID,
	}
	if len(plan.Answers.RuntimeConfig) > 0 {
		pm.RuntimeConfig = cloneRawJSON(plan.Answers.RuntimeConfig)
	}
	if len(plan.Answers.AgentConfig) > 0 {
		pm.AgentConfig = cloneRawJSON(plan.Answers.AgentConfig)
	}
	if readErr == nil {
		existingRT := strings.TrimSpace(existingManifest.Runtime)
		if existingRT == "" {
			existingRT = string(RuntimeMicrosandbox)
		}
		targetRT := strings.TrimSpace(pm.Runtime)
		if targetRT == "" {
			targetRT = string(RuntimeMicrosandbox)
		}
		if len(pm.RuntimeConfig) == 0 && existingRT == targetRT && len(existingManifest.RuntimeConfig) > 0 {
			if targetRT == string(RuntimeMicrosandbox) {
				pm.RuntimeConfig = stripRuntimeConfigKeys(existingManifest.RuntimeConfig, "cpus", "memoryMB", "ports")
			} else {
				pm.RuntimeConfig = cloneRawJSON(existingManifest.RuntimeConfig)
			}
		}
		existingAgent := strings.TrimSpace(existingManifest.Harness)
		if existingAgent == "" {
			existingAgent = string(HarnessOpenCode)
		}
		targetAgent := strings.TrimSpace(pm.Harness)
		if targetAgent == "" {
			targetAgent = string(HarnessOpenCode)
		}
		if len(pm.AgentConfig) == 0 && existingAgent == targetAgent && len(existingManifest.AgentConfig) > 0 {
			pm.AgentConfig = cloneRawJSON(existingManifest.AgentConfig)
		}
		if targetRT == string(RuntimeMicrosandbox) && (existingManifest.PortsConfigured || existingManifest.Ports != nil) {
			if len(existingManifest.Ports) == 0 {
				pm.Ports = []PortMapping{}
			} else {
				pm.Ports = append([]PortMapping(nil), existingManifest.Ports...)
			}
			pm.PortsConfigured = true
		}
		if existingManifest.Secrets != nil {
			sec := *existingManifest.Secrets
			sec.Config = cloneRawJSON(sec.Config)
			if len(sec.Bindings) > 0 {
				sec.Bindings = append([]ProjectSecretBindingHint(nil), sec.Bindings...)
			}
			pm.Secrets = &sec
		}
	}
	if !plan.Answers.SkillsLocalOnly {
		pm.Skills = append([]string(nil), plan.Answers.Skills...)
	}
	// The lockfile is written even though nothing is pinned yet: it is where
	// the skills and images of later chantiers record their resolved
	// revisions, and an empty lock is the honest "nothing pinned" state. An
	// existing lock is preserved: replacing the manifest is not a reason to
	// discard pins someone else committed.
	// A lock that cannot be read is NOT replaced with an empty one: that would
	// discard whatever pins it held, silently, which is the same refusal the
	// manifest gets above. A missing lock reads as the zero lock, no error.
	lock := Lockfile{Entries: map[string]string{}, DependencySetID: dependencySetID}
	if len(kept.Entries) > 0 {
		lock.Entries = kept.Entries
	}
	if !plan.Answers.SkillsLocalOnly && len(plan.Answers.Skills) > 0 {
		lock.Skills = cloneSkillLocks(plan.SkillLocks)
	}
	mutations := make([]managedFileMutation, 0, 4)
	if plan.Answers.SkillsLocalOnly {
		mutations = append(mutations, managedFileMutation{
			path: plan.LocalSkillsPath, mode: 0o600,
			write: func() error { return WriteLocalSkillSelections(fs, plan.LocalSkillsPath, localSelection) },
		})
	}
	mutations = append(mutations,
		managedFileMutation{path: plan.ManifestPath, mode: 0o644, write: func() error { return WriteProjectManifest(fs, plan.ManifestPath, pm) }},
		managedFileMutation{path: plan.LockPath, mode: 0o644, write: func() error { return WriteLockfile(fs, plan.LockPath, lock) }},
	)
	if instructionsChanged {
		mutations = append(mutations, managedFileMutation{
			path: instructionsPath, mode: 0o644,
			write: func() error { return atomicWrite(fs, instructionsPath, []byte(instructionsAfter), 0o644) },
		})
	}
	if err := applyManagedFileMutations(fs, mutations); err != nil {
		return err
	}
	w.print(fmt.Sprintf("Écrit %s\nÉcrit %s\n", plan.ManifestPath, plan.LockPath))
	if instructionsChanged {
		w.print(fmt.Sprintf("Mis à jour %s\n", instructionsPath))
	}
	if plan.Answers.SkillsLocalOnly && len(plan.Answers.Skills) > 0 {
		w.print("Skills conservés sur ce poste, hors du projet.\n")
	}
	return nil
}

func stripRuntimeConfigKeys(raw json.RawMessage, keys ...string) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return cloneRawJSON(raw)
	}
	for _, k := range keys {
		delete(m, k)
	}
	if len(m) == 0 {
		return nil
	}
	out, err := json.Marshal(m)
	if err != nil {
		return cloneRawJSON(raw)
	}
	return out
}
