//go:build !windows

package codebox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
	msbplugin "github.com/etalab-ia/codebox/apps/codebox/internal/plugins/runtime/microsandbox"
	msb "github.com/superradcompany/microsandbox/sdk/go"
)

const msbHardwareQualificationEnv = "CODEBOX_MSB_HARDWARE_QUALIFICATION"

// TestMSBHardwareQualification is gated behind CODEBOX_MSB_HARDWARE_QUALIFICATION=1
// so ordinary unit test runs never download the runtime or require a live
// hypervisor. When opted in on a host with Linux /dev/kvm or macOS Apple
// Silicon Hypervisor.framework, it exercises the production managed installer,
// real libkrun microVM boot via internal/plugins/runtime/microsandbox,
// sealed-workspace provisioning with .env canary exclusion, real
// AttachInteractive PTY roundtrip, and stop/restart persistence.
func TestMSBHardwareQualification(t *testing.T) {
	if os.Getenv(msbHardwareQualificationEnv) != "1" {
		t.Skip("hardware qualification is disabled; set CODEBOX_MSB_HARDWARE_QUALIFICATION=1 on a KVM or Apple Silicon host")
	}
	switch runtime.GOOS {
	case "linux":
		kvm, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			t.Fatalf("Linux hardware qualification requires read/write /dev/kvm: %v", err)
		}
		if err := kvm.Close(); err != nil {
			t.Fatalf("close /dev/kvm probe: %v", err)
		}
	case "darwin":
		if runtime.GOARCH != "arm64" {
			t.Fatalf("macOS hardware qualification requires arm64 Apple Silicon, got %s", runtime.GOARCH)
		}
		if _, err := os.Stat("/System/Library/Frameworks/Hypervisor.framework"); err != nil {
			t.Fatalf("macOS hardware qualification requires Hypervisor.framework: %v", err)
		}
	default:
		t.Fatalf("hardware qualification requires Linux/KVM or macOS/arm64, got %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	msbHome := t.TempDir()
	t.Setenv("MSB_BACKEND", "local")
	unsetEnvForTest(t, "MSB_PATH")
	unsetEnvForTest(t, "MSB_LIBKRUNFW_PATH")
	t.Setenv("MSB_HOME", msbHome)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	if err := ensureMSBRuntime(ctx, nil); err != nil {
		t.Fatalf("managed runtime download and verification: %v", err)
	}
	binary, err := msbRuntimeBinary()
	if err != nil {
		t.Fatal(err)
	}
	version, err := installedMSBVersion(ctx, binary)
	if err != nil {
		t.Fatal(err)
	}
	if version != msbRuntimeVersion || msb.SDKVersion() != msbRuntimeVersion {
		t.Fatalf("SDK/runtime/binary version mismatch: SDK=%s runtime=%s binary=%s", msb.SDKVersion(), msbRuntimeVersion, version)
	}
	t.Logf("managed SDK/runtime/binary version %s verified on %s/%s", version, runtime.GOOS, runtime.GOARCH)

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	marker := "hardware-" + hex.EncodeToString(nonce[:])
	name := "codebox-hardware-" + hex.EncodeToString(nonce[:])
	client := msbplugin.SDKClient{}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanupCancel()
		if err := client.Remove(cleanupCtx, name); err != nil && !msb.IsKind(err, msb.ErrSandboxNotFound) {
			t.Errorf("remove owned qualification sandbox %s: %v", name, err)
		}
	}()

	spec := msbplugin.SandboxSpec{
		Name:            name,
		Image:           "docker.io/library/alpine:3.22",
		Isolation:       plugin.IsolationFull,
		Env:             map[string]string{},
		CPUs:            1,
		MemoryMB:        512,
		PortsConfigured: true,
		SealedWorkspace: true,
		// The minimal Alpine image installs git via apk at startup; opt into
		// the curated registries egress policy rather than strict-empty deny.
		NetworkMode: plugin.NetworkModeRegistries,
		StartScript: "exec sleep 600\n",
	}
	if err := client.Create(ctx, spec); err != nil {
		t.Fatalf("create real Microsandbox VM: %v", err)
	}

	// Open the production Microsandbox runtime plugin instance for the live VM.
	stateDir := t.TempDir()
	inst, err := msbplugin.New(msbplugin.WithClient(client)).Open(plugin.RuntimeOpenSpec{
		InstanceName: name,
		Isolation:    plugin.IsolationFull,
		StateDir:     stateDir,
	})
	if err != nil {
		t.Fatalf("open Microsandbox runtime plugin instance: %v", err)
	}
	sess, err := inst.Session(ctx)
	if err != nil {
		t.Fatalf("open Microsandbox guest session: %v", err)
	}

	// Install git inside the minimal Alpine image so the production sealed
	// workspace provisioner initializes the guest repository and recovery base.
	res, err := sess.ExecShell(ctx, "apk add --no-cache git >/dev/null && git --version")
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("install git in qualification guest: code=%d stdout=%q stderr=%q err=%v", res.ExitCode, res.Stdout, res.Stderr, err)
	}

	// Provision a sealed workspace from a disposable host checkout containing
	// both a regular source file and a synthetic .env canary.
	hostProj := initHardwareHostProject(t, marker)
	host := NewSealedGuestHost(Config{
		Isolation:    IsolationFull,
		WorkspaceDir: hostProj,
	}, name, ManagedOverlay{}, inst, true)
	host.StateDir = stateDir

	if err := host.ProvisionGuestWorkspace(ctx, SyncOptions{Print: func(s string) { t.Log(strings.TrimSpace(s)) }}); err != nil {
		t.Fatalf("provision sealed workspace in real Microsandbox VM: %v", err)
	}

	// Verify transferred README arrived, guest repo exists, and .env canary was excluded.
	res, err = sess.ExecShell(ctx,
		"cat /workspace/README.md && test ! -e /workspace/.env && git -C /workspace rev-parse --is-inside-work-tree")
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, marker) || !strings.Contains(res.Stdout, "true") {
		t.Fatalf("sealed workspace verification failed: code=%d stdout=%q stderr=%q err=%v", res.ExitCode, res.Stdout, res.Stderr, err)
	}
	t.Log("sealed workspace transfer, guest git repo, and .env canary exclusion verified")

	// Exercise the real AttachInteractive (sb.AttachWith -> Rust AsyncFd + PTY)
	// roundtrip across a real host PTY, including terminal size propagation.
	verifyRealPTYAttachRoundtrip(t, msbHome, name, marker)
	t.Log("real AttachInteractive PTY window-size and stdin/stdout roundtrip verified")

	// Write a guest-side marker, stop and restart the microVM, and confirm
	// owned-workspace persistence while .env remains absent.
	res, err = sess.ExecShell(ctx, "printf '%s\n' '"+marker+"' > /workspace/qualification-marker && cat /workspace/qualification-marker")
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != marker {
		t.Fatalf("write/read owned workspace: code=%d stdout=%q stderr=%q err=%v", res.ExitCode, res.Stdout, res.Stderr, err)
	}
	if err := inst.Stop(ctx); err != nil {
		t.Fatalf("stop real Microsandbox VM: %v", err)
	}
	if info, ok, lerr := client.Lookup(ctx, name); lerr == nil && ok {
		t.Logf("sandbox status after Stop: %s", info.Status)
	}
	if err := client.Start(ctx, name); err != nil {
		logMSBStartFailureDiagnostics(t, ctx, msbHome, name)
		t.Fatalf("restart real Microsandbox VM: %v", err)
	}
	res, err = client.Exec(ctx, name,
		"cat /workspace/qualification-marker && cat /workspace/README.md && test ! -e /workspace/.env")
	if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "qualification-"+marker) || strings.Count(res.Stdout, marker) < 2 {
		t.Fatalf("workspace did not survive restart cleanly: code=%d stdout=%q stderr=%q err=%v", res.ExitCode, res.Stdout, res.Stderr, err)
	}
	t.Log("real VM boot, sealed workspace + .env exclusion, PTY attach roundtrip, restart persistence and version checks passed")
}

func logMSBStartFailureDiagnostics(t *testing.T, ctx context.Context, msbHome, name string) {
	t.Helper()
	if runtime.GOOS == "linux" {
		if out, err := exec.Command("ls", "-la", "/dev/kvm").CombinedOutput(); err == nil {
			t.Logf("/dev/kvm ls -la: %s", strings.TrimSpace(string(out)))
		}
		if f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0); err != nil {
			t.Logf("/dev/kvm O_RDWR probe after Stop failed: %v", err)
		} else {
			_ = f.Close()
			t.Log("/dev/kvm O_RDWR probe after Stop: OK")
		}
	}
	h, err := msb.GetSandbox(ctx, name)
	if err != nil {
		t.Logf("GetSandbox(%q) for diagnostics: %v", name, err)
	} else {
		defer func() { _ = h.Close() }()
		if status, serr := h.Status(ctx); serr == nil {
			t.Logf("sandbox status after failed Start: %s", status)
		}
		entries, lerr := h.Logs(ctx, msb.LogOptions{
			Tail: 100,
			Sources: []msb.LogSource{
				msb.LogSourceSystem,
				msb.LogSourceStderr,
				msb.LogSourceStdout,
				msb.LogSourceOutput,
			},
		})
		if lerr != nil {
			t.Logf("sandbox Logs(%q): %v", name, lerr)
		} else {
			for _, e := range entries {
				t.Logf("sandbox log [%s]: %s", e.Source, strings.TrimSpace(e.Text()))
			}
		}
	}
	_ = filepath.WalkDir(msbHome, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".log") || strings.HasSuffix(path, ".err") || strings.Contains(path, "/logs/") {
			if data, rerr := os.ReadFile(path); rerr == nil && len(data) > 0 {
				if len(data) > 4096 {
					data = data[len(data)-4096:]
				}
				t.Logf("file %s:\n%s", strings.TrimPrefix(path, msbHome+"/"), strings.TrimSpace(string(data)))
			}
		}
		return nil
	})
}

func initHardwareHostProject(t *testing.T, marker string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("qualification-"+marker+"\n"), 0o644); err != nil {
		t.Fatalf("write host README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("OPENAI_COMPATIBLE_API_KEY=host-canary-not-a-secret\n"), 0o600); err != nil {
		t.Fatalf("write host .env canary: %v", err)
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"HOME=" + dir,
			"PATH=" + os.Getenv("PATH"),
			"GIT_AUTHOR_NAME=Codebox Qualification",
			"GIT_AUTHOR_EMAIL=qualification@example.gouv.fr",
			"GIT_COMMITTER_NAME=Codebox Qualification",
			"GIT_COMMITTER_EMAIL=qualification@example.gouv.fr",
			"GIT_CONFIG_NOSYSTEM=1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-q")
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")
	return dir
}

func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	prev, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, prev)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func verifyRealPTYAttachRoundtrip(t *testing.T, msbHome, sandbox, marker string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0])
	baseEnv := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "MSB_PATH=") || strings.HasPrefix(entry, "MSB_LIBKRUNFW_PATH=") ||
			strings.HasPrefix(entry, "MSB_HOME=") || strings.HasPrefix(entry, "MSB_BACKEND=") {
			continue
		}
		baseEnv = append(baseEnv, entry)
	}
	cmd.Env = append(baseEnv,
		msbAttachHelperSandboxEnv+"="+sandbox,
		"MSB_HOME="+msbHome,
		"MSB_BACKEND=local",
		"TERM=xterm-256color",
	)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 90, Rows: 30})
	if err != nil {
		t.Fatalf("start AttachInteractive PTY helper: %v", err)
	}

	var (
		mu         sync.Mutex
		outBuf     strings.Builder
		readerDone = make(chan struct{})
		waitDone   = make(chan error, 1)
	)
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		for {
			_ = ptmx.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				mu.Lock()
				outBuf.Write(buf[:n])
				mu.Unlock()
			}
			if rerr != nil && !os.IsTimeout(rerr) {
				return
			}
		}
	}()
	go func() {
		waitDone <- cmd.Wait()
	}()
	defer func() {
		_ = ptmx.Close()
		<-readerDone
	}()

	waitForText := func(want string, timeout time.Duration) string {
		deadline := time.Now().Add(timeout)
		for {
			mu.Lock()
			got := ansi.Strip(outBuf.String())
			mu.Unlock()
			if strings.Contains(got, want) {
				return got
			}
			select {
			case werr := <-waitDone:
				time.Sleep(150 * time.Millisecond)
				mu.Lock()
				finalGot := ansi.Strip(outBuf.String())
				mu.Unlock()
				if strings.Contains(finalGot, want) {
					waitDone <- werr
					return finalGot
				}
				t.Fatalf("AttachInteractive helper exited (%v) before emitting %q\nPTY output:\n%s", werr, want, finalGot)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q from AttachInteractive PTY\nPTY output:\n%s", want, got)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	// Wait for `stty size` inside the guest to confirm 30 rows x 90 cols propagated.
	_ = waitForText("30 90", 30*time.Second)

	if _, err := io.WriteString(ptmx, fmt.Sprintf("%s\r", marker)); err != nil {
		t.Fatalf("write marker to AttachInteractive PTY: %v", err)
	}
	_ = waitForText("PTY_ECHO:"+marker, 20*time.Second)

	select {
	case werr := <-waitDone:
		if werr != nil {
			mu.Lock()
			got := ansi.Strip(outBuf.String())
			mu.Unlock()
			t.Fatalf("AttachInteractive helper exited non-zero: %v\nPTY output:\n%s", werr, got)
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("AttachInteractive helper did not exit after completing echo")
	}
}
