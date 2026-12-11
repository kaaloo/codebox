package i18n_test

import (
	"sync"
	"testing"
	"testing/fstest"

	"github.com/etalab-ia/codebox/packages/i18n"
	"golang.org/x/text/language"
)

func sampleFS() fstest.MapFS {
	return fstest.MapFS{
		"locales/active.en.toml": {
			Data: []byte(`
"meta.display_name" = "Mistral AI"
"meta.description" = "Hosted Mistral AI API ({{.Host}})"
"only.english" = "English fallback text"

["transfer.files"]
one = "{{.Count}} file"
other = "{{.Count}} files"

["transfer.summary"]
one = "{{.Count}} file ({{.Size}})"
other = "{{.Count}} files ({{.Size}})"
`),
		},
		"locales/active.fr.toml": {
			Data: []byte(`
"meta.display_name" = "Mistral AI"
"meta.description" = "API hébergée Mistral AI ({{.Host}})"

["transfer.files"]
one = "{{.Count}} fichier"
other = "{{.Count}} fichiers"

["transfer.summary"]
one = "{{.Count}} fichier ({{.Size}})"
other = "{{.Count}} fichiers ({{.Size}})"
`),
		},
	}
}

func TestCatalogRenderingAndCLDRPlurals(t *testing.T) {
	t.Parallel()

	cat, err := i18n.NewCatalog(sampleFS())
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}

	en := cat.For(language.English)
	fr := cat.For(language.French)

	if got := en.T("meta.display_name"); got != "Mistral AI" {
		t.Errorf("en.T(meta.display_name) = %q, want %q", got, "Mistral AI")
	}
	if got := en.Tf("meta.description", map[string]any{"Host": "api.mistral.ai"}); got != "Hosted Mistral AI API (api.mistral.ai)" {
		t.Errorf("en.Tf(meta.description) = %q", got)
	}
	if got := fr.Tf("meta.description", map[string]any{"Host": "api.mistral.ai"}); got != "API hébergée Mistral AI (api.mistral.ai)" {
		t.Errorf("fr.Tf(meta.description) = %q", got)
	}

	// Verify CLDR plural distinction between EN (0 is plural) and FR (0 is singular).
	enPlurals := []struct {
		count int
		want  string
	}{
		{0, "0 files"},
		{1, "1 file"},
		{2, "2 files"},
	}
	for _, tc := range enPlurals {
		if got := en.Tp("transfer.files", tc.count, nil); got != tc.want {
			t.Errorf("en.Tp(transfer.files, %d) = %q, want %q", tc.count, got, tc.want)
		}
	}

	frPlurals := []struct {
		count int
		want  string
	}{
		{0, "0 fichier"},
		{1, "1 fichier"},
		{2, "2 fichiers"},
	}
	for _, tc := range frPlurals {
		if got := fr.Tp("transfer.files", tc.count, nil); got != tc.want {
			t.Errorf("fr.Tp(transfer.files, %d) = %q, want %q", tc.count, got, tc.want)
		}
	}

	// Verify Tp merges extra template data without mutating caller's map.
	extra := map[string]any{"Size": "4 KiB"}
	if got := fr.Tp("transfer.summary", 1, extra); got != "1 fichier (4 KiB)" {
		t.Errorf("fr.Tp(transfer.summary, 1) = %q", got)
	}
	if _, mutated := extra["Count"]; mutated {
		t.Error("Tp mutated caller's TemplateData map")
	}

	// Verify French falls back to English when a key is missing in active.fr.toml.
	if got := fr.T("only.english"); got != "English fallback text" {
		t.Errorf("fr fallback T(only.english) = %q, want English fallback", got)
	}

	// Verify missing key returns the ID safely without panicking.
	if got := en.T("missing.key"); got != "missing.key" {
		t.Errorf("missing key returned %q, want %q", got, "missing.key")
	}
	if _, err := en.TryLocalize("missing.key", nil, nil); err == nil {
		t.Error("TryLocalize(missing.key) = nil error, want error")
	}
}

func TestCatalogFollowsActiveLocale(t *testing.T) {
	cat := i18n.MustLoad(sampleFS())
	prev := i18n.SetLocale(language.English)
	t.Cleanup(func() { i18n.SetLocale(prev) })

	if got := cat.Tp("transfer.files", 0, nil); got != "0 files" {
		t.Fatalf("active EN Tp(0) = %q, want %q", got, "0 files")
	}
	i18n.SetLocale(language.French)
	if got := cat.Tp("transfer.files", 0, nil); got != "0 fichier" {
		t.Fatalf("active FR Tp(0) = %q, want %q", got, "0 fichier")
	}
}

func TestCatalogConcurrentLocalize(t *testing.T) {
	t.Parallel()

	cat := i18n.MustLoad(sampleFS())
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 100 {
				gotEN := cat.For(language.English).Tp("transfer.files", i%3, nil)
				gotFR := cat.For(language.French).Tf("meta.description", map[string]any{"Host": "api.mistral.ai"})
				if gotEN == "" || gotFR == "" {
					t.Errorf("empty concurrent render: %q / %q", gotEN, gotFR)
				}
			}
		}()
	}
	wg.Wait()
}

func TestNewCatalogErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		fsys fstest.MapFS
	}{
		{"empty filesystem", fstest.MapFS{}},
		{
			"missing english default",
			fstest.MapFS{
				"locales/active.fr.toml": {Data: []byte(`"hello" = "Bonjour"`)},
			},
		},
		{
			"malformed toml",
			fstest.MapFS{
				"locales/active.en.toml": {Data: []byte(`"broken = [`)},
			},
		},
	}
	if _, err := i18n.NewCatalog(nil); err == nil {
		t.Error("NewCatalog(nil) = nil, want error")
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := i18n.NewCatalog(tc.fsys); err == nil {
				t.Errorf("NewCatalog(%s) = nil, want error", tc.name)
			}
		})
	}
}
