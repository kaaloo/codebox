package codebox

import (
	"strings"
	"testing"
)

func TestValidatePortMappings(t *testing.T) {
	tests := []struct {
		name    string
		ports   []PortMapping
		wantErr bool
	}{
		{"valid and sorted", []PortMapping{{Host: 8080, Guest: 80}, {Host: 3000, Guest: 3000}}, false},
		{"zero host", []PortMapping{{Host: 0, Guest: 80}}, true},
		{"zero guest", []PortMapping{{Host: 80, Guest: 0}}, true},
		{"reserved host", []PortMapping{{Host: DefaultPort, Guest: 80}}, true},
		{"reserved guest", []PortMapping{{Host: 8080, Guest: DefaultPort}}, true},
		{"duplicate host", []PortMapping{{Host: 8080, Guest: 80}, {Host: 8080, Guest: 81}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePortMappings(tt.ports)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidatePortMappings() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && tt.ports[0].Host > tt.ports[len(tt.ports)-1].Host {
				t.Fatalf("mappings not sorted: %+v", tt.ports)
			}
		})
	}
}

func TestWriteProjectPortsPreservesRuntimeConfigAndRejectsLegacy(t *testing.T) {
	fs := newMapFS()
	path := "/project/.codebox/project.json"
	// Legacy schema v4 must fail closed under clean-break v9.
	fs.files[path] = []byte(`{"schemaVersion":4,"runtime":"microsandbox"}`)
	if err := WriteProjectPorts(fs, path, []PortMapping{{Host: 8080, Guest: 80}}); err == nil {
		t.Fatal("expected legacy v4 manifest to be rejected")
	}

	// Valid v9 manifest preserves sibling runtime.config fields while updating ports.
	fs.files[path] = []byte(`{"schemaVersion":9,"runtime":{"id":"microsandbox","config":{"cpus":4,"memoryMB":8192,"guestImage":"custom:1"}}}`)
	if err := WriteProjectPorts(fs, path, []PortMapping{{Host: 8080, Guest: 80}}); err != nil {
		t.Fatal(err)
	}
	got := string(fs.files[path])
	for _, want := range []string{`"schemaVersion": 9`, `"id": "microsandbox"`, `"cpus": 4`, `"memoryMB": 8192`, `"guestImage": "custom:1"`, `"host": 8080`, `"guest": 80`} {
		if !strings.Contains(got, want) {
			t.Errorf("updated manifest missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "portsConfigured") {
		t.Errorf("v9 manifest must not write legacy portsConfigured field: %s", got)
	}
}
