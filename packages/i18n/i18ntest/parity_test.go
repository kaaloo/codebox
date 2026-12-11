package i18ntest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/etalab-ia/codebox/packages/i18n"
	"golang.org/x/text/language"
)

func validParityFS() fstest.MapFS {
	return fstest.MapFS{
		"locales/active.en.toml": {
			Data: []byte(`
"meta.title" = "Hello {{.Name}}"

["items.count"]
one = "{{.Count}} item"
other = "{{.Count}} items"
`),
		},
		"locales/active.fr.toml": {
			Data: []byte(`
"meta.title" = "Bonjour {{.Name}}"

["items.count"]
one = "{{.Count}} élément"
other = "{{.Count}} éléments"
`),
		},
	}
}

func TestAssertCatalogParityPassesOnValidCatalog(t *testing.T) {
	t.Parallel()
	AssertCatalogParity(t, validParityFS())
}

func TestAssertCatalogParityAcceptsStandardTemplateBuiltins(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"locales/active.en.toml": {
			Data: []byte(`
"builtin.printf" = "Hello {{printf \"%s\" .Name}}"

["builtin.eq"]
one = "{{if eq .Count 1}}single item{{else}}{{.Count}} item{{end}}"
other = "{{.Count}} items"
`),
		},
		"locales/active.fr.toml": {
			Data: []byte(`
"builtin.printf" = "Bonjour {{printf \"%s\" .Name}}"

["builtin.eq"]
one = "{{if eq .Count 1}}un seul élément{{else}}{{.Count}} élément{{end}}"
other = "{{.Count}} éléments"
`),
		},
	}
	AssertCatalogParity(t, fsys)
}

func TestCheckCatalogParityDetectsDefects(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		fsys        fstest.MapFS
		wantContain string
	}{
		{
			name: "missing french key",
			fsys: fstest.MapFS{
				"locales/active.en.toml": {Data: []byte(`"a" = "A"` + "\n" + `"b" = "B"`)},
				"locales/active.fr.toml": {Data: []byte(`"a" = "A"`)},
			},
			wantContain: `missing message key "b"`,
		},
		{
			name: "orphan french key",
			fsys: fstest.MapFS{
				"locales/active.en.toml": {Data: []byte(`"a" = "A"`)},
				"locales/active.fr.toml": {Data: []byte(`"a" = "A"` + "\n" + `"extra" = "Extra"`)},
			},
			wantContain: `orphan message key "extra"`,
		},
		{
			name: "placeholder mismatch",
			fsys: fstest.MapFS{
				"locales/active.en.toml": {Data: []byte(`"greet" = "Hi {{.Name}}"`)},
				"locales/active.fr.toml": {Data: []byte(`"greet" = "Salut {{.Nom}}"`)},
			},
			wantContain: "placeholder mismatch",
		},
		{
			name: "plural form mismatch",
			fsys: fstest.MapFS{
				"locales/active.en.toml": {Data: []byte("[\"n\"]\none = \"1\"\nother = \"{{.Count}}\"\n")},
				"locales/active.fr.toml": {Data: []byte(`"n" = "{{.Count}}"`)},
			},
			wantContain: "plural forms mismatch",
		},
		{
			name: "invalid template syntax",
			fsys: fstest.MapFS{
				"locales/active.en.toml": {Data: []byte(`"bad" = "Hi {{.Name"`)},
				"locales/active.fr.toml": {Data: []byte(`"bad" = "Salut {{.Name}}"`)},
			},
			wantContain: "invalid template",
		},
		{
			name: "duplicate key across files in same locale",
			fsys: fstest.MapFS{
				"locales/a.en.toml": {Data: []byte(`"dup" = "One"`)},
				"locales/b.en.toml": {Data: []byte(`"dup" = "Two"`)},
				"locales/a.fr.toml": {Data: []byte(`"dup" = "Un"`)},
			},
			wantContain: `duplicate message key "dup"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := checkCatalogParity(tc.fsys)
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.wantContain) {
				t.Fatalf("checkCatalogParity problems = %q, want substring %q", joined, tc.wantContain)
			}
		})
	}
}

func TestAssertKeysReferencedExist(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := `package demo
func render(catalog any) {
	_ = catalog.T("meta.title")
	_ = catalog.Tp("items.count", 2, nil)
	_ = catalog.For("fr").T("meta.title")
}
`
	if err := os.WriteFile(filepath.Join(dir, "demo.go"), []byte(src), 0o600); err != nil {
		t.Fatalf("write demo.go: %v", err)
	}

	AssertKeysReferencedExist(t, dir, validParityFS(), KeyCheckOptions{CheckUnused: true})

	badDir := t.TempDir()
	badSrc := `package demo
func render(catalog any) {
	_ = catalog.T("meta.typo")
}
`
	if err := os.WriteFile(filepath.Join(badDir, "demo.go"), []byte(badSrc), 0o600); err != nil {
		t.Fatalf("write bad demo.go: %v", err)
	}
	problems := checkKeysReferencedExist(badDir, validParityFS(), KeyCheckOptions{CheckUnused: true})
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, `unknown i18n key "meta.typo"`) {
		t.Errorf("expected unknown key diagnostic, got: %q", joined)
	}
	if !strings.Contains(joined, `catalog key "meta.title" is never referenced`) {
		t.Errorf("expected unused key diagnostic, got: %q", joined)
	}
}

func TestUseLocaleAndClearLocaleEnv(t *testing.T) {
	t.Setenv("LANG", "fr_FR.UTF-8")
	t.Setenv(i18n.EnvLang, "fr")
	ClearLocaleEnv(t)

	res, err := i18n.ResolveLocale(i18n.ResolveInput{})
	if err != nil {
		t.Fatalf("ResolveLocale: %v", err)
	}
	if res.Code != i18n.CodeEnglish || res.Source != i18n.SourceDefault {
		t.Fatalf("after ClearLocaleEnv, ResolveLocale = (%q, %s), want (en, default)", res.Code, res.Source)
	}

	prev := i18n.ActiveLocale()
	t.Run("scoped french", func(t *testing.T) {
		UseLocale(t, language.French)
		if got := i18n.ActiveLocale(); got != language.French {
			t.Fatalf("ActiveLocale = %v, want French", got)
		}
	})
	if got := i18n.ActiveLocale(); got != prev {
		t.Fatalf("ActiveLocale after subtest cleanup = %v, want restored %v", got, prev)
	}
}
