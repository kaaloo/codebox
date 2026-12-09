package codebox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sealed-workspace provisioning, refresh, and change delivery (P22).
//
// The guest owns its working tree. Content crosses host->guest only through
// ResolveTransferSet + BuildTransferArchive (transfer.go), written with the
// sandbox filesystem API; changes come back only as a reviewed diff. Nothing
// here mounts the host checkout, and nothing copies a host directory
// wholesale.

// msbTransferArchivePath is where the transfer payload is staged inside the
// guest before extraction. It is removed after a successful extraction.
const msbTransferArchivePath = "/tmp/codebox-workspace-transfer.tar.gz"

// TransferOptInPath is the host-side record of per-file re-inclusions for an
// instance. It lives in host state, never in the project.
func TransferOptInPath(stateDir, instance string) string {
	return filepath.Join(InstanceStateDir(stateDir, instance), "transfer-optin.json")
}

// SyncOptions tunes a workspace provisioning or refresh.
type SyncOptions struct {
	// Force allows a refresh over guest-local uncommitted work, which is
	// otherwise refused so nothing is overwritten silently. A refreshed
	// comparison base keeps outstanding guest work recoverable.
	Force bool
	// preserveRecoveryBase is set when a forced refresh must keep outstanding
	// guest work distinguishable from the incoming host snapshot.
	preserveRecoveryBase bool
	// OptIn carries the recorded per-file re-inclusions (see
	// TransferOptInStore).
	OptIn map[string]bool
	// Print receives the review screen. Nil means stdout.
	Print func(string)
}

func (o SyncOptions) print(msg string) {
	if o.Print != nil {
		o.Print(msg)
		return
	}
	fmt.Print(msg)
}

// WorkspaceManifest resolves the transfer set for this project without
// sending anything, so a caller can show the user what would cross.
func (m *SealedGuestHost) WorkspaceManifest(ctx context.Context, opts SyncOptions) (TransferManifest, error) {
	return ResolveTransferSet(ctx, m.cfg.WorkspaceDir, TransferOptions{OptIn: opts.OptIn})
}

// ProvisionGuestWorkspace performs the initial filtered transfer into a
// freshly created sandbox and creates the guest repository. It is idempotent:
// a guest that already carries a repository is left alone (use
// SyncGuestWorkspace to refresh).
func (m *SealedGuestHost) ProvisionGuestWorkspace(ctx context.Context, opts SyncOptions) error {
	// Never transfer into a workspace whose isolation is unproven: with a
	// pre-P22 bind mount, /workspace is the host checkout and this call would
	// extract over the user's files and commit them.
	if err := m.requireSealedWorkspace(ctx); err != nil {
		return err
	}
	// The initial transfer honours the same recorded per-file decisions as a
	// refresh: a user who ran 'workspace allow' before the first start must
	// not have to run a second command to see it applied.
	opts.OptIn = m.mergeRecordedOptIn(opts.OptIn)
	provisioned, err := m.guestWorkspaceProvisioned(ctx)
	if err != nil {
		return err
	}
	if provisioned {
		return nil
	}
	return m.transferIntoGuest(ctx, opts, "Copie du projet vers la sandbox")
}

// SyncGuestWorkspace refreshes the guest working tree from the host checkout.
//
// Guest-local uncommitted work is not overwritten silently: the refresh
// refuses unless opts.Force is set, and reports what it found. (Extraction is
// additive by nature — it does not delete files the guest added — but a file
// the guest edited and the host also changed would be clobbered, which is the
// case worth stopping for.)
func (m *SealedGuestHost) SyncGuestWorkspace(ctx context.Context, opts SyncOptions) error {
	if err := m.requireSealedWorkspace(ctx); err != nil {
		return err
	}
	opts.OptIn = m.mergeRecordedOptIn(opts.OptIn)
	provisioned, err := m.guestWorkspaceProvisioned(ctx)
	if err != nil {
		return err
	}
	if !provisioned {
		// Nothing to refresh: a guest without a usable repository has no work
		// to preserve, so the first transfer is what it needs. (A guest with
		// a repository probes as provisioned, which is where the dirty check
		// below applies.)
		return m.transferIntoGuest(ctx, opts, "Copie du projet vers la sandbox")
	}
	base := m.guestDiffBase()
	if base == "HEAD" {
		return fmt.Errorf("le workspace de la sandbox est antérieur au suivi de la base de récupération : une actualisation pourrait masquer du travail commité ; pushez ou récupérez ce travail, puis recréez la sandbox avant d'actualiser")
	}
	preserveBase := false
	dirty, err := m.guestWorkingTreeDirty(ctx)
	if err != nil {
		return err
	}
	if dirty != "" {
		if !opts.Force {
			return fmt.Errorf("le workspace de la sandbox contient des modifications non commitées qu'une actualisation pourrait écraser ; "+
				"exportez-les d'abord ('codebox workspace export') ou passez --force pour actualiser quand même :\n%s", dirty)
		}
		preserveBase = true
	}
	changed, err := m.guestChangesSinceBase(ctx, base)
	if err != nil {
		return err
	}
	if changed {
		if !opts.Force {
			return fmt.Errorf("le workspace de la sandbox contient des modifications commitées depuis le dernier transfert depuis le poste ; " +
				"exportez-les ou récupérez-les d'abord ('codebox workspace export' ou 'codebox workspace apply'), pushez-les, ou passez --force pour actualiser quand même")
		}
		preserveBase = true
	}
	opts.preserveRecoveryBase = preserveBase
	return m.transferIntoGuest(ctx, opts, "Actualisation du projet dans la sandbox")
}

// mergeRecordedOptIn folds the persisted per-file re-inclusions into the
// caller's set. The store lives in host state, keyed by instance, so it
// follows the project rather than the invocation.
func (m *SealedGuestHost) mergeRecordedOptIn(given map[string]bool) map[string]bool {
	out := map[string]bool{}
	for rel, allowed := range given {
		out[rel] = allowed
	}
	store := TransferOptInStore{Path: TransferOptInPath(m.stateDirOrDefault(), m.InstanceName()), FS: DefaultFS}
	records, err := store.Load()
	if err != nil {
		// An unreadable store must not silently drop the rules it may hold:
		// fail closed by refusing to transfer at all is wrong here (the rules
		// only ever ADD files), so the caller is told and the default-deny
		// policy still applies to everything else.
		fmt.Fprintf(os.Stderr, "Avertissement : impossible de lire les réintégrations de transfert enregistrées pour %s (%v) ; seul le filtre par défaut s'applique\n", m.InstanceName(), err)
		return out
	}
	for rel := range records {
		out[rel] = true
	}
	return out
}

// transferIntoGuest resolves, filters, archives, and writes the transfer set.
func (m *SealedGuestHost) transferIntoGuest(ctx context.Context, opts SyncOptions, headline string) error {
	manifest, err := m.WorkspaceManifest(ctx, opts)
	if err != nil {
		return err
	}
	// During a first launch (issue #172) the detailed review block is replaced
	// by the French checklist, which reports this manifest's counts instead;
	// printing both would say the same thing twice. The review stays available
	// through 'codebox workspace status'.
	terminalLaunch := m.Launch != nil && m.Launch.Terminal
	if terminalLaunch {
		m.Launch.RecordTransfer(manifest)
	} else {
		opts.print(manifest.Summary())
	}
	// Fail closed on an unattributable finding: a flagged file that cannot be
	// named cannot be excluded, and proceeding would mean guessing that it is
	// harmless.
	if len(manifest.UnmappedFindings) > 0 {
		return fmt.Errorf("le détecteur de secrets a signalé %s dont le chemin n'a pas pu être associé à un fichier dans %s : le filtre ne peut pas déterminer quel candidat exclure : "+
			"inspectez 'codebox workspace status' et résolvez les résultats non associés avant de réessayer",
			pluralFrench(len(manifest.UnmappedFindings), "résultat", "résultats"), manifest.Root)
	}
	included := manifest.Included()
	if len(included) == 0 {
		if manifest.CandidateCount() == 0 {
			// Nothing to send: the source directory holds no files at all.
			// That is an empty project, not a filter decision, so the guest
			// still gets a repository it can work in.
			if !terminalLaunch {
				opts.print(fmt.Sprintf("La source de transfert %s ne contient aucun fichier ; le workspace de la sandbox sera un repo vide.\n", manifest.Root))
			}
		} else {
			candLabel := fmt.Sprintf("les %d fichiers candidats", manifest.CandidateCount())
			if manifest.CandidateCount() == 1 {
				candLabel = "le seul fichier candidat"
			}
			return fmt.Errorf("le filtre de transfert a exclu %s de %s : la sandbox démarrerait avec un workspace vide ; "+
				"réintégrez ce dont le projet a besoin avec 'codebox workspace allow <path>' (voir 'codebox workspace status' pour les raisons)",
				candLabel, manifest.Root)
		}
	}
	payload, err := BuildTransferArchive(manifest)
	if err != nil {
		return err
	}
	if !terminalLaunch {
		opts.print(fmt.Sprintf("%s depuis %s : écriture de %s dans la sandbox...\n", headline, manifest.Root, FormatByteSize(int64(len(payload)))))
	}
	if err := m.guestWriteFile(ctx, msbTransferArchivePath, payload); err != nil {
		return fmt.Errorf("l'écriture de la charge de transfert dans la sandbox a échoué : %w", err)
	}
	// Extraction is the only thing that creates content in /workspace, and it
	// consumes the payload built from the filtered set above. A base-preserving
	// refresh first backs up the guest's work and then either restores it over
	// the new snapshot or proves the snapshot already contains it.
	if opts.preserveRecoveryBase {
		base := m.guestDiffBase()
		if !isCommitSHA(base) {
			return fmt.Errorf("la base de récupération de la sandbox a changé avant l'actualisation ; pushez ou récupérez le travail de la sandbox et recréez-la avant d'actualiser")
		}
		stdout, stderr, code, err := m.guestExecCapture(ctx, guestRecoveryRefreshScript(
			msbGuestWorkspace, msbTransferArchivePath, base, m.gitIdentityName(), m.gitIdentityEmail()))
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("l'actualisation du workspace de la sandbox en préservant ses modifications a échoué : %s", strings.TrimSpace(stderr))
		}
		refreshedBase := ""
		for _, line := range strings.Split(stdout, "\n") {
			if strings.HasPrefix(line, guestRecoveryBasePrefix) {
				refreshedBase = strings.TrimSpace(strings.TrimPrefix(line, guestRecoveryBasePrefix))
			}
		}
		if !isCommitSHA(refreshedBase) {
			return fmt.Errorf("l'actualisation de la sandbox n'a pas renvoyé de base de comparaison de récupération valide")
		}
		// Store the comparison snapshot before repository initialization: even
		// when the GitHub publication guard refuses a snapshot commit, the host
		// transfer has happened and later guest edits need this updated base.
		if err := m.storeRecoveryBase(refreshedBase); err != nil {
			return err
		}
	} else {
		script := fmt.Sprintf("mkdir -p %s && tar -xzf %s -C %s && rm -f %s",
			shellQuote(msbGuestWorkspace), shellQuote(msbTransferArchivePath), shellQuote(msbGuestWorkspace), shellQuote(msbTransferArchivePath))
		if err := m.guestShell(ctx, script); err != nil {
			return fmt.Errorf("l'extraction de la charge de transfert dans la sandbox a échoué : %w", err)
		}
	}
	if err := m.ensureGuestRepository(ctx); err != nil {
		if marker, markerErr := m.guestOutput(ctx, "git config --local --get codebox.github-workflow-origin"); markerErr == nil && strings.TrimSpace(marker) != "" {
			return fmt.Errorf("GitHub : la copie du poste a été transférée dans la sandbox mais pas commitée sur la branche publiable. Relisez et récupérez ces changements avec 'codebox workspace apply' : %w", err)
		}
		return err
	}
	// Clean first transfers record the repository HEAD. A forced refresh has
	// already stored its comparison snapshot above, whether or not outstanding
	// guest work remains (#313).
	if !opts.preserveRecoveryBase {
		if err := m.recordRecoveryBase(ctx); err != nil {
			return err
		}
	}
	if !terminalLaunch {
		opts.print(fmt.Sprintf("Workspace de la sandbox prêt : %s dans %s.\n", pluralFrench(len(included), "fichier", "fichiers"), msbGuestWorkspace))
	}
	return nil
}

const guestRecoveryAdvanceMarker = "RECOVERY-BASE-ADVANCE"
const guestRecoveryBasePrefix = "RECOVERY-BASE="
const guestRecoveryBaseRef = "refs/codebox/recovery-base"

// guestRecoveryRefreshScript refreshes a guest without losing the diff from
// its recovery base. The backup commit makes rollback possible even when the
// patch conflicts with the incoming host snapshot. The marker means the host
// already contains all recovered work, so the recovery base can advance.
func guestRecoveryRefreshScript(workspace, archivePath, base, gitName, gitEmail string) string {
	changedPath := "/tmp/codebox-refresh-changed"
	incomingPath := "/tmp/codebox-refresh-incoming"
	conflictMessage := "L’instantané du poste actualisé entre en conflit avec le travail de la sandbox. L’état d’avant l’actualisation a été restauré."
	applyProgram := "set -e; for file do" +
		" if git diff --quiet \"$BACKUP\" -- \":(literal)$file\"; then :; else" +
		" patch=$(mktemp /tmp/codebox-refresh-file.XXXXXX)" +
		"; git diff --no-renames --binary \"$BASE\" \"$BACKUP\" -- \":(literal)$file\" > \"$patch\"" +
		"; if ! git apply --3way \"$patch\"; then rm -f \"$patch\"" +
		"; printf '%s\\n' " + shellQuote(conflictMessage) + " >&2; exit 1; fi" +
		"; rm -f \"$patch\"; fi; done"
	return "set -eu; cd " + shellQuote(workspace) +
		"; REAL_INDEX=$(git rev-parse --git-path index)" +
		"; SAVED_INDEX=$(mktemp /tmp/codebox-original-index.XXXXXX)" +
		"; BASE_TMP=$(mktemp -d /tmp/codebox-refresh-base.XXXXXX)" +
		"; cp \"$REAL_INDEX\" \"$SAVED_INDEX\"" +
		// The restored index still describes the pre-refresh worktree, but the
		// tar extraction has already replaced files in place with whole-second
		// mtimes. With a current index mtime, git trusts that stale stat data
		// and skips re-reading changed files; backdating the index marks every
		// restored entry racily clean, forcing content re-reads.
		"; restore_index() { rm -rf \"$BASE_TMP\"; if [ -n \"$SAVED_INDEX\" ]; then cp \"$SAVED_INDEX\" \"$REAL_INDEX\"; git update-index -q --really-refresh || true; touch -t 200001010000 \"$REAL_INDEX\"; rm -f \"$SAVED_INDEX\"; SAVED_INDEX=; fi; }" +
		"; trap restore_index EXIT HUP INT TERM" +
		"; ORIGINAL_HEAD=$(git rev-parse HEAD)" +
		"; LOCAL_INIT_BACKUP=$(git config --local --get codebox.github-local-init-backup 2>/dev/null || true)" +
		"; EFFECTIVE_BASE=" + shellQuote(base) +
		"; if [ -n \"$LOCAL_INIT_BACKUP\" ]; then" +
		" GIT_INDEX_FILE=\"$BASE_TMP/idx\" git read-tree " + shellQuote(base) + ";" +
		" init_added=0;" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e " + shellQuote(base) + ":\"$p\" 2>/dev/null && git cat-file -e \"$LOCAL_INIT_BACKUP:$p\" 2>/dev/null; then" +
		" info=$(git ls-tree \"$LOCAL_INIT_BACKUP\" -- \"$p\");" +
		" mode=$(printf '%s' \"$info\" | awk '{print $1}');" +
		" oid=$(printf '%s' \"$info\" | awk '{print $3}');" +
		" GIT_INDEX_FILE=\"$BASE_TMP/idx\" git update-index --add --cacheinfo \"$mode,$oid,$p\";" +
		" init_added=1;" +
		" fi; done;" +
		" if [ \"$init_added\" -eq 1 ]; then" +
		" EFFECTIVE_BASE=$(GIT_INDEX_FILE=\"$BASE_TMP/idx\" git write-tree);" +
		" fi; fi" +
		"; git add -A" +
		"; if [ -n \"$LOCAL_INIT_BACKUP\" ]; then" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e \"HEAD:$p\" 2>/dev/null && git cat-file -e \"$LOCAL_INIT_BACKUP:$p\" 2>/dev/null && [ -e \"$p\" ]; then" +
		" git add -f -- \"$p\"; fi; done; fi" +
		"; TREE=$(git write-tree)" +
		"; BACKUP=$(git -c user.name=" + shellQuote(gitName) + " -c user.email=" + shellQuote(gitEmail) +
		" commit-tree \"$TREE\" -p HEAD -m " + shellQuote("codebox : sauvegarde de récupération avant actualisation") + ")" +
		"; rollback() { git reset --hard \"$BACKUP\" && git clean -fd && git reset --mixed \"$ORIGINAL_HEAD\"; }" +
		// Capture guest paths before extraction can overwrite any of them.
		"; git diff --name-only --diff-filter=ADMT --no-renames -z \"$EFFECTIVE_BASE\" \"$BACKUP\" > " + shellQuote(changedPath) +
		"; rm -rf " + shellQuote(incomingPath) + "; mkdir " + shellQuote(incomingPath) +
		"; if ! tar -xzf " + shellQuote(archivePath) + " -C " + shellQuote(incomingPath) +
		"; then rollback; printf '%s\\n' 'L’instantané du poste actualisé n’a pas pu être lu. L’état d’avant l’actualisation a été restauré.' >&2; exit 1; fi" +
		"; if ! mkdir -p " + shellQuote(workspace) + " || ! tar -xzf " + shellQuote(archivePath) + " -C " + shellQuote(workspace) +
		"; then rollback; printf '%s\\n' 'L’instantané du poste actualisé n’a pas pu être extrait. L’état d’avant l’actualisation a été restauré.' >&2; exit 1; fi" +
		"; rm -f " + shellQuote(archivePath) +
		// Additive extraction leaves guest content in place when the archive
		// omits a path. Restore omitted paths to their base state, or remove
		// additions, so leftover guest content cannot prove its own recovery.
		"; if ! INCOMING=" + shellQuote(incomingPath) + " BASE=\"$EFFECTIVE_BASE\" xargs -0 -n 50 sh -c 'set -e; for file do if [ ! -e \"$INCOMING/$file\" ] && [ ! -L \"$INCOMING/$file\" ]; then if git cat-file -e \"$BASE:$file\" 2>/dev/null; then git restore --source=\"$BASE\" --worktree -- \":(literal)$file\"; else rm -f -- \"$file\"; fi; fi; done' sh < " + shellQuote(changedPath) +
		"; then rollback; rm -rf " + shellQuote(incomingPath) + "; printf '%s\\n' 'Les modifications de la sandbox n’ont pas pu être comparées à l’instantané actualisé du poste. L’état d’avant l’actualisation a été restauré.' >&2; exit 1; fi" +
		// The comparison base describes the refreshed host tree before guest
		// work is reapplied. Later edits to refreshed files therefore remain
		// visible while outstanding guest work stays distinguishable.
		"; git add -A" +
		"; if [ -n \"$LOCAL_INIT_BACKUP\" ]; then" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e \"HEAD:$p\" 2>/dev/null && git cat-file -e \"$LOCAL_INIT_BACKUP:$p\" 2>/dev/null; then" +
		" if [ -e \"$p\" ]; then git add -f -- \"$p\"; else git rm --cached --quiet --ignore-unmatch -- \"$p\"; fi;" +
		" fi; done; fi" +
		"; HOST_TREE=$(git write-tree)" +
		"; REFRESH_BASE=$(git -c user.name=" + shellQuote(gitName) + " -c user.email=" + shellQuote(gitEmail) +
		" commit-tree \"$HOST_TREE\" -p " + shellQuote(base) + " -m " + shellQuote("codebox : instantané de comparaison de récupération actualisé") + ")" +
		"; git add -A -N" +
		// Apply each file independently: a host may already contain some, but
		// not all, of the guest changes. Skip recovered content, then use a
		// three-way apply so independent host edits survive alongside guest work.
		"; if ! BASE=\"$EFFECTIVE_BASE\" BACKUP=\"$BACKUP\" xargs -0 -n 50 sh -c " + shellQuote(applyProgram) + " sh < " + shellQuote(changedPath) +
		"; then rollback; rm -rf " + shellQuote(incomingPath) + "; exit 1; fi" +
		"; rm -f " + shellQuote(changedPath) + " && rm -rf " + shellQuote(incomingPath) +
		"; git update-ref " + shellQuote(guestRecoveryBaseRef) + " \"$REFRESH_BASE\"" +
		"; if [ -n \"$LOCAL_INIT_BACKUP\" ]; then git config --local codebox.github-local-init-backup \"$REFRESH_BASE\"; fi" +
		"; git add -A -N" +
		"; if [ -n \"$LOCAL_INIT_BACKUP\" ]; then" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e \"HEAD:$p\" 2>/dev/null && [ -e \"$p\" ]; then git add -f -N -- \"$p\"; fi; done; fi" +
		"; if git diff --quiet \"$REFRESH_BASE\" --; then printf '%s\\n' " + guestRecoveryAdvanceMarker + "; fi" +
		"; printf '%s%s\\n' " + shellQuote(guestRecoveryBasePrefix) + " \"$REFRESH_BASE\""
}

// recoveryBasePath is the host path of the recorded recovery base for one
// instance (#313). Keeping it on the host, not as a guest git ref, puts it
// out of the agent's reach: the base cannot move with the agent's commits.
func recoveryBasePath(stateDir, instance string) string {
	return filepath.Join(InstanceStateDir(stateDir, instance), "guest-recovery-base")
}

// isCommitSHA reports whether s looks like a full git commit id. The base is
// interpolated into a guest shell command, so anything else (a flag, a ref
// with shell metacharacters) is rejected and the legacy path is used.
func isCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// recordRecoveryBase stores the guest's current HEAD as the recovery base
// after a host-initiated snapshot commit.
func (m *SealedGuestHost) recordRecoveryBase(ctx context.Context) error {
	head, err := m.guestOutput(ctx, "git rev-parse HEAD")
	if err != nil {
		return fmt.Errorf("enregistrement de la base de récupération de la sandbox : %w", err)
	}
	sha := strings.TrimSpace(head)
	if !isCommitSHA(sha) {
		return fmt.Errorf("enregistrement de la base de récupération de la sandbox : HEAD inattendu %q", sha)
	}
	return m.storeRecoveryBase(sha)
}

// storeRecoveryBase persists a validated guest commit as the comparison base.
func (m *SealedGuestHost) storeRecoveryBase(sha string) error {
	if !isCommitSHA(sha) {
		return fmt.Errorf("enregistrement de la base de récupération de la sandbox : commit inattendu %q", sha)
	}
	path := recoveryBasePath(m.stateDirOrDefault(), m.InstanceName())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(sha+"\n"), 0o600)
}

// guestDiffBase returns the commit the guest diffs are taken against: the
// recorded recovery base, or "HEAD" for an environment created before this
// tracking existed (#313). The legacy fallback keeps old behavior, and
// GuestRecoveryWarning makes its limit explicit instead of guessing a base.
func (m *SealedGuestHost) guestDiffBase() string {
	data, err := os.ReadFile(recoveryBasePath(m.stateDirOrDefault(), m.InstanceName()))
	if err != nil {
		return "HEAD"
	}
	if sha := strings.TrimSpace(string(data)); isCommitSHA(sha) {
		return sha
	}
	return "HEAD"
}

// GuestRecoveryWarning returns the limitation to show for an environment
// created before recovery-base tracking (#313): committed guest work is
// invisible to the legacy HEAD diff, so "no changes" must not read as "all
// work recovered". It returns "" for a guest with a recorded base and for a
// guest that was never provisioned (which holds no work at all).
func (m *SealedGuestHost) GuestRecoveryWarning(ctx context.Context) (string, error) {
	provisioned, err := m.guestWorkspaceProvisioned(ctx)
	if err != nil || !provisioned {
		return "", err
	}
	if m.guestDiffBase() != "HEAD" {
		return "", nil
	}
	return "Cet environnement a été créé avant le suivi des changements commités : les changements déjà commités dans la sandbox ne sont PAS inclus dans l'export ni dans la récupération. Sauvegardez ces commits (push ou récupération manuelle) avant de recréer la sandbox.", nil
}

// ensureGuestRepository makes the initial guest workspace a Git repository
// with one commit, so guest changes can be delivered as a reviewed diff,
// including for a project root that is not a Git repository on the host.
//
// The host's history is deliberately NOT transferred. A git bundle would
// carry committed content the transfer filter cannot inspect, and the filter
// is the boundary; a snapshot that is filtered file by file is the property
// worth keeping. The host origin URL is recorded as a remote for later
// branch/PR delivery only after the project approves the GitHub binding (P13).
// A host refresh must never append that snapshot to an already publishable
// branch: the agent's own reviewed commits must remain the only additions.
func guestRepositoryBootstrapScript(workspace, gitName, gitEmail string) string {
	return "set -eu; cd " + shellQuote(workspace) +
		"; if git config --local --get codebox.github-workflow-origin >/dev/null 2>&1 || git config --local --get codebox.github-workflow-branch >/dev/null 2>&1 || git config --local --get codebox.github-workflow-snapshot-policy >/dev/null 2>&1; then " +
		"echo 'GitHub : publication automatique refusée. La copie du poste a été transférée dans la sandbox mais pas commitée sur la branche publiable. Relisez et récupérez ces changements avec codebox workspace apply.' >&2; exit 1; fi" +
		"; if ! git rev-parse --git-dir >/dev/null 2>&1; then git init -q; git symbolic-ref HEAD refs/heads/main; fi" +
		"; git add -A" +
		"; git -c user.name=" + shellQuote(gitName) + " -c user.email=" + shellQuote(gitEmail) +
		" commit -q -m " + shellQuote("codebox : instantané initial de la sandbox depuis l’arbre de travail du poste") + " --allow-empty"
}

func (m *SealedGuestHost) ensureGuestRepository(ctx context.Context) error {
	// -q and an explicit identity keep the command independent of the guest's
	// global configuration, which the user may have changed. The publication
	// guard precedes any staging or write. Missing or unreadable markers mean
	// the old, non-publishable snapshot behavior.
	return m.guestShell(ctx, guestRepositoryBootstrapScript(msbGuestWorkspace, m.gitIdentityName(), m.gitIdentityEmail()))
}

// gitIdentityName and gitIdentityEmail resolve the guest commit identity from
// the P11 user settings, falling back to the documented defaults.
func (m *SealedGuestHost) gitIdentityName() string {
	name, _ := guestGitIdentity(hostGitIdentity())
	return name
}

func (m *SealedGuestHost) gitIdentityEmail() string {
	_, email := guestGitIdentity(hostGitIdentity())
	return email
}

// guestWorkspaceProvisioned reports whether the guest already has a workspace
// repository with a commit.
//
// The probe asks for a resolvable HEAD rather than the presence of .git: a
// repository with no commit (an interrupted provision, or a hand-made empty
// repo) cannot produce a diff, so treating it as provisioned would leave
// change delivery broken with no way to notice.
func (m *SealedGuestHost) guestWorkspaceProvisioned(ctx context.Context) (bool, error) {
	stdout, _, code, err := m.guestExecCapture(ctx,
		"cd "+shellQuote(msbGuestWorkspace)+" && git rev-parse --verify -q HEAD >/dev/null && echo yes || echo no")
	if err != nil {
		return false, err
	}
	if code != 0 {
		return false, fmt.Errorf("impossible de déterminer si le workspace de la sandbox est provisionné")
	}
	return strings.TrimSpace(stdout) == "yes", nil
}

// guestExcludedInitPaths lists the codebox-generated init files that GitHub
// branch preparation keeps readable in /workspace under .git/info/exclude when
// absent from the remote default branch (#509).
const guestExcludedInitPaths = ".codebox/project.json .codebox/lock.json AGENTS.md"

// guestWorkingTreeDirtyScript checks git status plus any agent modification or
// deletion to excluded local init files against their restored snapshot backup,
// so workspace sync never overwrites agent edits to AGENTS.md (#509).
func guestWorkingTreeDirtyScript(workspace string) string {
	return "cd " + shellQuote(workspace) +
		" && git status --porcelain" +
		" && backup=$(git config --local --get codebox.github-local-init-backup 2>/dev/null || true)" +
		" && if [ -n \"$backup\" ]; then" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e \"HEAD:$p\" 2>/dev/null && git cat-file -e \"$backup:$p\" 2>/dev/null; then" +
		" if [ ! -e \"$p\" ]; then printf ' D %s\\n' \"$p\";" +
		" elif [ \"$(git hash-object \"$p\")\" != \"$(git rev-parse \"$backup:$p\")\" ]; then printf ' M %s\\n' \"$p\"; fi;" +
		" fi; done; fi"
}

// guestDiffCommand produces a git diff against baseRef while also tracking any
// agent edit or deletion to excluded local init files using a temporary index,
// leaving the guest's live .git/index untouched so those files remain
// unpublishable on GitHub (#509). baseRefToken must already be safe for shell
// interpolation (e.g. "HEAD", a validated hex SHA, or a shellQuote'd ref).
func guestDiffCommand(workspace, baseRefToken, extraFlags string) string {
	return "cd " + shellQuote(workspace) +
		" && git add -A -N" +
		" && backup=$(git config --local --get codebox.github-local-init-backup 2>/dev/null || true)" +
		" && if [ -n \"$backup\" ]; then" +
		" tmp=$(mktemp -d /tmp/codebox-diff.XXXXXX); trap 'rm -rf \"$tmp\"' EXIT HUP INT TERM;" +
		" cp \"$(git rev-parse --git-path index)\" \"$tmp/idx\";" +
		" base_ref=" + baseRefToken + ";" +
		" GIT_INDEX_FILE=\"$tmp/base_idx\" git read-tree \"$base_ref\";" +
		" added=0;" +
		" for p in " + guestExcludedInitPaths + "; do" +
		" if ! git cat-file -e \"HEAD:$p\" 2>/dev/null && git cat-file -e \"$backup:$p\" 2>/dev/null; then" +
		" if git cat-file -e \"$base_ref:$p\" 2>/dev/null; then" +
		" info=$(git ls-tree \"$base_ref\" -- \"$p\");" +
		" mode=$(printf '%s' \"$info\" | awk '{print $1}');" +
		" oid=$(printf '%s' \"$info\" | awk '{print $3}');" +
		" GIT_INDEX_FILE=\"$tmp/idx\" git update-index --add --cacheinfo \"$mode,$oid,$p\";" +
		" else" +
		" info=$(git ls-tree \"$backup\" -- \"$p\");" +
		" mode=$(printf '%s' \"$info\" | awk '{print $1}');" +
		" oid=$(printf '%s' \"$info\" | awk '{print $3}');" +
		" GIT_INDEX_FILE=\"$tmp/base_idx\" git update-index --add --cacheinfo \"$mode,$oid,$p\";" +
		" GIT_INDEX_FILE=\"$tmp/idx\" git update-index --add --cacheinfo \"$mode,$oid,$p\";" +
		" fi;" +
		" added=1;" +
		" fi; done;" +
		" if [ \"$added\" -eq 1 ]; then" +
		" base_tree=$(GIT_INDEX_FILE=\"$tmp/base_idx\" git write-tree);" +
		" GIT_INDEX_FILE=\"$tmp/idx\" git diff \"$base_tree\" " + extraFlags + ";" +
		" else git diff " + baseRefToken + " " + extraFlags + "; fi;" +
		" else git diff " + baseRefToken + " " + extraFlags + "; fi"
}

// guestWorkingTreeDirty returns the guest's porcelain status, or "" when the
// tree is clean. A guest without a repository (or with an unreadable one) is
// reported as an error rather than as clean: reading a failure as "nothing to
// lose" is how a refresh would overwrite work.
func (m *SealedGuestHost) guestWorkingTreeDirty(ctx context.Context) (string, error) {
	stdout, stderr, code, err := m.guestExecCapture(ctx,
		guestWorkingTreeDirtyScript(msbGuestWorkspace))
	if err != nil {
		return "", err
	}
	if code != 0 {
		detail := strings.TrimSpace(stderr)
		if detail == "" {
			detail = "git status a échoué dans le workspace de la sandbox"
		}
		return "", fmt.Errorf("impossible de lire l'état du workspace de la sandbox : %s", detail)
	}
	return strings.TrimSpace(stdout), nil
}

// guestChangesSinceBase reports whether tracked guest content differs from the
// last host snapshot, including committed work that a HEAD-only dirty check
// would miss. Untracked files are covered separately by guestWorkingTreeDirty.
func (m *SealedGuestHost) guestChangesSinceBase(ctx context.Context, base string) (bool, error) {
	_, stderr, code, err := m.guestExecCapture(ctx,
		"cd "+shellQuote(msbGuestWorkspace)+" && git diff --quiet "+base+" --")
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("impossible de comparer le workspace de la sandbox à sa base de récupération : %s", strings.TrimSpace(stderr))
	}
}

// guestShell runs a command in the guest, surfacing stderr on failure.
func (m *SealedGuestHost) guestShell(ctx context.Context, command string) error {
	code, stderr, err := m.guestExec(ctx, command)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("la commande dans la sandbox s'est terminée avec le code %d : %s", code, strings.TrimSpace(stderr))
	}
	return nil
}

func (m *SealedGuestHost) exportGuestDiff(ctx context.Context) (string, error) {
	// `git add -A -N` below mutates the repository it runs in; on a
	// bind-mounted instance that repository is the user's own checkout.
	if err := m.requireSealedWorkspace(ctx); err != nil {
		return "", err
	}
	// `git add -A -N` marks untracked files intent-to-add so they appear in
	// the diff; without it, new files would be invisible in the export. The
	// diff runs against the recovery base, not HEAD, so work the agent
	// already committed is exported too (#313); --binary carries binary
	// content.
	cmd := guestDiffCommand(msbGuestWorkspace, m.guestDiffBase(), "--binary")
	stdout, stderr, code, err := m.guestExecCapture(ctx, cmd)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("la sandbox n'a pas pu produire de diff (code %d) : %s", code, strings.TrimSpace(stderr))
	}
	return stdout, nil
}

// ExportGuestChanges produces a reviewable patch of the guest's work and
// writes it to the host. It is the change-delivery path for a project without
// an enabled GitHub grant; when enabled, the guest can also deliver reviewed
// changes through its GitHub branch and PR workflow.
//
// The patch is written outside the project by default (host state), so
// reviewing it does not itself dirty the checkout.
func (m *SealedGuestHost) ExportGuestChanges(ctx context.Context, outPath string) (string, error) {
	stdout, err := m.exportGuestDiff(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(stdout) == "" {
		return "", nil
	}
	if outPath == "" {
		outPath = filepath.Join(InstanceStateDir(DefaultStateDir(), m.InstanceName()), "guest-changes.patch")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(outPath, []byte(stdout), 0o600); err != nil {
		return "", err
	}
	return outPath, nil
}
