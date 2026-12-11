package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

func updateCommandSkipsStartupRecovery(args []string) bool {
	for _, arg := range args {
		if arg == "--recover" || arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

func updateCmd(args []string, projectRoot string) (int, error) {
	var selected []string
	approve := false
	recover := false
	rollback := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--help", "-h":
			fmt.Println(ui18n.T("update.help"))
			return 0, nil
		case "--skill":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return 2, errors.New(ui18n.T("update.skill_requires_id"))
			}
			i++
			selected = append(selected, args[i])
		case "--yes":
			approve = true
		case "--recover":
			recover = true
		case "--rollback":
			rollback = true
		default:
			return 2, errors.New(ui18n.Tf("update.unknown_option", map[string]any{"Option": args[i]}))
		}
	}
	if rollback && !recover {
		return 2, errors.New(ui18n.T("update.rollback_requires_recover"))
	}
	if recover {
		if len(selected) > 0 {
			return 2, errors.New(ui18n.T("update.recover_incompatible_skill"))
		}
		if !rollback {
			if err := codebox.RecoverProjectUpdate(codebox.DefaultFS, projectRoot); err != nil {
				return 1, fmt.Errorf("%w\n%s", err, ui18n.T("update.recover_rollback_hint"))
			}
			fmt.Println(ui18n.T("update.recovered"))
			return 0, nil
		}
		if !approve {
			if !isTTY() {
				fmt.Println(ui18n.T("update.rollback_preview_only"))
				return 0, nil
			}
			fmt.Printf("%s ", ui18n.T("update.rollback_confirm"))
			reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			if !isAffirmativeAnswer(reply) {
				fmt.Println(ui18n.T("update.no_changes_applied"))
				return 0, nil
			}
		}
		backupDir, err := codebox.RollbackProjectUpdate(codebox.DefaultFS, projectRoot)
		if err != nil {
			return 1, err
		}
		fmt.Println(ui18n.Tf("update.rollback_done", map[string]any{"Backup": filepath.Base(backupDir)}))
		return 0, nil
	}
	if err := codebox.RecoverProjectUpdate(codebox.DefaultFS, projectRoot); err != nil {
		return 1, fmt.Errorf("%s %w", ui18n.T("update.recover_failed"), err)
	}
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(projectRoot))
	if err != nil {
		return 1, err
	}
	if manifest.SkillsLocalOnly {
		return 1, errors.New(ui18n.T("update.requires_versioned_skills"))
	}
	if len(selected) == 0 && len(manifest.Skills) == 0 {
		plan, err := codebox.PlanProjectUpdate(context.Background(), codebox.DefaultFS, projectRoot, nil, "", nil)
		if err != nil {
			return 1, err
		}
		if !plan.NoOp {
			return 1, errors.New("unexpected update plan for project without versioned skills")
		}
		fmt.Println(ui18n.T("update.no_versioned_skills"))
		return 0, nil
	}
	selectedIDs := make(map[string]bool, len(manifest.Skills))
	for _, id := range manifest.Skills {
		selectedIDs[id] = true
	}
	seen := map[string]bool{}
	for _, id := range selected {
		if !selectedIDs[id] {
			return 2, errors.New(ui18n.Tf("update.skill_not_selected", map[string]any{"ID": id}))
		}
		if seen[id] {
			return 2, errors.New(ui18n.Tf("update.skill_duplicate", map[string]any{"ID": id}))
		}
		seen[id] = true
	}
	revision, err := codebox.LatestProjectSkillsRevision(context.Background())
	if err != nil {
		return 1, err
	}
	plan, err := codebox.PlanProjectUpdate(context.Background(), codebox.DefaultFS, projectRoot, selected, revision, nil)
	if err != nil {
		return 1, err
	}
	if plan.NoOp {
		fmt.Println(ui18n.T("update.already_up_to_date"))
		return 0, nil
	}
	fmt.Println(ui18n.Tf("update.available_header", map[string]any{"Revision": revision}))
	for _, change := range plan.Changes {
		from := change.FromRevision
		if from == "" {
			from = "unlocked"
		}
		fromDigest := change.FromSHA256
		if len(fromDigest) > 12 {
			fromDigest = fromDigest[:12]
		}
		toDigest := change.ToSHA256
		if len(toDigest) > 12 {
			toDigest = toDigest[:12]
		}
		fmt.Printf("  %s  %s (%s) -> %s (%s)\n", change.ID, from, fromDigest, change.ToRevision, toDigest)
	}
	managedDiff, err := plan.ManagedInstructionsDiff()
	if err != nil {
		return 1, fmt.Errorf("%s %w", ui18n.T("update.managed_diff_failed"), err)
	}
	if managedDiff != "" {
		fmt.Print(managedDiff)
	}
	if !approve {
		if !isTTY() {
			fmt.Println(ui18n.T("update.preview_only"))
			return 0, nil
		}
		fmt.Printf("%s ", ui18n.T("update.apply_confirm"))
		reply, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if !isAffirmativeAnswer(reply) {
			fmt.Println(ui18n.T("update.no_changes_applied"))
			return 0, nil
		}
	}
	if err := plan.Apply(codebox.DefaultFS); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tp("update.applied", len(plan.Changes), nil))
	fmt.Println(ui18n.T("update.sandbox_unchanged_note"))
	return 0, nil
}

// isAffirmativeAnswer reports whether a free-text confirmation answer means yes.
// Confirmation prompts accept both English and French affirmative forms regardless of locale.
func isAffirmativeAnswer(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "o", "oui", "y", "yes":
		return true
	}
	return false
}
