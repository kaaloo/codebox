package plugins

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestValidateCredentialKind(t *testing.T) {
	t.Parallel()

	for _, valid := range []CredentialKind{
		"openai-compatible",
		"openai-compatible:api.openai.com",
		"mistral:api.mistral.ai",
		"github",
		"codebox-server",
		"__verify__",
		"project-env-0123456789abcdef-fedcba9876543210",
		"custom/path.v1",
	} {
		if err := ValidateCredentialKind(valid); err != nil {
			t.Errorf("ValidateCredentialKind(%q) = %v, want nil", valid, err)
		}
	}

	for _, invalid := range []CredentialKind{
		"",
		"with space",
		"quote'inject",
		`double"quote`,
		"line\nbreak",
		"carriage\rreturn",
		"nul\x00byte",
		"dollar$var",
		"semi;colon",
		"back`tick",
		CredentialKind(strings.Repeat("a", 257)),
	} {
		if err := ValidateCredentialKind(invalid); err == nil {
			t.Errorf("ValidateCredentialKind(%q) = nil, want error", invalid)
		}
	}
}

func TestStoreErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	inner := errors.New("collection verrouillée")
	se := &StoreError{Op: "get", Kind: "secret-service", State: StoreStateLocked, Err: inner}
	if !errors.Is(se, inner) {
		t.Fatal("StoreError.Unwrap did not preserve inner error")
	}
	got := se.Error()
	for _, want := range []string{"secret-service", "get", StoreStateLocked, "collection verrouillée"} {
		if !strings.Contains(got, want) {
			t.Fatalf("StoreError.Error() = %q, missing %q", got, want)
		}
	}
}

func TestProjectSecretValueRedactsInAllFormatVerbs(t *testing.T) {
	t.Parallel()

	const raw = "super-sensitive-project-secret-value"
	v := ProjectSecretValue{Value: raw, Source: "gateway", Reference: "gateway-proj-rev-2/ref"}
	for _, formatted := range []string{
		v.String(),
		v.GoString(),
		fmt.Sprintf("%s", v),
		fmt.Sprintf("%v", v),
		fmt.Sprintf("%+v", v),
		fmt.Sprintf("%#v", v),
	} {
		if strings.Contains(formatted, raw) {
			t.Fatalf("formatted ProjectSecretValue leaked raw secret: %q", formatted)
		}
		if !strings.Contains(formatted, "[REDACTED]") {
			t.Fatalf("formatted ProjectSecretValue missing [REDACTED]: %q", formatted)
		}
	}
}
