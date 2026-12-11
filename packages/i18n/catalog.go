package i18n

import (
	"fmt"
	"io/fs"
	"sort"

	"github.com/BurntSushi/toml"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

// Catalog holds an immutable, module-scoped go-i18n/v2 bundle loaded from
// embedded TOML files under locales/*.toml. Each module owns its own Catalog so
// plugin and CLI message IDs remain isolated without key collisions.
type Catalog struct {
	bundle     *goi18n.Bundle
	localizers map[string]*Localizer
}

// Localizer renders localized messages for one fixed canonical locale. It is
// immutable and safe for concurrent use across goroutines.
type Localizer struct {
	tag   language.Tag
	code  string
	inner *goi18n.Localizer
}

// NewCatalog loads all locales/*.toml files from fsys into an isolated
// go-i18n/v2 bundle with English as the default fallback language.
func NewCatalog(fsys fs.FS) (*Catalog, error) {
	if fsys == nil {
		return nil, fmt.Errorf("i18n catalog filesystem is nil")
	}
	paths, err := fs.Glob(fsys, "locales/*.toml")
	if err != nil {
		return nil, fmt.Errorf("discover locale files: %w", err)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no TOML locale files found under locales/*.toml")
	}
	sort.Strings(paths)

	bundle := goi18n.NewBundle(DefaultLocale)
	bundle.RegisterUnmarshalFunc("toml", toml.Unmarshal)

	hasEnglish := false
	for _, p := range paths {
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read locale file %s: %w", p, err)
		}
		mf, err := bundle.ParseMessageFileBytes(data, p)
		if err != nil {
			return nil, fmt.Errorf("parse locale file %s: %w", p, err)
		}
		if base, conf := mf.Tag.Base(); conf != language.No && base.String() == CodeEnglish {
			hasEnglish = true
		}
	}
	if !hasEnglish {
		return nil, fmt.Errorf("missing default English locale file under locales/*.toml")
	}

	localizers := map[string]*Localizer{
		CodeEnglish: {
			tag:   language.English,
			code:  CodeEnglish,
			inner: goi18n.NewLocalizer(bundle, CodeEnglish),
		},
		CodeFrench: {
			tag:   language.French,
			code:  CodeFrench,
			inner: goi18n.NewLocalizer(bundle, CodeFrench, CodeEnglish),
		},
	}

	return &Catalog{
		bundle:     bundle,
		localizers: localizers,
	}, nil
}

// MustLoad loads an embedded locale filesystem via NewCatalog and panics if the
// embedded catalog is malformed.
func MustLoad(fsys fs.FS) *Catalog {
	c, err := NewCatalog(fsys)
	if err != nil {
		panic(fmt.Sprintf("packages/i18n: %v", err))
	}
	return c
}

// For returns the immutable Localizer for tag (canonicalized to a supported
// locale with English fallback). Use For in parallel tests or callers that need
// an explicit locale without consulting the process-wide active locale.
func (c *Catalog) For(tag language.Tag) *Localizer {
	_, code := Canonicalize(tag)
	if loc, ok := c.localizers[code]; ok {
		return loc
	}
	return c.localizers[CodeEnglish]
}

// T renders message id using the process-wide active UI locale.
func (c *Catalog) T(id string) string {
	return c.For(ActiveLocale()).T(id)
}

// Tf renders message id with template data using the process-wide active UI
// locale.
func (c *Catalog) Tf(id string, data map[string]any) string {
	return c.For(ActiveLocale()).Tf(id, data)
}

// Tp renders a pluralized message id for count (and optional extra template
// data) using the process-wide active UI locale. Count is automatically exposed
// as {{.Count}} unless data already specifies a "Count" key.
func (c *Catalog) Tp(id string, count any, data map[string]any) string {
	return c.For(ActiveLocale()).Tp(id, count, data)
}

// Tag returns the canonical language.Tag for this localizer.
func (l *Localizer) Tag() language.Tag { return l.tag }

// Code returns the canonical language code ("en" or "fr") for this localizer.
func (l *Localizer) Code() string { return l.code }

// T renders message id, falling back to the default English catalog when a
// translation is missing in the target locale, or to id if unavailable.
func (l *Localizer) T(id string) string {
	msg, _ := l.TryLocalize(id, nil, nil)
	if msg == "" {
		return id
	}
	return msg
}

// Tf renders message id with template data, falling back to English or id.
func (l *Localizer) Tf(id string, data map[string]any) string {
	msg, _ := l.TryLocalize(id, nil, data)
	if msg == "" {
		return id
	}
	return msg
}

// Tp renders a pluralized message id for count and optional extra template
// data, falling back to English or id.
func (l *Localizer) Tp(id string, count any, data map[string]any) string {
	msg, _ := l.TryLocalize(id, count, data)
	if msg == "" {
		return id
	}
	return msg
}

// TryLocalize renders message id and returns any missing-message or template
// execution error without silent fallback.
func (l *Localizer) TryLocalize(id string, count any, data map[string]any) (string, error) {
	cfg := &goi18n.LocalizeConfig{
		MessageID:   id,
		PluralCount: count,
	}
	if count != nil {
		if data == nil {
			cfg.TemplateData = map[string]any{"Count": count}
		} else if _, hasCount := data["Count"]; hasCount {
			cfg.TemplateData = data
		} else {
			copied := make(map[string]any, len(data)+1)
			for k, v := range data {
				copied[k] = v
			}
			copied["Count"] = count
			cfg.TemplateData = copied
		}
	} else if data != nil {
		cfg.TemplateData = data
	}
	return l.inner.Localize(cfg)
}
