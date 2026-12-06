// Package wincred implements the Windows Credential Manager host
// CredentialStorePlugin via a minimal PowerShell advapi32 P/Invoke bridge.
//
// Secret values never travel in process argv: PowerShell reads the secret from
// stdin via [Console]::In.ReadLine() and writes retrieved values to stdout. The
// package compiles on every OS so its unit tests run cross-platform; platform
// filtering is declared via PluginMeta.Platforms and enforced at compile time
// in cmd/codebox.
package wincred

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/secrets/internal/storeutil"
)

// PluginID is the stable machine identifier for the Windows Credential Manager
// store.
const PluginID = "credential-manager"

var (
	_ plugin.CredentialStorePlugin = (*Plugin)(nil)
	_ plugin.CredentialStore       = (*Store)(nil)
)

// Plugin registers the Windows Credential Manager credential store.
type Plugin struct {
	// Runner overrides command execution in tests; nil uses OSCommandRunner.
	Runner storeutil.CommandRunner
}

// New returns a new Windows Credential Manager CredentialStorePlugin.
func New() *Plugin { return &Plugin{} }

func (p *Plugin) Meta() plugin.PluginMeta {
	return plugin.PluginMeta{
		ID:          PluginID,
		DisplayName: "Windows Credential Manager",
		Description: "Stockage chiffré natif dans Windows Credential Manager via advapi32.",
		Platforms:   []string{"windows"},
	}
}

func (p *Plugin) Capabilities() plugin.CredentialStoreCapabilities {
	return plugin.CredentialStoreCapabilities{
		Native:          true,
		RequiresConsent: false,
	}
}

func (p *Plugin) Priority() int {
	return plugin.StorePriorityNative
}

func (p *Plugin) ConfigFields() []plugin.FieldSpec { return nil }

func (p *Plugin) Open(rawCfg json.RawMessage) (plugin.CredentialStore, error) {
	var empty struct{}
	if err := storeutil.DecodeStrictJSON(rawCfg, &empty); err != nil {
		return nil, fmt.Errorf("configuration de Windows Credential Manager invalide : %w", err)
	}
	return &Store{Runner: p.Runner}, nil
}

// Store persists host credentials in Windows Credential Manager.
type Store struct {
	Runner storeutil.CommandRunner
}

func (s *Store) runner() storeutil.CommandRunner {
	if s.Runner != nil {
		return s.Runner
	}
	return storeutil.OSCommandRunner{}
}

func (s *Store) Kind() string { return PluginID }

// wincredScript defines the advapi32 P/Invoke surface. Both $op and $target are
// strictly validated before formatting into single-quoted PowerShell literals.
const wincredScript = `
$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
public static class Cred {
  [DllImport("advapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
  public static extern bool CredWriteW(ref CREDENTIAL cred, uint flags);
  [DllImport("advapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
  public static extern bool CredReadW(string target, uint type, uint flags, out IntPtr credPtr);
  [DllImport("advapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
  public static extern bool CredDeleteW(string target, uint type, uint flags);
  [DllImport("advapi32.dll")]
  public static extern void CredFree(IntPtr cred);
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
  public struct CREDENTIAL {
    public uint Flags; public uint Type; public string TargetName;
    public string Comment; public long LastWritten;
    public uint CredentialBlobSize; public IntPtr CredentialBlob;
    public uint Persist; public uint AttributeCount; public IntPtr Attributes;
    public string TargetAlias; public string UserName;
  }
}
"@
` + "$op = '%s'; $target = '%s'\n"

func (s *Store) Put(ctx context.Context, kind plugin.CredentialKind, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return err
	}
	if err := storeutil.ValidateSingleLineSecret(value); err != nil {
		return err
	}
	script := fmt.Sprintf(wincredScript, "put", service) + `
$secret = [Console]::In.ReadLine()
$blob = [System.Text.Encoding]::Unicode.GetBytes($secret)
$cred = New-Object Cred+CREDENTIAL
$cred.Flags = 0; $cred.Type = 1; $cred.TargetName = $target
$cred.Comment = ''; $cred.Persist = 2
$cred.AttributeCount = 0; $cred.TargetAlias = $null; $cred.UserName = $null
$cred.CredentialBlobSize = $blob.Length
$cred.CredentialBlob = [System.Runtime.InteropServices.Marshal]::AllocHGlobal($blob.Length)
[System.Runtime.InteropServices.Marshal]::Copy($blob, 0, $cred.CredentialBlob, $blob.Length)
if (-not [Cred]::CredWriteW([ref]$cred, 0)) { exit 2 }
exit 0
`
	res, err := s.runner().RunStdin(ctx, strings.NewReader(value+"\n"),
		"powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return storeutil.ClassifyExecError("add", s.Kind(), res, err)
	}
	switch res.ExitCode {
	case 0:
		return nil
	case 2:
		return storeutil.StoreErrorf("add", s.Kind(), plugin.StoreStateDenied, "échec de CredWriteW")
	default:
		return storeutil.StoreErrorf("add", s.Kind(), plugin.StoreStateCorrupt, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

func (s *Store) Get(ctx context.Context, kind plugin.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return "", err
	}
	script := fmt.Sprintf(wincredScript, "get", service) + `
$ptr = [IntPtr]::Zero
if (-not [Cred]::CredReadW($target, 1, 0, [ref]$ptr)) {
  $err = [System.Runtime.InteropServices.Marshal]::GetLastWin32Error()
  if ($err -eq 1168) { exit 1 }
  exit 2
}
$cred = [System.Runtime.InteropServices.Marshal]::PtrToStructure($ptr, [type][Cred+CREDENTIAL])
$bytes = New-Object byte[] $cred.CredentialBlobSize
[System.Runtime.InteropServices.Marshal]::Copy($cred.CredentialBlob, $bytes, 0, $cred.CredentialBlobSize)
[Cred]::CredFree($ptr)
[System.Text.Encoding]::Unicode.GetString($bytes)
exit 0
`
	res, err := s.runner().Run(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return "", storeutil.ClassifyExecError("get", s.Kind(), res, err)
	}
	switch res.ExitCode {
	case 0:
		value := strings.TrimSuffix(res.Stdout, "\n")
		value = strings.TrimSuffix(value, "\r")
		if value == "" {
			return "", storeutil.StoreErrorf("get", s.Kind(), plugin.StoreStateCorrupt, "valeur vide enregistrée pour %s", kind)
		}
		return value, nil
	case 1:
		return "", plugin.ErrCredentialNotFound
	default:
		return "", storeutil.StoreErrorf("get", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

func (s *Store) Remove(ctx context.Context, kind plugin.CredentialKind) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName(kind)
	if err != nil {
		return err
	}
	script := fmt.Sprintf(wincredScript, "remove", service) + `
if (-not [Cred]::CredDeleteW($target, 1, 0)) {
  $err = [System.Runtime.InteropServices.Marshal]::GetLastWin32Error()
  if ($err -eq 1168) { exit 1 }
  exit 2
}
exit 0
`
	res, err := s.runner().Run(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return storeutil.ClassifyExecError("remove", s.Kind(), res, err)
	}
	switch res.ExitCode {
	case 0:
		return nil
	case 1:
		return plugin.ErrCredentialNotFound
	default:
		return storeutil.StoreErrorf("remove", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

func (s *Store) Verify(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	service, err := storeutil.ServiceName("__verify__")
	if err != nil {
		return err
	}
	script := fmt.Sprintf(wincredScript, "verify", service) + `
$ptr = [IntPtr]::Zero
if (-not [Cred]::CredReadW($target, 1, 0, [ref]$ptr)) {
  $err = [System.Runtime.InteropServices.Marshal]::GetLastWin32Error()
  if ($err -eq 1168) { exit 0 }
  exit 2
}
[Cred]::CredFree($ptr)
exit 3
`
	res, err := s.runner().Run(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	if err != nil {
		return storeutil.ClassifyExecError("verify", s.Kind(), res, err)
	}
	switch res.ExitCode {
	case 0:
		return nil
	case 3:
		return storeutil.StoreErrorf("verify", s.Kind(), plugin.StoreStateCorrupt, "sentinelle de vérification trouvée de façon inattendue dans Windows Credential Manager")
	default:
		return storeutil.StoreErrorf("verify", s.Kind(), plugin.StoreStateDenied, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
}

func (s *Store) Generation(ctx context.Context, kind plugin.CredentialKind) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := plugin.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	return "", nil
}
