// Package i18n provides embedded TOML UI message catalogs, deterministic
// locale resolution, and thread-safe active locale state backed by
// nicksnyder/go-i18n/v2 and golang.org/x/text/language.
package i18n

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"golang.org/x/text/language"
)

const (
	// EnvLang is the namespaced environment variable overriding the UI language.
	EnvLang = "CODEBOX_LANG"

	// AutoValue clears an explicit saved language preference in settings.json so
	// locale resolution falls back to OS auto-detection and then English.
	AutoValue = "auto"

	// CodeEnglish is the canonical language code for English (default).
	CodeEnglish = "en"
	// CodeFrench is the canonical language code for French.
	CodeFrench = "fr"
)

// Supported locale tags exported so downstream modules can select locales
// without taking a direct dependency on golang.org/x/text/language.
var (
	LocaleEnglish = language.English
	LocaleFrench  = language.French
	// DefaultLocale is the fallback UI language when no preference or supported
	// OS locale is detected.
	DefaultLocale = LocaleEnglish
)

// Source identifies where the effective UI language came from.
type Source int

const (
	SourceFlag Source = iota
	SourceEnv
	SourceUser
	SourceOS
	SourceDefault
)

// String returns the canonical provenance label shown by `codebox config explain`.
func (s Source) String() string {
	switch s {
	case SourceFlag:
		return "flag"
	case SourceEnv:
		return "env"
	case SourceUser:
		return "user"
	case SourceOS:
		return "os"
	default:
		return "default"
	}
}

// ResolvedLocale holds the canonical UI language tag, its short code ("en" or
// "fr"), its winning source, and the raw non-empty input value when applicable.
type ResolvedLocale struct {
	Tag    language.Tag
	Code   string
	Source Source
	Raw    string
}

// ResolveInput supplies all non-secret locale sources for ResolveLocale.
type ResolveInput struct {
	// Flag is the explicit --lang CLI flag value, if provided.
	Flag string
	// User is the persisted "language" field from ~/.config/codebox/settings.json.
	User string
	// Env looks up environment variables (CODEBOX_LANG, LC_ALL, LC_MESSAGES,
	// LANG). When nil, os.LookupEnv is used.
	Env func(string) (string, bool)
}

var activeLocale atomic.Pointer[language.Tag]

func init() {
	def := DefaultLocale
	activeLocale.Store(&def)
}

// SupportedTags returns a copy of the supported UI locale tags, default first.
func SupportedTags() []language.Tag {
	return []language.Tag{language.English, language.French}
}

// SupportedCodes returns a copy of the supported canonical language codes.
func SupportedCodes() []string {
	return []string{CodeEnglish, CodeFrench}
}

// Canonicalize maps tag to a supported base tag (English or French), falling
// back to DefaultLocale when tag does not match a supported base language.
func Canonicalize(tag language.Tag) (language.Tag, string) {
	base, conf := tag.Base()
	if conf != language.No {
		switch base.String() {
		case CodeFrench:
			return language.French, CodeFrench
		case CodeEnglish:
			return language.English, CodeEnglish
		}
	}
	return DefaultLocale, CodeEnglish
}

// SetLocale atomically sets the process-wide active UI locale and returns the
// previous canonical locale tag.
func SetLocale(tag language.Tag) language.Tag {
	canonical, _ := Canonicalize(tag)
	prev := activeLocale.Swap(&canonical)
	if prev == nil {
		return DefaultLocale
	}
	return *prev
}

// ActiveLocale returns the current process-wide UI locale tag.
func ActiveLocale() language.Tag {
	if p := activeLocale.Load(); p != nil {
		return *p
	}
	return DefaultLocale
}

// ActiveCode returns the canonical language code ("en" or "fr") of ActiveLocale.
func ActiveCode() string {
	_, code := Canonicalize(ActiveLocale())
	return code
}

// ParseSupported strictly parses an explicit language selector (--lang,
// CODEBOX_LANG, settings.json "language", or `codebox config lang`).
// It accepts canonical codes ("en", "fr") and BCP-47 or POSIX variants whose
// base language is supported (for example "fr-CA", "fr_FR.UTF-8", "en-GB"),
// and rejects empty strings, POSIX C/POSIX sentinels, and unsupported bases.
func ParseSupported(raw string) (language.Tag, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return language.Und, "", fmt.Errorf("empty language value (supported: %s)", strings.Join(SupportedCodes(), ", "))
	}
	if isPOSIXDefaultLocale(trimmed) {
		return language.Und, "", fmt.Errorf("unsupported language %q (supported: %s)", trimmed, strings.Join(SupportedCodes(), ", "))
	}
	normalized := normalizeLocaleTag(trimmed)
	tag, err := language.Parse(normalized)
	if err != nil {
		return language.Und, "", fmt.Errorf("invalid language %q (supported: %s)", trimmed, strings.Join(SupportedCodes(), ", "))
	}
	base, conf := tag.Base()
	if conf == language.No {
		return language.Und, "", fmt.Errorf("invalid language %q (supported: %s)", trimmed, strings.Join(SupportedCodes(), ", "))
	}
	switch base.String() {
	case CodeEnglish:
		return language.English, CodeEnglish, nil
	case CodeFrench:
		return language.French, CodeFrench, nil
	default:
		return language.Und, "", fmt.Errorf("unsupported language %q (supported: %s)", trimmed, strings.Join(SupportedCodes(), ", "))
	}
}

// ResolveLocale resolves the effective UI language with precedence:
//
//	--lang flag > CODEBOX_LANG > user settings ("language") > LC_ALL / LC_MESSAGES / LANG > en
//
// Explicit sources (flag, CODEBOX_LANG, user settings) fail closed on invalid
// or unsupported values. Ambient OS locale variables follow POSIX priority
// (LC_ALL > LC_MESSAGES > LANG) and gracefully fall back to English on C/POSIX
// or unsupported system locales.
func ResolveLocale(in ResolveInput) (ResolvedLocale, error) {
	lookup := in.Env
	if lookup == nil {
		lookup = os.LookupEnv
	}

	if v := strings.TrimSpace(in.Flag); v != "" {
		tag, code, err := ParseSupported(v)
		if err != nil {
			return ResolvedLocale{}, fmt.Errorf("--lang: %w", err)
		}
		return ResolvedLocale{Tag: tag, Code: code, Source: SourceFlag, Raw: v}, nil
	}

	if v := lookupNonEmpty(lookup, EnvLang); v != "" {
		tag, code, err := ParseSupported(v)
		if err != nil {
			return ResolvedLocale{}, fmt.Errorf("%s: %w", EnvLang, err)
		}
		return ResolvedLocale{Tag: tag, Code: code, Source: SourceEnv, Raw: v}, nil
	}

	if v := strings.TrimSpace(in.User); v != "" {
		tag, code, err := ParseSupported(v)
		if err != nil {
			return ResolvedLocale{}, fmt.Errorf("user settings language: %w", err)
		}
		return ResolvedLocale{Tag: tag, Code: code, Source: SourceUser, Raw: v}, nil
	}

	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		v := lookupNonEmpty(lookup, key)
		if v == "" {
			continue
		}
		// POSIX specifies that the highest-precedence non-empty category wins,
		// so stop checking lower-priority OS variables once one is set.
		if isPOSIXDefaultLocale(v) {
			return ResolvedLocale{Tag: language.English, Code: CodeEnglish, Source: SourceOS, Raw: v}, nil
		}
		if tag, code, err := ParseSupported(v); err == nil {
			return ResolvedLocale{Tag: tag, Code: code, Source: SourceOS, Raw: v}, nil
		}
		return ResolvedLocale{Tag: DefaultLocale, Code: CodeEnglish, Source: SourceDefault}, nil
	}

	return ResolvedLocale{Tag: DefaultLocale, Code: CodeEnglish, Source: SourceDefault}, nil
}

func lookupNonEmpty(lookup func(string) (string, bool), key string) string {
	v, ok := lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func stripPOSIXModifiers(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func isPOSIXDefaultLocale(raw string) bool {
	base := strings.ToUpper(stripPOSIXModifiers(raw))
	return base == "C" || base == "POSIX"
}

func normalizeLocaleTag(raw string) string {
	s := stripPOSIXModifiers(raw)
	return strings.ReplaceAll(s, "_", "-")
}
