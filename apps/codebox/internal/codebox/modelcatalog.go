package codebox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// This file implements the P10 model catalogue: validate the model selection
// against the live catalogue, and cache the last-known-good list so a network
// error never erases the working model set. Token limits come from the
// catalogue entry only — a model id absent from the catalogue has no
// fabricated limits.

// defaultOpenAICompatibleCatalogueURL is the default models endpoint for the
// OpenAI-compatible platform.
const defaultOpenAICompatibleCatalogueURL = DefaultOpenAICompatibleBaseURL + "/models"

// ModelChoice is a curated model entry for the default OpenAI-compatible set.
type ModelChoice struct {
	ID             string
	OpenCodeID     string
	Reference      string
	Name           string
	Description    string
	Context        int
	Output         int
	Default        bool
	ToolChoiceAuto bool
	Vision         bool
}

// DefaultOpenAICompatibleModels is the built-in default model set for the
// default OpenAI-compatible endpoint (https://api.openai.com/v1). Every model
// listed here supports the Chat Completions API used by OpenCode and Pi.
// Availability is determined separately from the live or cached catalogue.
func DefaultOpenAICompatibleModels() []ModelChoice {
	return []ModelChoice{
		{ID: "gpt-4o", OpenCodeID: "gpt-4o", Name: "GPT-4o", Description: "généraliste multimodal", Context: 128000, Output: 16384, Vision: true},
		{ID: "gpt-4.1", OpenCodeID: "gpt-4.1", Name: "GPT-4.1", Description: "spécialisé code et raisonnement", Context: 1047576, Output: 32768, Default: true, Vision: true},
		{ID: "o4-mini", OpenCodeID: "o4-mini", Name: "o4-mini", Description: "raisonnement rapide pour les tâches complexes", Context: 200000, Output: 100000, Vision: true},
		{ID: "gpt-4.1-mini", OpenCodeID: "gpt-4.1-mini", Name: "GPT-4.1 Mini", Description: "modèle léger et rapide, sait lire des images", Context: 1047576, Output: 32768, Vision: true},
		{ID: "gpt-4o-mini", OpenCodeID: "gpt-4o-mini", Name: "GPT-4o Mini", Description: "modèle léger et économique, sait lire des images", Context: 128000, Output: 16384, Vision: true},
	}
}

// ModelConfig builds the OpenCode provider definition for a curated choice,
// mapping its stable OpenCode ID to the API's model ID.
func (m ModelChoice) ModelConfig() OpenAICompatibleModelConfig {
	config := OpenAICompatibleModelConfig{ID: m.OpenCodeID, ModelID: m.ID, Name: m.Name, Context: m.Context, Output: m.Output, Vision: m.Vision}
	if m.ToolChoiceAuto {
		config.RequestBody = map[string]any{"tool_choice": "auto"}
	}
	return config
}

// Ref is the OpenCode model reference used in settings and overlays.
func (m ModelChoice) Ref() string {
	if m.Reference != "" {
		return m.Reference
	}
	return string(ProviderOpenAICompatible) + "/" + m.OpenCodeID
}

// DefaultOpenAICompatibleCatalogueURL exposes the default models endpoint for
// the CLI.
func DefaultOpenAICompatibleCatalogueURL() string { return defaultOpenAICompatibleCatalogueURL }

// CatalogueModel is one model entry of a provider catalogue.
type CatalogueModel struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	// Alias joins the entry's aliases for display.
	Alias string
	// MaxContextLength is the model's context window, when the catalogue
	// reports one. Zero means "unknown" — never fabricated.
	MaxContextLength int `json:"max_context_length"`
}

// Catalogue is a parsed models listing.
type Catalogue struct {
	Models []CatalogueModel
}

// TextGenerationModels lists the usable chat models, sorted by id. Standard
// OpenAI /v1/models responses omit the type field, so untyped entries are kept;
// typed catalogues filter out embeddings, rerankers, and non-curated
// image-text-to-text OCR entries.
func (c Catalogue) TextGenerationModels() []CatalogueModel {
	curatedVision := make(map[string]bool)
	for _, choice := range DefaultOpenAICompatibleModels() {
		if choice.Vision {
			curatedVision[choice.ID] = true
		}
	}
	var out []CatalogueModel
	for _, m := range c.Models {
		if m.Type == "" || m.Type == "text-generation" || (m.Type == "image-text-to-text" && curatedVision[m.ID]) {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Find resolves a model id or alias within the catalogue. The default
// provider prefix ("openai-compatible/") is stripped before matching, and
// aliases are matched like ids.
func (c Catalogue) Find(model string) (CatalogueModel, bool) {
	id := strings.TrimPrefix(model, string(ProviderOpenAICompatible)+"/")
	for _, m := range c.Models {
		if m.ID == id {
			return m, true
		}
	}
	for _, m := range c.Models {
		for _, a := range strings.Split(m.Alias, ",") {
			if a != "" && a == id {
				return m, true
			}
		}
	}
	return CatalogueModel{}, false
}

// catalogueEntryJSON mirrors the wire and cache entry format.
type catalogueEntryJSON struct {
	ID               string   `json:"id"`
	Type             string   `json:"type"`
	Aliases          []string `json:"aliases"`
	MaxContextLength int      `json:"max_context_length"`
}

type catalogueJSON struct {
	Data []catalogueEntryJSON `json:"data"`
}

// FetchCatalogue retrieves and parses the models listing. It performs no
// caching itself; the caller composes cache-then-network.
func FetchCatalogue(ctx context.Context, client *http.Client, apiKey, url string) (Catalogue, error) {
	// Same contract as the validation probe: a redirect is never followed,
	// so the Authorization header cannot be replayed to another host (the
	// host fetches this outside the secret proxy).
	client = noRedirectClient(client)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Catalogue{}, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return Catalogue{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Catalogue{}, fmt.Errorf("échec de la requête au catalogue de modèles : HTTP %d", resp.StatusCode)
	}
	var raw catalogueJSON
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return Catalogue{}, fmt.Errorf("analyse du catalogue de modèles : %w", err)
	}
	return catalogueFromEntries(raw.Data), nil
}

func catalogueFromEntries(entries []catalogueEntryJSON) Catalogue {
	c := Catalogue{Models: make([]CatalogueModel, 0, len(entries))}
	for _, m := range entries {
		c.Models = append(c.Models, CatalogueModel{
			ID:               m.ID,
			Type:             m.Type,
			Alias:            strings.Join(m.Aliases, ","),
			MaxContextLength: m.MaxContextLength,
		})
	}
	return c
}

// CatalogueCache is the last-known-good persisted catalogue. A fetch
// failure falls back to it (stale beats broken: the model set keeps
// working); a fetch success replaces it.
type CatalogueCache struct {
	FS    FS
	Dir   string // host state dir; cache lives under <dir>/catalogue.json
	Fetch func(ctx context.Context) (Catalogue, error)
}

// catalogueCachePath is the last-known-good file location.
func catalogueCachePath(stateDir string) string {
	return filepath.Join(stateDir, "catalogue.json")
}

// cacheRecordJSON is the persisted form: the catalogue plus a fetch time.
type cacheRecordJSON struct {
	FetchedAt time.Time            `json:"fetchedAt"`
	Models    []catalogueEntryJSON `json:"models"`
}

// Load returns the effective catalogue: network first, cache on network
// failure. fresh reports whether the returned catalogue came from a
// successful fetch; the zero Catalogue with an error means neither source
// produced a usable list.
func (c CatalogueCache) Load(ctx context.Context) (catalogue Catalogue, fresh bool, err error) {
	if c.Fetch != nil {
		cat, ferr := c.Fetch(ctx)
		if ferr == nil {
			_ = c.persist(cat)
			return cat, true, nil
		}
		// Fall back to the cache; the fetch error is reported only if the
		// cache is unusable too.
		cached, cerr := c.readCache()
		if cerr == nil && len(cached.Models) > 0 {
			return cached, false, nil
		}
		return Catalogue{}, false, ferr
	}
	cached, cerr := c.readCache()
	return cached, false, cerr
}

func (c CatalogueCache) readCache() (Catalogue, error) {
	readFile := os.ReadFile
	if c.FS != nil {
		readFile = c.FS.ReadFile
	}
	data, err := readFile(catalogueCachePath(c.Dir))
	if err != nil {
		return Catalogue{}, err
	}
	var raw cacheRecordJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return Catalogue{}, fmt.Errorf("analyse du cache du catalogue : %w", err)
	}
	return catalogueFromEntries(raw.Models), nil
}

func (c CatalogueCache) persist(cat Catalogue) error {
	if c.FS == nil {
		return nil
	}
	rec := cacheRecordJSON{FetchedAt: time.Now().UTC()}
	for _, m := range cat.Models {
		aliases := strings.Split(m.Alias, ",")
		if m.Alias == "" {
			aliases = nil
		}
		rec.Models = append(rec.Models, catalogueEntryJSON{
			ID: m.ID, Type: m.Type, Aliases: aliases, MaxContextLength: m.MaxContextLength,
		})
	}
	data, err := json.MarshalIndent(&rec, "", "  ")
	if err != nil {
		return err
	}
	if err := c.FS.MkdirAll(c.Dir, 0o755); err != nil {
		return err
	}
	return atomicWrite(c.FS, catalogueCachePath(c.Dir), append(data, '\n'), 0o600)
}
