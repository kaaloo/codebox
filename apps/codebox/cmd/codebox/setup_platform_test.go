package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
)

// TestSetupPlatformStageUnreachableRetryThenContinue pins the retry answer for
// a keyed platform: C stores unvalidated, R re-asks.
func TestSetupPlatformStageUnreachableRetryThenContinue(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential, Platforms: []codebox.SetupPlatform{{Kind: "mistral"}}}
	store := &fakeSetupStore{}
	calls := 0
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
			calls++
			if calls == 1 {
				return codebox.CredentialProbe{Unreachable: true, Detail: "dial tcp: timeout"}
			}
			return codebox.CredentialProbe{}
		},
	}
	if _, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("k1\nr\nk2\n")), true, &j, fs, stateDir); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if store.puts[codebox.CredentialKind("mistral:api.mistral.ai")] != "k2" || calls != 2 {
		t.Fatalf("retry path: puts=%+v calls=%d", store.puts, calls)
	}
}

func TestSetupPlatformStageAbortsOnUnansweredRetry(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	fs := codebox.DefaultFS
	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential, Platforms: []codebox.SetupPlatform{{Kind: "mistral"}}}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: fs, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
			return codebox.CredentialProbe{Unreachable: true, Detail: "down"}
		},
	}
	_, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("k\n")), true, &j, fs, stateDir)
	if err == nil {
		t.Fatal("EOF at the retry prompt must cancel, not store an unvalidated key")
	}
	if len(store.puts) != 0 {
		t.Fatalf("nothing may be stored: %+v", store.puts)
	}
	var rejected codebox.RejectedCredentialError
	if errors.As(err, &rejected) {
		t.Fatal("unreachable is not a rejection")
	}
}

func TestChooseSetupPlatformsTextMultiSelectAndEOF(t *testing.T) {
	forceNonTTY(t)
	chosen, err := chooseSetupPlatforms(nil, bufio.NewReader(strings.NewReader("1,2\n")))
	if err != nil {
		t.Fatalf("choose platforms: %v", err)
	}
	if len(chosen) != 2 || chosen[0].Kind != string(codebox.ProviderOpenAICompatible) || chosen[1].Kind != string(codebox.ProviderMistral) {
		t.Fatalf("selection = %+v", chosen)
	}
	if _, err := chooseSetupPlatforms(nil, bufio.NewReader(strings.NewReader(""))); err == nil {
		t.Fatal("EOF must cancel instead of accepting the fresh OpenAI-compatible default")
	}
}

func TestChooseSetupPlatformsTextCanRemoveOpenAICompatible(t *testing.T) {
	forceNonTTY(t)
	chosen, err := chooseSetupPlatforms([]codebox.SetupPlatform{{Kind: string(codebox.ProviderOpenAICompatible)}, {Kind: string(codebox.ProviderMistral), CredentialRef: "mistral:api.mistral.ai"}}, bufio.NewReader(strings.NewReader("2\n")))
	if err != nil {
		t.Fatalf("choose platforms: %v", err)
	}
	if len(chosen) != 1 || chosen[0].Kind != string(codebox.ProviderMistral) || chosen[0].CredentialRef != "mistral:api.mistral.ai" {
		t.Fatalf("OpenAI-compatible was not removed: %+v", chosen)
	}
	if _, err := chooseSetupPlatforms([]codebox.SetupPlatform{{Kind: string(codebox.ProviderOpenAICompatible)}}, bufio.NewReader(strings.NewReader("\n"))); err != nil {
		t.Fatalf("an explicit empty-line confirmation should retain current choices: %v", err)
	}
}

func TestChooseSetupPlatformsHuhRunsMultiSelect(t *testing.T) {
	originalHuh, originalRun := wizardHuhFn, huhRun
	wizardHuhFn = func() bool { return true }
	calls := 0
	huhRun = func(form *huh.Form) error {
		calls++
		if form == nil {
			t.Fatal("provider selection form was not built")
		}
		return nil
	}
	t.Cleanup(func() { wizardHuhFn, huhRun = originalHuh, originalRun })
	chosen, err := chooseSetupPlatforms(nil, bufio.NewReader(strings.NewReader("")))
	if err != nil || calls != 1 {
		t.Fatalf("Huh selector: calls=%d err=%v", calls, err)
	}
	if len(chosen) != 1 || chosen[0].Kind != string(codebox.ProviderOpenAICompatible) {
		t.Fatalf("Huh default selection = %+v", chosen)
	}
}

// forceLineWizard pins the interactive line renderer (a terminal with huh
// disabled, e.g. --no-color) for a resume test while leaving the REAL platform
// chooser and resume confirmation in place, so the scripted input exercises
// the #305 prompts instead of a stub.
func forceLineWizard(t *testing.T) {
	t.Helper()
	origTTY, origHuh := stdinIsTTYFn, wizardHuhFn
	stdinIsTTYFn = func() bool { return true }
	wizardHuhFn = func() bool { return false }
	t.Cleanup(func() { stdinIsTTYFn, wizardHuhFn = origTTY, origHuh })
}

// forcePipedWizard pins a piped run: no terminal, the line renderer, and the
// real resume confirmation (which must then stay out of the input's way).
func forcePipedWizard(t *testing.T) {
	t.Helper()
	origTTY, origHuh := stdinIsTTYFn, wizardHuhFn
	stdinIsTTYFn = func() bool { return false }
	wizardHuhFn = func() bool { return false }
	t.Cleanup(func() { stdinIsTTYFn, wizardHuhFn = origTTY, origHuh })
}

func defaultOpenAISetupPlatform() codebox.SetupPlatform {
	return codebox.SetupPlatform{
		Kind:    string(codebox.ProviderOpenAICompatible),
		Name:    codebox.DefaultOpenAICompatibleName,
		BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
	}
}

func resumeTestJournal(platforms []codebox.SetupPlatform, kinds ...string) codebox.SetupJournal {
	return codebox.SetupJournal{
		SchemaVersion: 1, Stage: codebox.StageCredential,
		Platforms: platforms, CredentialKinds: kinds,
	}
}

func resumeTestWizard(stateDir string, store *fakeSetupStore) codebox.SetupWizard {
	return codebox.SetupWizard{
		FS: codebox.DefaultFS, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		ValidateProvider: func(context.Context, codebox.InferenceProvider, string) codebox.CredentialProbe {
			return codebox.CredentialProbe{}
		},
	}
}

// TestConfirmResumePlatformsTextAnswers covers the line renderer: Enter or
// "c" keeps the journaled selection, "m" asks for the chooser, an unknown
// answer re-asks, and EOF keeps the selection so piped runs keep their
// pre-#305 behavior.
func TestConfirmResumePlatformsTextAnswers(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceLineWizard(t)
	platforms := []codebox.SetupPlatform{defaultOpenAISetupPlatform(), {Kind: "mistral"}}
	wantSelection := fmt.Sprintf("Platforms selected before interruption: %s, %s.", setupPlatformDisplayName("openai-compatible"), setupPlatformDisplayName("mistral"))
	for _, tc := range []struct {
		name, input string
		want        bool
	}{
		{"empty keeps", "\n", true},
		{"c keeps", "c\n", true},
		{"continue keeps", "continue\n", true},
		{"continuer keeps", "continuer\n", true},
		{"k keeps", "k\n", true},
		{"m modifies", "m\n", false},
		{"modify modifies", "modify\n", false},
		{"modifier modifies", "modifier\n", false},
		{"unknown then modify", "x\nm\n", false},
		{"EOF keeps", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureStdout(t, func() {
				keep, err := confirmResumePlatforms(platforms, bufio.NewReader(strings.NewReader(tc.input)), t.TempDir())
				if err != nil {
					t.Fatalf("confirm: %v", err)
				}
				if keep != tc.want {
					t.Fatalf("keep = %v, want %v", keep, tc.want)
				}
			})
			if !strings.Contains(out, wantSelection) {
				t.Errorf("selection line missing %q; output:\n%s", wantSelection, out)
			}
			if tc.name == "unknown then modify" && !strings.Contains(out, "Unrecognized response.") {
				t.Errorf("unrecognized answer must re-ask; output:\n%s", out)
			}
		})
	}
}

// TestConfirmResumePlatformsPipedKeepsWithoutPrompt: a piped run cannot
// answer the resume question (its next line belongs to a key prompt), so the
// journaled selection is kept silently, exactly as before #305.
func TestConfirmResumePlatformsPipedKeepsWithoutPrompt(t *testing.T) {
	forcePipedWizard(t)
	out := captureStdout(t, func() {
		keep, err := confirmResumePlatforms([]codebox.SetupPlatform{{Kind: "mistral"}}, bufio.NewReader(strings.NewReader("mistral-key\n")), t.TempDir())
		if err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if !keep {
			t.Fatal("a piped run must keep the journaled platforms")
		}
	})
	if out != "" {
		t.Fatalf("a piped run must not print the resume prompt: %q", out)
	}
}

// TestConfirmResumePlatformsHuhDefaultsToKeep covers the interactive renderer:
// validating the select without changing it keeps the selection.
func TestConfirmResumePlatformsHuhDefaultsToKeep(t *testing.T) {
	originalHuh, originalRun := wizardHuhFn, huhRun
	origTTY := stdinIsTTYFn
	wizardHuhFn = func() bool { return true }
	stdinIsTTYFn = func() bool { return true }
	calls := 0
	huhRun = func(form *huh.Form) error {
		calls++
		if form == nil {
			t.Fatal("resume form was not built")
		}
		return nil
	}
	t.Cleanup(func() { wizardHuhFn, huhRun, stdinIsTTYFn = originalHuh, originalRun, origTTY })
	keep, err := confirmResumePlatforms([]codebox.SetupPlatform{{Kind: "mistral"}}, bufio.NewReader(strings.NewReader("")), t.TempDir())
	if err != nil || calls != 1 {
		t.Fatalf("huh resume: calls=%d err=%v", calls, err)
	}
	if !keep {
		t.Fatal("the default huh answer must keep the journaled platforms")
	}
}

// TestConfirmResumePlatformsHuhAbortCancels pins the explicit Ctrl+C
// behavior: unlike EOF, an abort cancels setup with a localized message.
func TestConfirmResumePlatformsHuhAbortCancels(t *testing.T) {
	originalHuh, originalRun := wizardHuhFn, huhRun
	origTTY := stdinIsTTYFn
	wizardHuhFn = func() bool { return true }
	stdinIsTTYFn = func() bool { return true }
	huhRun = func(*huh.Form) error { return huh.ErrUserAborted }
	t.Cleanup(func() { wizardHuhFn, huhRun, stdinIsTTYFn = originalHuh, originalRun, origTTY })

	t.Run("english default", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleEnglish)
		_, err := confirmResumePlatforms([]codebox.SetupPlatform{{Kind: "mistral"}}, bufio.NewReader(strings.NewReader("")), t.TempDir())
		if !errors.Is(err, errSetupCancelled) {
			t.Fatalf("abort must cancel setup, got %v", err)
		}
		if !strings.Contains(err.Error(), "setup cancelled") || !strings.Contains(err.Error(), "codebox setup") {
			t.Fatalf("cancellation must be English and point at the resume command: %v", err)
		}
	})

	t.Run("french", func(t *testing.T) {
		i18ntest.UseLocale(t, i18n.LocaleFrench)
		_, err := confirmResumePlatforms([]codebox.SetupPlatform{{Kind: "mistral"}}, bufio.NewReader(strings.NewReader("")), t.TempDir())
		if !errors.Is(err, errSetupCancelled) {
			t.Fatalf("abort must cancel setup, got %v", err)
		}
		if !strings.Contains(err.Error(), "setup annulé") || !strings.Contains(err.Error(), "codebox setup") {
			t.Fatalf("cancellation must be French and point at the resume command: %v", err)
		}
	})
}

// TestSetupPlatformStageResumePipedAsksMissingKeys: a piped resume after an
// interruption on the FIRST provider (OpenAI-compatible) skips the resume
// question and reads the key line exactly as before #305.
func TestSetupPlatformStageResumePipedAsksMissingKeys(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forcePipedWizard(t)
	j := resumeTestJournal([]codebox.SetupPlatform{defaultOpenAISetupPlatform()})
	store := &fakeSetupStore{}
	w := resumeTestWizard(stateDir, store)
	out := captureStdout(t, func() {
		providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("openai-key\n")), true, &j, codebox.DefaultFS, stateDir)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if len(providers) != 1 || providers[0].Kind != codebox.ProviderOpenAICompatible {
			t.Fatalf("providers = %+v", providers)
		}
	})
	if store.puts[codebox.CredentialKind("openai-compatible:api.openai.com")] != "openai-key" || len(store.puts) != 1 {
		t.Fatalf("puts = %+v", store.puts)
	}
	if strings.Contains(out, "[C]ontinue") || strings.Contains(out, "[C]ontinuer") {
		t.Errorf("a piped resume must not ask the resume question; output:\n%s", out)
	}
}

// TestSetupPlatformStageResumePipedMistral: same piped compatibility for an
// interruption on the Mistral key.
func TestSetupPlatformStageResumePipedMistral(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forcePipedWizard(t)
	j := resumeTestJournal([]codebox.SetupPlatform{{Kind: "mistral"}})
	store := &fakeSetupStore{}
	w := resumeTestWizard(stateDir, store)
	if _, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("mistral-key\n")), true, &j, codebox.DefaultFS, stateDir); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if store.puts[codebox.CredentialKind("mistral:api.mistral.ai")] != "mistral-key" {
		t.Fatalf("puts = %+v", store.puts)
	}
}

// TestSetupPlatformStageResumeModifyDeselectsMistral: interrupted on the
// Mistral key, the user modifies the selection and drops Mistral. The stored
// OpenAI-compatible key is kept and no new key is asked.
func TestSetupPlatformStageResumeModifyDeselectsMistral(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceLineWizard(t)
	j := resumeTestJournal(
		[]codebox.SetupPlatform{defaultOpenAISetupPlatform(), {Kind: "mistral"}},
		"openai-compatible:api.openai.com",
	)
	store := &fakeSetupStore{}
	w := resumeTestWizard(stateDir, store)
	out := captureStdout(t, func() {
		providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("m\n1\n")), true, &j, codebox.DefaultFS, stateDir)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if len(providers) != 1 || providers[0].Kind != codebox.ProviderOpenAICompatible {
			t.Fatalf("Mistral was not deselected: %+v", providers)
		}
	})
	if len(store.puts) != 0 {
		t.Fatalf("no new key may be stored: %+v", store.puts)
	}
	if len(j.Platforms) != 1 || j.Platforms[0].Kind != string(codebox.ProviderOpenAICompatible) {
		t.Fatalf("journal platforms = %+v", j.Platforms)
	}
	if !strings.Contains(out, "OpenAI Compatible key already saved.") {
		t.Errorf("the stored OpenAI-compatible key must be kept without re-asking; output:\n%s", out)
	}
}

// TestSetupPlatformStageResumeModifyDropsOpenAICompatible: the user drops
// OpenAI-compatible and keeps only Mistral, whose key was already stored before
// the interruption; no key is re-asked.
func TestSetupPlatformStageResumeModifyDropsOpenAICompatible(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceLineWizard(t)
	j := resumeTestJournal(
		[]codebox.SetupPlatform{defaultOpenAISetupPlatform(), {Kind: "mistral"}},
		string(codebox.CredentialMistral),
	)
	store := &fakeSetupStore{}
	w := resumeTestWizard(stateDir, store)
	providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("m\n2\n")), true, &j, codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if len(providers) != 1 || providers[0].Kind != codebox.ProviderMistral {
		t.Fatalf("providers = %+v", providers)
	}
	if len(store.puts) != 0 {
		t.Fatalf("no new key may be stored: %+v", store.puts)
	}
	if !codebox.ContainsCredentialKind(j.CredentialKinds, string(codebox.CredentialMistral)) {
		t.Fatalf("the stored Mistral key must stay journaled: %+v", j.CredentialKinds)
	}
}

// TestSetupPlatformStageResumeOpenAICompatible covers interruption on the
// OpenAI-compatible key: a piped resume asks that key as before #305, and the
// interactive "modify" answer can drop the platform without editing the
// journal by hand.
func TestSetupPlatformStageResumeOpenAICompatible(t *testing.T) {
	openAI := codebox.SetupPlatform{Kind: "openai-compatible", Name: "Scaleway", BaseURL: "https://api.scaleway.ai/v1"}
	t.Run("piped asks the missing key", func(t *testing.T) {
		stateDir, _ := setupTestEnv(t)
		forcePipedWizard(t)
		j := resumeTestJournal([]codebox.SetupPlatform{openAI})
		store := &fakeSetupStore{}
		w := resumeTestWizard(stateDir, store)
		if _, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("scaleway-key\n")), true, &j, codebox.DefaultFS, stateDir); err != nil {
			t.Fatalf("stage: %v", err)
		}
		if store.puts[codebox.CredentialKind("openai-compatible:api.scaleway.ai")] != "scaleway-key" {
			t.Fatalf("puts = %+v", store.puts)
		}
	})
	t.Run("modify drops the platform", func(t *testing.T) {
		stateDir, _ := setupTestEnv(t)
		forceLineWizard(t)
		j := resumeTestJournal(
			[]codebox.SetupPlatform{openAI, {Kind: "mistral"}},
			"mistral:api.mistral.ai",
		)
		store := &fakeSetupStore{}
		w := resumeTestWizard(stateDir, store)
		providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("m\n2\n")), true, &j, codebox.DefaultFS, stateDir)
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if len(providers) != 1 || providers[0].Kind != codebox.ProviderMistral {
			t.Fatalf("providers = %+v", providers)
		}
		if len(store.puts) != 0 {
			t.Fatalf("no new key may be stored: %+v", store.puts)
		}
	})
}

// TestSetupPlatformStageResumeHuhModifyDeselectsProvider drives the real
// interactive chooser with keyboard input: each provider can be removed after
// "Modifier", while the retained provider's stored key is not re-asked (#305).
func TestSetupPlatformStageResumeHuhModifyDeselectsProvider(t *testing.T) {
	openAI := defaultOpenAISetupPlatform()
	local := codebox.SetupPlatform{Kind: "local", Name: "Ollama", BaseURL: "http://localhost:11434/v1"}
	for _, tc := range []struct {
		name      string
		platforms []codebox.SetupPlatform
		stored    codebox.CredentialKind
		moves     int
		want      codebox.ProviderKind
	}{
		{name: "drop OpenAI-compatible", platforms: []codebox.SetupPlatform{openAI, {Kind: "mistral"}}, stored: "mistral:api.mistral.ai", moves: 0, want: codebox.ProviderMistral},
		{name: "drop Mistral", platforms: []codebox.SetupPlatform{openAI, {Kind: "mistral"}}, stored: "openai-compatible:api.openai.com", moves: 1, want: codebox.ProviderOpenAICompatible},
		{name: "drop Local", platforms: []codebox.SetupPlatform{openAI, local}, stored: "openai-compatible:api.openai.com", moves: 2, want: codebox.ProviderOpenAICompatible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, _ := setupTestEnv(t)
			originalHuh, originalRun := wizardHuhFn, huhRun
			origResume := setupResumePlatformsFn
			wizardHuhFn = func() bool { return true }
			setupResumePlatformsFn = func(_ []codebox.SetupPlatform, _ *bufio.Reader, _ string) (bool, error) {
				return false, nil // the user picked "Modifier la sélection"
			}
			huhRun = func(form *huh.Form) error {
				form.Init()
				_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
				for range tc.moves {
					_, _ = form.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
				}
				_, _ = form.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace, Text: " "}))
				return nil
			}
			t.Cleanup(func() {
				wizardHuhFn, huhRun, setupResumePlatformsFn = originalHuh, originalRun, origResume
			})
			j := resumeTestJournal(tc.platforms, string(tc.stored))
			store := &fakeSetupStore{}
			w := resumeTestWizard(stateDir, store)
			providers, err := setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("")), true, &j, codebox.DefaultFS, stateDir)
			if err != nil {
				t.Fatalf("stage: %v", err)
			}
			if len(providers) != 1 || providers[0].Kind != tc.want {
				t.Fatalf("providers = %+v, want only %s", providers, tc.want)
			}
			if len(store.puts) != 0 {
				t.Fatalf("the retained stored key must not be re-asked: %+v", store.puts)
			}
		})
	}
}

// TestSetupWizardResumeNeverRestoresWithdrawnStatsConsent pins criterion 4 of
// #305 at the full-wizard level: consent withdrawn with `stats off` after the
// interruption must stay withdrawn even when the journal still carries the
// stale "yes" from the interrupted run.
func TestSetupWizardResumeNeverRestoresWithdrawnStatsConsent(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceNonTTY(t)
	origHuh := wizardHuhFn
	wizardHuhFn = func() bool { return false }
	t.Cleanup(func() { wizardHuhFn = origHuh })
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	// Durable state after `codebox stats off`: consent asked, answer no.
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		SchemaVersion: 1, StatsEnabled: false, StatsConsentAsked: true,
	}); err != nil {
		t.Fatal(err)
	}
	j, err := codebox.ReadSetupJournal(codebox.DefaultFS, stateDir)
	if err != nil {
		t.Fatal(err)
	}
	j.Stage = codebox.StageCredential
	j.Platforms = []codebox.SetupPlatform{defaultOpenAISetupPlatform()}
	j.CredentialKinds = []string{"openai-compatible:api.openai.com"}
	// Stale on purpose: the interrupted run had answered yes, and this
	// journal was never re-synchronized. The withdrawal must still win.
	j.StatsConsentAsked = true
	j.StatsEnabled = true
	j.SkipGitHub = true
	j.GitName, j.GitEmail = "Test User", "test@example.test"
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader("\na\n")),
		func(context.Context, string) error { return nil },
		func(context.Context) error { return nil },
		func(string) string { return "" })
	if code != 0 || err != nil {
		t.Fatalf("resume run: code=%d err=%v", code, err)
	}
	enabled, asked := codebox.ReadStatsConsent(codebox.DefaultFS, settingsPath)
	if !asked || enabled {
		t.Fatalf("withdrawn consent must stay withdrawn: enabled=%v asked=%v", enabled, asked)
	}
}

// TestProviderKeyStagePresentsIncompatibleURLMessage pins the message the
// user actually sees for a 404 on /models (#309): a French URL-compatibility
// explanation and the URL re-prompt, never "check your connection".
func TestProviderKeyStagePresentsIncompatibleURLMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	stateDir, _ := setupTestEnv(t)
	forcePipedWizard(t)
	provider := codebox.InferenceProvider{
		Kind: codebox.ProviderOpenAICompatible, Name: "Test", BaseURL: server.URL,
		CatalogueURL: server.URL + "/models", CredentialKind: codebox.CredentialOpenAICompatible,
		APIKeyEnv: codebox.OpenAICompatibleAPIKeyEnv, Host: "api.example.com",
	}
	store := &fakeSetupStore{}
	w := codebox.SetupWizard{
		FS: codebox.DefaultFS, StateDir: stateDir,
		Store: func(context.Context) (codebox.SetupStore, error) { return store, nil },
		// ValidateProvider is nil on purpose: the real HTTP probe runs
		// against the local 404 server.
	}
	var err error
	out := captureStdout(t, func() {
		// After the incompatibility message, the wizard offers to correct
		// the URL; EOF there cancels without storing anything.
		_, _, err = providerKeyStage(context.Background(), w, bufio.NewReader(strings.NewReader("typed-key\n")), provider, true, stateDir)
	})
	if !errors.Is(err, errSetupCancelled) {
		t.Fatalf("the URL correction prompt must follow the message; err = %v", err)
	}
	if !strings.Contains(out, "is not an OpenAI-compatible model catalogue") || !strings.Contains(out, "Check the base URL") {
		t.Errorf("the URL-compatibility message is missing; output:\n%s", out)
	}
	if !strings.Contains(out, "Platform name") {
		t.Errorf("the URL correction prompt must be offered; output:\n%s", out)
	}
	if strings.Contains(out, "Check your connection") {
		t.Errorf("a 404 must not read as a connection problem; output:\n%s", out)
	}
	if len(store.puts) != 0 {
		t.Fatalf("nothing may be stored: %+v", store.puts)
	}
}

// TestSetupWizardResumeDroppingOpenAICompatibleRepairsModels covers the full
// text-rendered resume: after OpenAI-compatible is removed, its old model
// defaults cannot be persisted with a Mistral-only provider set (#305).
func TestSetupWizardResumeDroppingOpenAICompatibleRepairsModels(t *testing.T) {
	stateDir, _ := setupTestEnv(t)
	forceLineWizard(t)
	previousPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return false }
	t.Cleanup(func() { setupCredentialPresentFn = previousPresent })
	j := resumeTestJournal(
		[]codebox.SetupPlatform{defaultOpenAISetupPlatform(), {Kind: "mistral"}},
		string(codebox.CredentialMistral),
	)
	j.SkipGitHub = true
	j.GitName, j.GitEmail = "Test User", "test@example.test"
	if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
		t.Fatal(err)
	}
	// Modify the platforms, keep Mistral only, press Enter on the now-empty
	// model state, then try a bare ID and an explicit OpenAI-compatible
	// reference before providing a provider-valid model and applying.
	input := "m\n2\n\nmistral-large-latest\nopenai-compatible/Qwen3-Coder-30B-A3B-Instruct\nmistral/mistral-large-latest\na\n"
	out := captureStdout(t, func() {
		code, err := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
			nil, func(context.Context) error { return nil }, func(string) string { return "" })
		if code != 0 || err != nil {
			t.Fatalf("resume run: code=%d err=%v", code, err)
		}
	})
	if got := strings.Count(out, "No valid model is currently selected"); got != 3 {
		t.Fatalf("the empty state and both provider-invalid answers must require another answer (got %d):\n%s", got, out)
	}
	settingsPath, err := codebox.UserSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	settings, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if settings.DefaultModel != "mistral/mistral-large-latest" {
		t.Fatalf("default model = %q", settings.DefaultModel)
	}
	if len(settings.Models) != 1 || settings.Models[0] != "mistral/mistral-large-latest" {
		t.Fatalf("models = %v", settings.Models)
	}
	if len(settings.Providers) != 1 || settings.Providers[0].Kind != codebox.ProviderMistral {
		t.Fatalf("providers = %+v", settings.Providers)
	}
}

func TestSetupPlatformStagePreservesMultiInstanceIDsAndConfig(t *testing.T) {
	stateDir, settingsPath := setupTestEnv(t)
	forceLineWizard(t)
	if err := codebox.WriteUserSettings(codebox.DefaultFS, settingsPath, codebox.UserSettings{
		Providers: []codebox.ProviderSettings{
			{
				ID:            "openai-compatible",
				Kind:          codebox.ProviderOpenAICompatible,
				Name:          "HostA",
				BaseURL:       "https://host-a.example/v1",
				CredentialRef: "openai-compatible:host-a.example",
				Config:        json.RawMessage(`{"protocol":"openai-completions"}`),
			},
			{
				ID:            "openrouter",
				Kind:          codebox.ProviderOpenAICompatible,
				Name:          "OpenRouter",
				BaseURL:       "https://openrouter.ai/api/v1",
				CredentialRef: "openai-compatible:openrouter.ai",
				Config:        json.RawMessage(`{"protocol":"openai-responses"}`),
			},
		},
		Models:       []string{"openai-compatible/gpt-4.1", "openrouter/anthropic/claude-sonnet"},
		DefaultModel: "openrouter/anthropic/claude-sonnet",
	}); err != nil {
		t.Fatalf("WriteUserSettings: %v", err)
	}

	previousPresent := setupCredentialPresentFn
	setupCredentialPresentFn = func(_ context.Context, kind codebox.CredentialKind) bool {
		return kind == "openai-compatible:host-a.example" || kind == "openai-compatible:openrouter.ai"
	}
	t.Cleanup(func() { setupCredentialPresentFn = previousPresent })

	j := codebox.SetupJournal{SchemaVersion: 1, Stage: codebox.StageCredential}
	w := codebox.SetupWizard{FS: codebox.DefaultFS, StateDir: stateDir}
	var providers []codebox.InferenceProvider
	var err error
	captureStdout(t, func() {
		providers, err = setupPlatformStage(context.Background(), w, bufio.NewReader(strings.NewReader("\n")), false, &j, codebox.DefaultFS, stateDir)
	})
	if err != nil {
		t.Fatalf("setupPlatformStage: %v", err)
	}
	if len(providers) != 2 {
		t.Fatalf("setupPlatformStage returned %d providers, want 2: %+v", len(providers), providers)
	}
	if providers[0].InstanceID() != "openai-compatible" || providers[1].InstanceID() != "openrouter" {
		t.Fatalf("setupPlatformStage lost provider instance IDs: [%q, %q]", providers[0].InstanceID(), providers[1].InstanceID())
	}
	var cfg map[string]any
	if err := json.Unmarshal(providers[1].Config, &cfg); err != nil || cfg["protocol"] != "openai-responses" {
		t.Fatalf("setupPlatformStage dropped openrouter Config: %q (err=%v)", string(providers[1].Config), err)
	}

	if err := w.SaveSettings("", nil, false, providers, false, false); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	saved, err := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
	if err != nil {
		t.Fatalf("ReadUserSettings: %v", err)
	}
	if len(saved.Providers) != 2 || saved.Providers[0].ID != "openai-compatible" || saved.Providers[1].ID != "openrouter" {
		t.Fatalf("saved providers lost multi-instance IDs: %+v", saved.Providers)
	}
	var savedCfg map[string]any
	if err := json.Unmarshal(saved.Providers[1].Config, &savedCfg); err != nil || savedCfg["protocol"] != "openai-responses" {
		t.Fatalf("saved openrouter lost plugin Config: %q (err=%v)", string(saved.Providers[1].Config), err)
	}
}

func TestSetupModelPickerAndFirstRunPreserveProviderInstanceIDs(t *testing.T) {
	setupTestEnv(t)

	openRouter, err := codebox.ResolveProvider(codebox.ProviderSettings{
		ID:            "openrouter",
		Kind:          codebox.ProviderOpenAICompatible,
		Name:          "OpenRouter",
		BaseURL:       "https://openrouter.ai/api/v1",
		CredentialRef: "openai-compatible:openrouter.ai",
	})
	if err != nil {
		t.Fatal(err)
	}
	defaultProv, err := codebox.ResolveProvider(codebox.DefaultProviderSettings()[0])
	if err != nil {
		t.Fatal(err)
	}

	origCat := setupProviderCatalogueFn
	origOpenAICat := setupModelCatalogueFn
	origPicker := setupModelPickerRun
	t.Cleanup(func() {
		setupProviderCatalogueFn = origCat
		setupModelCatalogueFn = origOpenAICat
		setupModelPickerRun = origPicker
	})
	setupModelCatalogueFn = func() (codebox.Catalogue, bool, error) {
		return codebox.Catalogue{
			Models: []codebox.CatalogueModel{{ID: "gpt-4.1", Type: "text-generation"}},
		}, true, nil
	}
	setupProviderCatalogueFn = func(p codebox.InferenceProvider) ([]codebox.CatalogueModel, error) {
		if p.InstanceID() == "openrouter" {
			return []codebox.CatalogueModel{
				{ID: "anthropic/claude-sonnet", Type: "text-generation"},
				{ID: "openai/gpt-4.1", Type: "text-generation"},
			}, nil
		}
		return nil, errors.New("unexpected provider catalogue call")
	}
	setupModelPickerRun = func(initial setupModelPicker) (setupModelPicker, error) {
		initial.done = true
		return initial, nil
	}

	// 1. Custom-only instance: fresh pick persists openrouter/<model> for both list and default.
	models, defModel, answered, err := promptSetupModels([]codebox.InferenceProvider{openRouter}, nil, "")
	if err != nil || !answered {
		t.Fatalf("promptSetupModels(openrouter only): answered=%v err=%v", answered, err)
	}
	if len(models) != 1 || models[0] != "openrouter/anthropic/claude-sonnet" {
		t.Fatalf("promptSetupModels(openrouter only) models = %v, want [openrouter/anthropic/claude-sonnet]", models)
	}
	if defModel != "openrouter/anthropic/claude-sonnet" {
		t.Fatalf("promptSetupModels(openrouter only) default = %q, want openrouter/anthropic/claude-sonnet", defModel)
	}

	// 2. Both default + custom instance: saved selections match strictly by instance ID
	// and never leak openrouter models into openai-compatible or overwrite the openrouter prefix.
	savedModels := []string{"openai-compatible/gpt-4.1", "openrouter/openai/gpt-4.1"}
	models, defModel, answered, err = promptSetupModels(
		[]codebox.InferenceProvider{defaultProv, openRouter},
		savedModels,
		"openrouter/openai/gpt-4.1",
	)
	if err != nil || !answered {
		t.Fatalf("promptSetupModels(mixed): answered=%v err=%v", answered, err)
	}
	wantModels := []string{"openai-compatible/gpt-4.1", "openrouter/openai/gpt-4.1"}
	if len(models) != len(wantModels) || models[0] != wantModels[0] || models[1] != wantModels[1] {
		t.Fatalf("promptSetupModels(mixed) models = %v, want %v", models, wantModels)
	}
	if defModel != "openrouter/openai/gpt-4.1" {
		t.Fatalf("promptSetupModels(mixed) default = %q, want openrouter/openai/gpt-4.1", defModel)
	}

	// 3. firstRunDefaultModel for custom-only provider resolves openrouter/<model>.
	gotDefault, err := firstRunDefaultModel(t.TempDir(), []codebox.InferenceProvider{openRouter})
	if err != nil || gotDefault != "openrouter/anthropic/claude-sonnet" {
		t.Fatalf("firstRunDefaultModel(openrouter) = (%q, %v), want (openrouter/anthropic/claude-sonnet, nil)", gotDefault, err)
	}

	// 4. providersHaveSavedModels requires each configured instance to have its own saved model.
	if providersHaveSavedModels([]codebox.InferenceProvider{defaultProv, openRouter}, []string{"openai-compatible/gpt-4.1"}) {
		t.Fatal("providersHaveSavedModels falsely accepted default openai-compatible model as satisfying custom openrouter instance")
	}
	if !providersHaveSavedModels([]codebox.InferenceProvider{defaultProv, openRouter}, savedModels) {
		t.Fatal("providersHaveSavedModels rejected valid multi-instance saved models")
	}
}

func TestSetupLineModePreservesCustomInstanceModelDefault(t *testing.T) {
	defaultProv, err := codebox.ResolveProvider(codebox.ProviderSettings{
		ID:      "openai-compatible",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    codebox.DefaultOpenAICompatibleName,
		BaseURL: codebox.DefaultOpenAICompatibleBaseURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	openRouter, err := codebox.ResolveProvider(codebox.ProviderSettings{
		ID:      "openrouter",
		Kind:    codebox.ProviderOpenAICompatible,
		Name:    "OpenRouter",
		BaseURL: "https://openrouter.ai/api/v1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. reconcileSetupModelsForProviders with both default openai-compatible and
	// custom openrouter must keep openrouter/<model> without adding openai-compatible/.
	models, def := reconcileSetupModelsForProviders(
		[]codebox.InferenceProvider{defaultProv, openRouter},
		[]string{"openrouter/gpt-4.1"},
		"",
	)
	if len(models) != 1 || models[0] != "openrouter/gpt-4.1" || def != "openrouter/gpt-4.1" {
		t.Fatalf("reconcileSetupModelsForProviders(mixed, openrouter/gpt-4.1) = (%v, %q), want ([openrouter/gpt-4.1], openrouter/gpt-4.1)", models, def)
	}

	// 2. Full line-mode setupWizardRun with custom openrouter instance preserves
	// openrouter/gpt-4.1 as both saved model and default model.
	for _, tc := range []struct {
		name      string
		platforms []codebox.SetupPlatform
	}{
		{
			name: "custom-only openrouter",
			platforms: []codebox.SetupPlatform{
				{
					ID:            "openrouter",
					Kind:          string(codebox.ProviderOpenAICompatible),
					Name:          "OpenRouter",
					BaseURL:       "https://openrouter.ai/api/v1",
					CredentialRef: "openai-compatible:openrouter.ai",
				},
			},
		},
		{
			name: "mixed default and openrouter",
			platforms: []codebox.SetupPlatform{
				defaultOpenAISetupPlatform(),
				{
					ID:            "openrouter",
					Kind:          string(codebox.ProviderOpenAICompatible),
					Name:          "OpenRouter",
					BaseURL:       "https://openrouter.ai/api/v1",
					CredentialRef: "openai-compatible:openrouter.ai",
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir, settingsPath := setupTestEnv(t)
			forceLineWizard(t)
			previousPresent := setupCredentialPresentFn
			setupCredentialPresentFn = func(context.Context, codebox.CredentialKind) bool { return true }
			t.Cleanup(func() { setupCredentialPresentFn = previousPresent })

			j := resumeTestJournal(tc.platforms, "openai-compatible:openrouter.ai")
			j.CredentialKinds = []string{string(codebox.CredentialOpenAICompatible), "openai-compatible:openrouter.ai"}
			j.SkipGitHub = true
			j.GitName, j.GitEmail = "Test User", "test@example.test"
			j.Models = nil
			j.DefaultModel = ""
			j.ModelChosen = false
			if err := codebox.WriteSetupJournal(codebox.DefaultFS, stateDir, j); err != nil {
				t.Fatal(err)
			}

			var validated []string
			// Keep platforms (Enter), enter openrouter/gpt-4.1, apply (a).
			input := "\nopenrouter/gpt-4.1\na\n"
			code, runErr := setupWizardRun(true, bufio.NewReader(strings.NewReader(input)),
				nil, func(context.Context) error { return nil }, func(ref string) string {
					validated = append(validated, ref)
					return ""
				})
			if code != 0 || runErr != nil {
				t.Fatalf("setupWizardRun: code=%d err=%v", code, runErr)
			}
			settings, readErr := codebox.ReadUserSettings(codebox.DefaultFS, settingsPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(settings.Models) != 1 || settings.Models[0] != "openrouter/gpt-4.1" {
				t.Fatalf("settings.Models = %v, want [openrouter/gpt-4.1]", settings.Models)
			}
			if settings.DefaultModel != "openrouter/gpt-4.1" {
				t.Fatalf("settings.DefaultModel = %q, want openrouter/gpt-4.1", settings.DefaultModel)
			}
			if len(validated) != 1 || validated[0] != "openrouter/gpt-4.1" {
				t.Fatalf("catalogue validated refs = %v, want [openrouter/gpt-4.1]", validated)
			}
		})
	}
}
