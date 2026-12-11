package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"golang.org/x/text/language"
)

// TestSharedThemeRendersExplicitCheckboxes pins #445: multi-selects must
// read as checkboxes ([ ]/[x]), not the stock •/✓ bullets that testers
// mistook for a plain list. The assertion runs on the rendered form view —
// the pixels the user sees — through the same huhRun theme wiring
// production uses.
func TestSharedThemeRendersExplicitCheckboxes(t *testing.T) {
	selected := []string{}
	field := newProjectMCPsMultiSelect(
		[]huh.Option[string]{huh.NewOption("data.gouv.fr", "data-gouv"), huh.NewOption("chrome-devtools", "chrome-devtools")},
		&selected, "MCP (optional)")
	form := huh.NewForm(huh.NewGroup(field)).WithTheme(codeboxTheme{}).WithKeyMap(codeboxKeyMap())
	form.Init()
	_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	view := ansi.Strip(form.View())
	if !strings.Contains(view, "[ ] data.gouv.fr") {
		t.Fatalf("unselected option must render as an empty checkbox:\n%s", view)
	}
	// Option lines only: the help bar legitimately uses • as a separator.
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "data.gouv.fr") || strings.Contains(line, "chrome-devtools") {
			if strings.Contains(line, "•") || strings.Contains(line, "✓") {
				t.Fatalf("stock bullet markers must be gone from option lines:\n%s", line)
			}
		}
	}
	_, _ = form.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeySpace, Text: " "}))
	view = ansi.Strip(form.View())
	if !strings.Contains(view, "[x] data.gouv.fr") {
		t.Fatalf("toggled option must render as a checked checkbox:\n%s", view)
	}
	if !strings.Contains(view, "[ ] chrome-devtools") {
		t.Fatalf("untoggled option must stay an empty checkbox:\n%s", view)
	}
}

// TestSharedKeyMapHelpLocalized pins #445 with EN default and FR parity: the
// help bar must speak the active UI locale on every field type the wizard uses,
// and single-selects must not offer the filter shortcut (short lists). It
// asserts on the rendered footer, not on the keymap object, so a field that
// ignores the keymap would fail here.
func TestSharedKeyMapHelpLocalized(t *testing.T) {
	type fieldCase struct {
		name    string
		field   func() huh.Field
		want    []string
		notWant []string
	}
	locales := []struct {
		name  string
		tag   language.Tag
		cases []fieldCase
	}{
		{
			name: "en",
			tag:  i18n.LocaleEnglish,
			cases: []fieldCase{
				{
					name: "select",
					field: func() huh.Field {
						value := "a"
						return huh.NewSelect[string]().Title("Agent").
							Options(huh.NewOption("OpenCode", "a"), huh.NewOption("Pi", "b")).Value(&value)
					},
					want:    []string{"up", "down", "continue"},
					notWant: []string{"filter", "filtrer", "continuer"},
				},
				{
					name: "multiselect",
					field: func() huh.Field {
						value := []string{}
						return huh.NewMultiSelect[string]().Title("MCP").
							Options(huh.NewOption("data.gouv.fr", "data-gouv")).Value(&value)
					},
					want:    []string{"toggle", "filter", "continue"},
					notWant: []string{"cocher", "filtrer", "continuer"},
				},
				{
					name: "input",
					field: func() huh.Field {
						value := ""
						return huh.NewInput().Title("API key").Value(&value)
					},
					want:    []string{"continue"},
					notWant: []string{"submit", "next", "continuer"},
				},
				{
					name: "confirm",
					field: func() huh.Field {
						value := true
						return huh.NewConfirm().Title("Continue?").
							Affirmative(ui18n.T("huh.confirm.yes")).
							Negative(ui18n.T("huh.confirm.no")).
							Value(&value)
					},
					want:    []string{"choose", "y Yes", "n No"},
					notWant: []string{"toggle", "y Oui", "n Non"},
				},
			},
		},
		{
			name: "fr",
			tag:  i18n.LocaleFrench,
			cases: []fieldCase{
				{
					name: "select",
					field: func() huh.Field {
						value := "a"
						return huh.NewSelect[string]().Title("Agent").
							Options(huh.NewOption("OpenCode", "a"), huh.NewOption("Pi", "b")).Value(&value)
					},
					want:    []string{"haut", "bas", "continuer"},
					notWant: []string{"filtrer", "filter"},
				},
				{
					name: "multiselect",
					field: func() huh.Field {
						value := []string{}
						return huh.NewMultiSelect[string]().Title("MCP").
							Options(huh.NewOption("data.gouv.fr", "data-gouv")).Value(&value)
					},
					want:    []string{"cocher", "filtrer", "continuer"},
					notWant: []string{"toggle", "select all"},
				},
				{
					name: "input",
					field: func() huh.Field {
						value := ""
						return huh.NewInput().Title("Clé API").Value(&value)
					},
					want:    []string{"continuer"},
					notWant: []string{"submit", "next"},
				},
				{
					name: "confirm",
					field: func() huh.Field {
						value := true
						return huh.NewConfirm().Title("Continuer ?").
							Affirmative(ui18n.T("huh.confirm.yes")).
							Negative(ui18n.T("huh.confirm.no")).
							Value(&value)
					},
					want:    []string{"choisir", "y Oui", "n Non"},
					notWant: []string{"toggle", "y Yes"},
				},
			},
		},
	}
	for _, loc := range locales {
		t.Run(loc.name, func(t *testing.T) {
			i18ntest.UseLocale(t, loc.tag)
			for _, tc := range loc.cases {
				t.Run(tc.name, func(t *testing.T) {
					form := huh.NewForm(huh.NewGroup(tc.field())).WithTheme(codeboxTheme{}).WithKeyMap(codeboxKeyMap())
					form.Init()
					_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
					view := ansi.Strip(form.View())
					for _, want := range tc.want {
						if !strings.Contains(view, want) {
							t.Errorf("help bar must contain %q:\n%s", want, view)
						}
					}
					// The help bar is the last non-empty line of the view; scope the
					// negative assertions to it so option labels cannot
					// false-positive against help wording.
					lines := strings.Split(strings.TrimSpace(view), "\n")
					helpBar := lines[len(lines)-1]
					for _, notWant := range tc.notWant {
						if strings.Contains(helpBar, notWant) {
							t.Errorf("help bar must not contain %q:\n%s", notWant, helpBar)
						}
					}
				})
			}
		})
	}
}

func TestHuhConfirmLocalizedLabels(t *testing.T) {
	cases := []struct {
		name    string
		tag     language.Tag
		wantYes string
		wantNo  string
	}{
		{name: "en", tag: i18n.LocaleEnglish, wantYes: "Yes", wantNo: "No"},
		{name: "fr", tag: i18n.LocaleFrench, wantYes: "Oui", wantNo: "Non"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			i18ntest.UseLocale(t, tc.tag)
			origRun := huhRun
			t.Cleanup(func() { huhRun = origRun })
			var rendered string
			huhRun = func(form *huh.Form) error {
				form = form.WithTheme(codeboxTheme{}).WithKeyMap(codeboxKeyMap())
				form.Init()
				_, _ = form.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
				rendered = ansi.Strip(form.View())
				return nil
			}
			got, err := huhConfirm("Proceed?", "Detail", true)
			if err != nil || !got {
				t.Fatalf("huhConfirm = (%v, %v), want (true, nil)", got, err)
			}
			if !strings.Contains(rendered, tc.wantYes) || !strings.Contains(rendered, tc.wantNo) {
				t.Fatalf("huhConfirm view missing %q/%q:\n%s", tc.wantYes, tc.wantNo, rendered)
			}
		})
	}
}

func TestInitMCPStepTitleLocalized(t *testing.T) {
	cases := []struct {
		name         string
		tag          language.Tag
		wantLegacy   string
		wantCombined string
	}{
		{name: "en", tag: i18n.LocaleEnglish, wantLegacy: "[4/5] MCP (optional)", wantCombined: "[6/6] MCP (optional)"},
		{name: "fr", tag: i18n.LocaleFrench, wantLegacy: "[4/5] MCP (facultatif)", wantCombined: "[6/6] MCP (facultatif)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			i18ntest.UseLocale(t, tc.tag)
			if got := initMCPStepTitle(initOptions{}); got != tc.wantLegacy {
				t.Errorf("legacy initMCPStepTitle = %q, want %q", got, tc.wantLegacy)
			}
			if got := initMCPStepTitle(initOptions{Combined: true}); got != tc.wantCombined {
				t.Errorf("combined initMCPStepTitle = %q, want %q", got, tc.wantCombined)
			}
		})
	}
}

// TestHuhRunAppliesSharedDesign pins the wiring itself: the production
// huhRun must attach the theme and key map to any form it is given, even
// one built by a caller that knows nothing about the design. It runs the
// real huhRun in accessible mode (no TTY needed) and asserts the design is
// observable in the output: the checked option carries the theme's green
// and the shared checkbox styling path, not the stock theme.
func TestHuhRunAppliesSharedDesign(t *testing.T) {
	var out strings.Builder
	value := []string{"data-gouv"}
	form := huh.NewForm(huh.NewGroup(huh.NewMultiSelect[string]().
		Title("MCP").Options(huh.NewOption("data.gouv.fr", "data-gouv")).Value(&value))).
		WithAccessible(true).WithInput(strings.NewReader("0\n")).WithOutput(&out)
	if err := huhRun(form); err != nil {
		t.Fatalf("huhRun: %v", err)
	}
	view := out.String()
	if !strings.Contains(view, "data.gouv.fr") {
		t.Fatalf("accessible run lost the option:\n%s", view)
	}
	// The shared theme colours the selected option DSFR green (#00A95F);
	// the stock Charm theme uses #02BA84/#02BF87. The ANSI sequence is the
	// observable proof that huhRun attached codeboxTheme, not the default.
	if !strings.Contains(view, "38;2;0;169;95") {
		t.Fatalf("huhRun must apply the shared theme (DSFR green on the selected option):\n%q", view)
	}
}
