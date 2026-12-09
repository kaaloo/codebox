package codebox

import (
	"context"
	"testing"
)

func catalogueFixture() Catalogue {
	return catalogueFromEntries([]catalogueEntryJSON{
		{ID: "gpt-4.1", Type: "text-generation", MaxContextLength: 1047576, Aliases: []string{"gpt-4.1-latest"}},
		{ID: "o4-mini", Type: "text-generation", MaxContextLength: 200000, Aliases: []string{"o4-mini-latest"}},
		{ID: "bge-m3", Type: "text-embeddings-inference", MaxContextLength: 8192},
		{ID: "gpt-4.1-mini", Type: "image-text-to-text", MaxContextLength: 1047576, Aliases: []string{"openai-mini"}},
		{ID: "lightonocr-2-1b", Type: "image-text-to-text", MaxContextLength: 16384, Aliases: []string{"openweight-ocr"}},
		{ID: "mistral-medium-3-5", Type: "image-text-to-text", MaxContextLength: 262144},
	})
}

func TestCatalogueFindAndFilter(t *testing.T) {
	c := catalogueFixture()
	models := c.TextGenerationModels()
	if len(models) != 3 {
		t.Fatalf("chat models = %v", models)
	}
	if models[1].ID != "gpt-4.1-mini" {
		t.Fatalf("curated multimodal model must be selectable: %v", models)
	}
	for _, model := range models {
		if model.ID == "lightonocr-2-1b" || model.ID == "mistral-medium-3-5" {
			t.Fatalf("non-curated multimodal model leaked into chat choices: %v", model)
		}
	}
	// Untyped OpenAI /v1/models entries are kept as usable chat models.
	untyped := catalogueFromEntries([]catalogueEntryJSON{{ID: "gpt-5.4"}})
	if got := untyped.TextGenerationModels(); len(got) != 1 || got[0].ID != "gpt-5.4" {
		t.Fatalf("untyped OpenAI models = %v, want [gpt-5.4]", got)
	}
	// Provider-prefixed ids resolve.
	if m, ok := c.Find("openai-compatible/gpt-4.1"); !ok || m.ID != "gpt-4.1" {
		t.Fatalf("find by id = %+v", m)
	}
	// Aliases resolve like ids.
	if m, ok := c.Find("gpt-4.1-latest"); !ok || m.MaxContextLength != 1047576 {
		t.Fatalf("find by alias = %+v", m)
	}
	// An absent model is absent — no fabricated entry.
	if _, ok := c.Find("openai-compatible/gpt-5-turbo"); ok {
		t.Fatal("an unknown model must not resolve")
	}
}

func TestDefaultOpenAICompatibleModelDefaultsAndIDs(t *testing.T) {
	models := DefaultOpenAICompatibleModels()
	if len(models) != 5 {
		t.Fatalf("curated model count = %d, want 5", len(models))
	}
	if models[4].Ref() != "openai-compatible/gpt-4o-mini" || models[4].ID != "gpt-4o-mini" || models[4].Default {
		t.Fatalf("curated choice[4] = %+v", models[4])
	}
	var defaults []string
	for _, model := range models {
		if model.Default {
			defaults = append(defaults, model.Name)
		}
		if model.ID == "gpt-5.3-codex" {
			t.Fatalf("Responses-only model %q must not be advertised for Chat Completions", model.ID)
		}
	}
	if len(defaults) != 1 || defaults[0] != "GPT-4.1" {
		t.Fatalf("default models = %v, want [GPT-4.1]", defaults)
	}
	if models[1].Ref() != defaultOpencodeModel {
		t.Fatalf("default choice ref = %q, want %q", models[1].Ref(), defaultOpencodeModel)
	}
}

func TestCatalogueCacheNetworkFirst(t *testing.T) {
	dir := t.TempDir()
	fetched := 0
	cache := CatalogueCache{
		FS:  DefaultFS,
		Dir: dir,
		Fetch: func(context.Context) (Catalogue, error) {
			fetched++
			return catalogueFixture(), nil
		},
	}
	cat, fresh, err := cache.Load(context.Background())
	if err != nil || !fresh || len(cat.Models) != 6 {
		t.Fatalf("load = %+v, fresh=%v, err=%v", cat, fresh, err)
	}
	// The cache was persisted: a Load without a fetch reads it.
	cache.Fetch = nil
	cat, fresh, err = cache.Load(context.Background())
	if err != nil || fresh || len(cat.TextGenerationModels()) != 3 {
		t.Fatalf("cache read = %+v, fresh=%v, err=%v", cat, fresh, err)
	}
}

func TestCatalogueCacheFallsBackWhenNetworkFails(t *testing.T) {
	dir := t.TempDir()
	// Seed the cache with a successful fetch.
	seed := CatalogueCache{FS: DefaultFS, Dir: dir, Fetch: func(context.Context) (Catalogue, error) {
		return catalogueFixture(), nil
	}}
	if _, _, err := seed.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A failing network falls back to the last-known-good list.
	cache := CatalogueCache{FS: DefaultFS, Dir: dir, Fetch: func(context.Context) (Catalogue, error) {
		return Catalogue{}, context.DeadlineExceeded
	}}
	cat, fresh, err := cache.Load(context.Background())
	if err != nil || fresh || len(cat.TextGenerationModels()) != 3 {
		t.Fatalf("network failure must fall back to the cache: %+v, fresh=%v, err=%v", cat, fresh, err)
	}
	// Without a cache, the fetch error surfaces.
	empty := CatalogueCache{FS: DefaultFS, Dir: t.TempDir(), Fetch: func(context.Context) (Catalogue, error) {
		return Catalogue{}, context.DeadlineExceeded
	}}
	if _, _, err := empty.Load(context.Background()); err == nil {
		t.Fatal("no cache and no network must be an error, not an empty catalogue")
	}
}
