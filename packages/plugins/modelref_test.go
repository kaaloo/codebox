package plugins

import "testing"

func TestParseStrictModelRef(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw      string
		wantInst string
		wantID   string
		wantStr  string
		wantErr  bool
	}{
		{
			raw:      "openai-compatible/gpt-4.1",
			wantInst: "openai-compatible",
			wantID:   "gpt-4.1",
			wantStr:  "openai-compatible/gpt-4.1",
		},
		{
			raw:      "openrouter/anthropic/claude-sonnet-4",
			wantInst: "openrouter",
			wantID:   "anthropic/claude-sonnet-4",
			wantStr:  "openrouter/anthropic/claude-sonnet-4",
		},
		{
			raw:      "anthropic/anthropic/claude-sonnet-4",
			wantInst: "anthropic",
			wantID:   "anthropic/claude-sonnet-4",
			wantStr:  "anthropic/anthropic/claude-sonnet-4",
		},
		{
			raw:      "  ollama/qwen2.5:3b  ",
			wantInst: "ollama",
			wantID:   "qwen2.5:3b",
			wantStr:  "ollama/qwen2.5:3b",
		},
		{raw: "", wantErr: true},
		{raw: "gpt-4.1", wantErr: true},
		{raw: "/gpt-4.1", wantErr: true},
		{raw: "openrouter/", wantErr: true},
	} {
		got, err := ParseStrictModelRef(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseStrictModelRef(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			continue
		}
		if tc.wantErr {
			continue
		}
		if got.InstanceID != tc.wantInst || got.ModelID != tc.wantID || got.String() != tc.wantStr {
			t.Errorf("ParseStrictModelRef(%q) = %+v (str=%q), want inst=%q id=%q str=%q",
				tc.raw, got, got.String(), tc.wantInst, tc.wantID, tc.wantStr)
		}
		if got.IsZero() {
			t.Errorf("ParseStrictModelRef(%q).IsZero() = true, want false", tc.raw)
		}
	}
}

func TestFormatModelRef(t *testing.T) {
	t.Parallel()

	if got := FormatModelRef("openrouter", "gpt-4.1"); got != "openrouter/gpt-4.1" {
		t.Fatalf("got %q, want openrouter/gpt-4.1", got)
	}
	if got := FormatModelRef("openrouter", "openrouter/gpt-4.1"); got != "openrouter/gpt-4.1" {
		t.Fatalf("duplicate prefix not stripped: %q", got)
	}
	if got := FormatModelRef("openrouter", "anthropic/claude-sonnet"); got != "openrouter/anthropic/claude-sonnet" {
		t.Fatalf("slash-containing ID corrupted: %q", got)
	}
	if got := FormatModelRef("openrouter", "openrouter/"); got != "" {
		t.Fatalf("empty model segment should format empty, got %q", got)
	}
	if !(ModelRef{}).IsZero() {
		t.Fatal("zero ModelRef must report IsZero() == true")
	}
}
