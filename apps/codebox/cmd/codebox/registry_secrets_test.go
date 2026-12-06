//go:build !no_file_store && !no_keychain_store && !no_wincred_store && !no_secretservice_store && !no_local_secrets && !no_gateway_secrets

package main

import (
	"reflect"
	"runtime"
	"testing"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
)

func TestCompiledSecretPluginsRegisteredByPlatform(t *testing.T) {
	t.Parallel()

	reg, err := newPluginRegistry()
	if err != nil {
		t.Fatalf("newPluginRegistry(): %v", err)
	}

	var wantNative string
	switch runtime.GOOS {
	case "darwin":
		wantNative = "keychain"
	case "windows":
		wantNative = "credential-manager"
	case "linux":
		wantNative = "secret-service"
	}

	var gotStoreIDs []string
	for _, s := range core.OrderedCredentialStores(reg) {
		gotStoreIDs = append(gotStoreIDs, s.Meta().ID)
	}
	wantStoreIDs := []string{"file"}
	if wantNative != "" {
		wantStoreIDs = []string{wantNative, "file"}
	}
	if !reflect.DeepEqual(gotStoreIDs, wantStoreIDs) {
		t.Fatalf("ordered credential stores = %v, want %v", gotStoreIDs, wantStoreIDs)
	}

	defStore, err := reg.DefaultCredentialStore()
	if err != nil {
		t.Fatalf("DefaultCredentialStore(): %v", err)
	}
	if defStore.Meta().ID != wantStoreIDs[0] {
		t.Fatalf("DefaultCredentialStore() = %q, want %q", defStore.Meta().ID, wantStoreIDs[0])
	}

	var gotSourceIDs []string
	for _, s := range reg.SecretSources() {
		gotSourceIDs = append(gotSourceIDs, s.Meta().ID)
	}
	wantSourceIDs := []string{"local", "gateway"}
	if !reflect.DeepEqual(gotSourceIDs, wantSourceIDs) {
		t.Fatalf("compiled secret sources = %v, want %v", gotSourceIDs, wantSourceIDs)
	}

	defSource, err := reg.DefaultSecretSource()
	if err != nil || defSource.Meta().ID != "local" {
		t.Fatalf("DefaultSecretSource() = (%v, %v), want local", defSource, err)
	}
}
