package i18n_test

import (
	"sync"
	"testing"

	"github.com/etalab-ia/codebox/packages/i18n"
	"golang.org/x/text/language"
)

func envFromMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParseSupported(t *testing.T) {
	t.Parallel()

	valid := []struct {
		raw      string
		wantTag  language.Tag
		wantCode string
	}{
		{"en", language.English, "en"},
		{"EN", language.English, "en"},
		{"en-US", language.English, "en"},
		{"en_GB.UTF-8", language.English, "en"},
		{"fr", language.French, "fr"},
		{"FR", language.French, "fr"},
		{"fr-CA", language.French, "fr"},
		{"fr_FR.UTF-8", language.French, "fr"},
		{"fr_FR.UTF-8@euro", language.French, "fr"},
	}
	for _, tc := range valid {
		tag, code, err := i18n.ParseSupported(tc.raw)
		if err != nil {
			t.Errorf("ParseSupported(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if tag != tc.wantTag || code != tc.wantCode {
			t.Errorf("ParseSupported(%q) = (%v, %q), want (%v, %q)", tc.raw, tag, code, tc.wantTag, tc.wantCode)
		}
	}

	invalid := []string{
		"",
		"   ",
		"de",
		"es-ES",
		"C",
		"C.UTF-8",
		"POSIX",
		"auto",
		"not-a-valid-language-tag-123456789",
	}
	for _, raw := range invalid {
		if tag, code, err := i18n.ParseSupported(raw); err == nil {
			t.Errorf("ParseSupported(%q) = (%v, %q, nil), want error", raw, tag, code)
		}
	}
}

func TestResolveLocalePrecedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		in         i18n.ResolveInput
		wantCode   string
		wantSource i18n.Source
		wantErr    bool
	}{
		{
			name:       "default english when nothing set",
			in:         i18n.ResolveInput{Env: envFromMap(nil)},
			wantCode:   "en",
			wantSource: i18n.SourceDefault,
		},
		{
			name: "flag beats env user and os",
			in: i18n.ResolveInput{
				Flag: "en",
				User: "fr",
				Env: envFromMap(map[string]string{
					i18n.EnvLang: "fr",
					"LC_ALL":     "fr_FR.UTF-8",
				}),
			},
			wantCode:   "en",
			wantSource: i18n.SourceFlag,
		},
		{
			name: "CODEBOX_LANG beats user and os",
			in: i18n.ResolveInput{
				User: "en",
				Env: envFromMap(map[string]string{
					i18n.EnvLang: "fr-CA",
					"LANG":       "en_US.UTF-8",
				}),
			},
			wantCode:   "fr",
			wantSource: i18n.SourceEnv,
		},
		{
			name: "user settings beats os",
			in: i18n.ResolveInput{
				User: "en",
				Env: envFromMap(map[string]string{
					"LC_ALL": "fr_FR.UTF-8",
				}),
			},
			wantCode:   "en",
			wantSource: i18n.SourceUser,
		},
		{
			name: "LC_ALL beats LC_MESSAGES and LANG",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LC_ALL":      "fr_FR.UTF-8",
					"LC_MESSAGES": "en_US.UTF-8",
					"LANG":        "en_US.UTF-8",
				}),
			},
			wantCode:   "fr",
			wantSource: i18n.SourceOS,
		},
		{
			name: "LC_MESSAGES beats LANG when LC_ALL empty",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LC_ALL":      "",
					"LC_MESSAGES": "fr_CA.UTF-8",
					"LANG":        "en_US.UTF-8",
				}),
			},
			wantCode:   "fr",
			wantSource: i18n.SourceOS,
		},
		{
			name: "LANG auto-detects french",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LANG": "fr_FR.UTF-8",
				}),
			},
			wantCode:   "fr",
			wantSource: i18n.SourceOS,
		},
		{
			name: "POSIX LC_ALL=C overrides LANG=fr_FR.UTF-8",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LC_ALL": "C.UTF-8",
					"LANG":   "fr_FR.UTF-8",
				}),
			},
			wantCode:   "en",
			wantSource: i18n.SourceOS,
		},
		{
			name: "unsupported LC_ALL overrides LANG and falls back gracefully to default en",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LC_ALL": "de_DE.UTF-8",
					"LANG":   "fr_FR.UTF-8",
				}),
			},
			wantCode:   "en",
			wantSource: i18n.SourceDefault,
		},
		{
			name: "malformed ambient LANG falls back gracefully to default en",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{
					"LANG": "not-a-valid-locale-123456789",
				}),
			},
			wantCode:   "en",
			wantSource: i18n.SourceDefault,
		},
		{
			name:    "invalid explicit flag fails closed",
			in:      i18n.ResolveInput{Flag: "de", Env: envFromMap(nil)},
			wantErr: true,
		},
		{
			name: "invalid CODEBOX_LANG fails closed",
			in: i18n.ResolveInput{
				Env: envFromMap(map[string]string{i18n.EnvLang: "es"}),
			},
			wantErr: true,
		},
		{
			name:    "invalid user settings language fails closed",
			in:      i18n.ResolveInput{User: "ja", Env: envFromMap(nil)},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := i18n.ResolveLocale(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveLocale(%+v) = %+v, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveLocale(%+v) unexpected error: %v", tc.in, err)
			}
			if got.Code != tc.wantCode || got.Source != tc.wantSource {
				t.Errorf("ResolveLocale = (%q, %s), want (%q, %s)", got.Code, got.Source, tc.wantCode, tc.wantSource)
			}
		})
	}
}

func TestActiveLocaleConcurrentAccess(t *testing.T) {
	prev := i18n.SetLocale(language.English)
	t.Cleanup(func() { i18n.SetLocale(prev) })

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 100 {
				if j%2 == 0 {
					i18n.SetLocale(language.French)
				} else {
					i18n.SetLocale(language.English)
				}
				code := i18n.ActiveCode()
				if code != "en" && code != "fr" {
					t.Errorf("unexpected ActiveCode %q", code)
				}
			}
		}()
	}
	wg.Wait()
}
