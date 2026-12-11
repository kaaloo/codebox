package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// statsCmd implements the consent and inspection surface of issue #181:
//
//	stats on    # explicit opt-in
//	stats off   # stop sending immediately and drop the queue
//	stats show  # exactly what is (or would be) sent
//
// `stats` alone is `stats show`.
func statsCmd(args []string) (int, error) {
	sub := "show"
	if len(args) > 0 {
		sub = args[0]
		if len(args) > 1 {
			return 2, errors.New(ui18n.Tf("stats.unknown_arg", map[string]any{"Arg": args[1]}))
		}
	}
	path, err := codebox.UserSettingsPath()
	if err != nil {
		return 1, err
	}
	fs := codebox.DefaultFS
	stateDir := codebox.DefaultStateDir()
	switch sub {
	case "on":
		if err := codebox.WriteStatsConsent(fs, path, true, true); err != nil {
			return 1, err
		}
		// Synchronize a pending setup decision too: resuming an interrupted
		// wizard must not undo an opt-in just given.
		if j, err := codebox.ReadSetupJournal(fs, stateDir); err == nil && !j.StatsEnabled {
			j.StatsEnabled = true
			j.StatsConsentAsked = true
			if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
				return 1, fmt.Errorf("%s %w", ui18n.T("stats.journal_record_accept_failed"), err)
			}
		}
		fmt.Println(ui18n.T("stats.enabled"))
		if codebox.StatsEndpoint() == "" {
			fmt.Println(ui18n.T("stats.no_endpoint_configured"))
		}
		codebox.StatsFlushSpawn()
		return 0, nil
	case "off":
		if err := codebox.WriteStatsConsent(fs, path, false, true); err != nil {
			return 1, err
		}
		// Invalidate a pending setup decision BEFORE clearing the queue: an
		// enqueue that reads the journal between these two steps must already
		// see the refusal, or `stats off` would return with events still queued.
		if j, err := codebox.ReadSetupJournal(fs, stateDir); err == nil && j.StatsEnabled {
			j.StatsEnabled = false
			j.StatsConsentAsked = true
			if err := codebox.WriteSetupJournal(fs, stateDir, j); err != nil {
				return 1, fmt.Errorf("%s %w", ui18n.T("stats.journal_record_withdraw_failed"), err)
			}
		}
		if err := codebox.ClearStatsQueue(fs, stateDir); err != nil {
			return 1, err
		}
		fmt.Println(ui18n.T("stats.disabled"))
		return 0, nil
	case "show":
		return statsShowCmd(fs, stateDir, path)
	default:
		return 2, errors.New(ui18n.Tf("stats.unknown_command", map[string]any{"Command": sub}))
	}
}

func statsShowCmd(fs codebox.FS, stateDir, settingsPath string) (int, error) {
	enabled, asked := codebox.ReadStatsConsent(fs, settingsPath)
	// An answered setup journal decision is newer than the durable setting:
	// display the effective consent, not the stale one.
	if j, err := codebox.ReadSetupJournal(fs, stateDir); err == nil && j.StatsConsentAsked {
		enabled, asked = j.StatsEnabled, true
	}
	fmt.Println(ui18n.T("stats.show.title"))
	fmt.Println()
	switch {
	case !asked:
		fmt.Println(ui18n.T("stats.show.consent_unasked"))
	case enabled:
		fmt.Println(ui18n.T("stats.show.consent_accepted"))
	default:
		fmt.Println(ui18n.T("stats.show.consent_refused"))
	}
	endpoint := codebox.StatsEndpoint()
	if endpoint == "" {
		fmt.Println(ui18n.T("stats.show.delivery_no_endpoint"))
	} else if enabled {
		fmt.Println(ui18n.Tf("stats.show.delivery_enabled", map[string]any{"Endpoint": endpoint}))
	} else {
		fmt.Println(ui18n.T("stats.show.delivery_disabled"))
	}
	if id := codebox.ReadStatsMachineID(fs, stateDir); id != "" {
		fmt.Println(ui18n.Tf("stats.show.machine_id", map[string]any{"ID": id}))
	} else {
		fmt.Println(ui18n.T("stats.show.machine_id_pending"))
	}
	if root := resolveProjectRootForAux(); root != "" {
		if id := codebox.ReadStatsProjectID(fs, stateDir, root); id != "" {
			fmt.Println(ui18n.Tf("stats.show.project_id", map[string]any{"ID": id}))
		}
	}

	events, err := codebox.PendingStatsEvents(fs, stateDir)
	if err != nil {
		return 1, err
	}
	fmt.Println()
	if len(events) == 0 {
		fmt.Println(ui18n.T("stats.show.no_pending"))
		return 0, nil
	}
	fmt.Println(ui18n.Tp("stats.show.queue_count", len(events), nil))
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return 1, err
		}
		fmt.Println(string(data))
	}
	if !enabled {
		fmt.Fprintln(os.Stderr, ui18n.T("stats.show.queue_blocked_refused"))
	}
	return 0, nil
}
