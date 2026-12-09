package codebox

import (
	"reflect"
	"testing"
)

func TestGuestGitIdentityConfiguredAndDefault(t *testing.T) {
	// Configured values win; empty fields fall back per-field, so a
	// partially configured identity keeps the documented default for the
	// missing half only.
	name, email := guestGitIdentity("Luis", "luis@example.gouv.fr")
	if name != "Luis" || email != "luis@example.gouv.fr" {
		t.Fatalf("configured identity = %q <%s>", name, email)
	}
	name, email = guestGitIdentity("", "")
	if name != "Codebox Agent" || email != "codebox@noreply.localhost" {
		t.Fatalf("default identity = %q <%s>", name, email)
	}
	name, email = guestGitIdentity("Luis", "")
	if name != "Luis" || email != "codebox@noreply.localhost" {
		t.Fatalf("partial identity = %q <%s>", name, email)
	}
	name, email = guestGitIdentity("", "luis@example.gouv.fr")
	if name != "Codebox Agent" || email != "luis@example.gouv.fr" {
		t.Fatalf("email-only identity = %q <%s>", name, email)
	}
}

func TestProviderKeyAssignmentsSorted(t *testing.T) {
	got := providerKeyAssignments(map[string]string{
		"PROVIDER_B": "val-b",
		"PROVIDER_A": "val-a",
	})
	want := []string{
		"PROVIDER_A=val-a",
		"PROVIDER_B=val-b",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("providerKeyAssignments = %v, want %v", got, want)
	}
	if empty := providerKeyAssignments(nil); len(empty) != 0 {
		t.Fatalf("providerKeyAssignments(nil) = %v, want empty", empty)
	}
}
