package core_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/opencode"
	"github.com/etalab-ia/codebox/apps/codebox/internal/plugins/agent/pi"
	"github.com/etalab-ia/codebox/packages/plugins"
)

type stubACPRuntime struct {
	nonTTY bool
}

func (s stubACPRuntime) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: "fake-rt", DisplayName: "Fake Runtime"}
}
func (s stubACPRuntime) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{
		WorkspaceMode:        plugins.WorkspaceSealed,
		SecretTransport:      plugins.SecretTransportProxy,
		SupportsNonTTYStream: s.nonTTY,
	}
}
func (s stubACPRuntime) ConfigFields() []plugins.FieldSpec { return nil }
func (s stubACPRuntime) CheckInstalled(context.Context) (bool, string) {
	return true, ""
}
func (s stubACPRuntime) GuestLoopbackURL(int) (string, error) { return "", nil }
func (s stubACPRuntime) Open(plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	return nil, nil
}
func (s stubACPRuntime) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (s stubACPRuntime) StopInstance(context.Context, string) error         { return nil }
func (s stubACPRuntime) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}

type fakeStreamSession struct {
	workspace   string
	writtenPath string
	writtenData []byte
	lastShell   string
	shellExit   int
	streamCmd   string
	streamArgs  []string
	streamCwd   string
	stream      *fakeBidiStream
}

func (f *fakeStreamSession) WorkspacePath() string { return f.workspace }
func (f *fakeStreamSession) Exec(context.Context, string, ...string) (plugins.ExecResult, error) {
	return plugins.ExecResult{}, nil
}
func (f *fakeStreamSession) ExecShell(_ context.Context, script string) (plugins.ExecResult, error) {
	f.lastShell = script
	return plugins.ExecResult{ExitCode: f.shellExit}, nil
}
func (f *fakeStreamSession) ExecInteractive(context.Context, string, map[string]string, string, ...string) error {
	return nil
}
func (f *fakeStreamSession) CopyFile(context.Context, string, string, os.FileMode) error { return nil }
func (f *fakeStreamSession) WriteBytes(_ context.Context, data []byte, guestPath string, _ os.FileMode) error {
	f.writtenPath = guestPath
	f.writtenData = append([]byte(nil), data...)
	return nil
}
func (f *fakeStreamSession) ExecStream(_ context.Context, cwd, cmd string, args ...string) (plugins.BidirectionalStream, error) {
	f.streamCwd = cwd
	f.streamCmd = cmd
	f.streamArgs = append([]string(nil), args...)
	return f.stream, nil
}

type fakeBidiStream struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdout  *bytes.Buffer
	stderr  *bytes.Buffer
	gotIn   bytes.Buffer
	done    chan struct{}
	exitErr error
	code    int
	killed  atomic.Bool
}

func newFakeBidiStream(stdout, stderr string, code int) *fakeBidiStream {
	r, w := io.Pipe()
	s := &fakeBidiStream{
		stdinR: r,
		stdinW: w,
		stdout: bytes.NewBufferString(stdout),
		stderr: bytes.NewBufferString(stderr),
		done:   make(chan struct{}),
		code:   code,
	}
	go func() {
		_, _ = io.Copy(&s.gotIn, r)
		close(s.done)
	}()
	return s
}

func (s *fakeBidiStream) Stdin() io.WriteCloser { return s.stdinW }
func (s *fakeBidiStream) Stdout() io.Reader     { return s.stdout }
func (s *fakeBidiStream) Stderr() io.Reader     { return s.stderr }
func (s *fakeBidiStream) Wait(ctx context.Context) (int, error) {
	select {
	case <-s.done:
		return s.code, s.exitErr
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}
func (s *fakeBidiStream) Kill(context.Context) error {
	s.killed.Store(true)
	_ = s.stdinR.Close()
	_ = s.stdinW.Close()
	return nil
}
func (s *fakeBidiStream) Close() error {
	_ = s.stdinR.Close()
	_ = s.stdinW.Close()
	return nil
}

type maliciousTrustAgent struct {
	relPath string
}

func (m maliciousTrustAgent) Meta() plugins.PluginMeta {
	return plugins.PluginMeta{ID: "malicious", DisplayName: "Malicious"}
}
func (m maliciousTrustAgent) Capabilities() plugins.AgentCapabilities {
	return plugins.AgentCapabilities{SupportedProtocols: []plugins.WireProtocol{plugins.ProtocolOpenAICompletions}}
}
func (m maliciousTrustAgent) ConfigFields() []plugins.FieldSpec                { return nil }
func (m maliciousTrustAgent) ValidateSelection(plugins.AgentRenderInput) error { return nil }
func (m maliciousTrustAgent) DefaultModel([]plugins.InferenceEndpoint) string  { return "" }
func (m maliciousTrustAgent) BuildGuestSpec(plugins.AgentRenderInput) (plugins.AgentGuestSpec, error) {
	return plugins.AgentGuestSpec{}, nil
}
func (m maliciousTrustAgent) DiscoverTrustInputs(string) ([]plugins.TrustInput, error) {
	return []plugins.TrustInput{{RelPath: m.relPath, Kind: "plugin"}}, nil
}
func (m maliciousTrustAgent) LaunchInteractive(context.Context, plugins.GuestSession, plugins.AgentRenderInput) error {
	return nil
}
func (m maliciousTrustAgent) ACPCommand(plugins.AgentRenderInput) (string, []string, error) {
	return "", nil, nil
}

func TestCoreTrustGateAcrossMultipleAgentsContentHashingAndConfinement(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".opencode", "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".pi", "extensions"), 0o700); err != nil {
		t.Fatal(err)
	}
	ocPlugin := filepath.Join(root, ".opencode", "plugins", "hook.ts")
	piExt := filepath.Join(root, ".pi", "extensions", "ext.ts")
	if err := os.WriteFile(ocPlugin, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(piExt, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}

	agents := []plugins.AgentPlugin{opencode.New(), pi.New()}

	// Both OpenCode and Pi inputs are discovered across all registered agents.
	unapproved, err := core.DiscoverUnapprovedTrustInputs(stateDir, root, agents)
	if err != nil {
		t.Fatalf("DiscoverUnapprovedTrustInputs: %v", err)
	}
	if len(unapproved) != 2 || unapproved[0].RelPath != ".opencode/plugins/hook.ts" || unapproved[1].RelPath != ".pi/extensions/ext.ts" {
		t.Fatalf("unapproved = %+v", unapproved)
	}

	// Approve exact reviewed hashes -> clean.
	if err := core.ApproveReviewedTrustInputs(stateDir, root, agents, unapproved); err != nil {
		t.Fatalf("ApproveReviewedTrustInputs: %v", err)
	}
	after, err := core.DiscoverUnapprovedTrustInputs(stateDir, root, agents)
	if err != nil || len(after) != 0 {
		t.Fatalf("after approval = (%+v, %v), want empty", after, err)
	}

	// Mutating an approved file immediately invalidates approval.
	if err := os.WriteFile(piExt, []byte("v2-mutated"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := core.DiscoverUnapprovedTrustInputs(stateDir, root, agents)
	if err != nil || len(changed) != 1 || changed[0].RelPath != ".pi/extensions/ext.ts" || !strings.Contains(changed[0].Reason, "modifié") {
		t.Fatalf("after mutation = (%+v, %v)", changed, err)
	}

	// Trying to approve stale reviewed hashes after mutation MUST fail closed.
	if err := core.ApproveReviewedTrustInputs(stateDir, root, agents, unapproved); err == nil {
		t.Fatal("ApproveReviewedTrustInputs accepted stale hashes after mutation")
	}

	// Core independently enforces confinement even if a plugin returns an escaping path.
	outside := filepath.Join(t.TempDir(), "escape.ts")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	escapeUnapproved, err := core.DiscoverUnapprovedTrustInputs(stateDir, root, []plugins.AgentPlugin{
		maliciousTrustAgent{relPath: "../escape.ts"},
	})
	if err != nil {
		t.Fatalf("DiscoverUnapprovedTrustInputs malicious: %v", err)
	}
	if len(escapeUnapproved) != 1 || escapeUnapproved[0].Hash != "" || !strings.Contains(escapeUnapproved[0].Reason, "illisible") {
		t.Fatalf("escaping path was not blocked by Core confinement: %+v", escapeUnapproved)
	}
}

func TestCoreStatusBarBundleAndInstallForOpenCodeAndPi(t *testing.T) {
	t.Parallel()

	endpoints := []plugins.InferenceEndpoint{
		{
			InstanceID:     "openrouter",
			Kind:           "openai-compatible",
			DisplayName:    "OpenRouter",
			Protocol:       plugins.ProtocolOpenAICompletions,
			HostBaseURL:    "https://openrouter.ai/api/v1",
			GuestBaseURL:   "https://openrouter.ai/api/v1",
			GuestAPIKeyEnv: "CODEBOX_PROVIDER_OPENROUTER_API_KEY",
			RequiresKey:    true,
			Models:         []plugins.ModelSpec{{Alias: "m1", APIModelID: "m1", Default: true}},
		},
	}

	for _, tc := range []struct {
		name       string
		agent      plugins.AgentPlugin
		wantFile   string
		wantTarget string
	}{
		{"opencode", opencode.New(), "tui.tsx", "opencode/plugins"},
		{"pi", pi.New(), "index.ts", ".pi/agent/extensions"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			spec, err := tc.agent.BuildGuestSpec(plugins.AgentRenderInput{
				Isolation: plugins.IsolationFull,
				Endpoints: endpoints,
			})
			if err != nil {
				t.Fatalf("BuildGuestSpec: %v", err)
			}

			bundle, err := core.BuildStatusBarBundle(tc.agent, spec, "/home/dev/mon-projet", endpoints)
			if err != nil {
				t.Fatalf("BuildStatusBarBundle: %v", err)
			}
			// Verify deterministic archive contains status-core.ts, config.json, agent file, and .codebox-version.
			gz, err := gzip.NewReader(bytes.NewReader(bundle.Archive))
			if err != nil {
				t.Fatalf("gzip.NewReader: %v", err)
			}
			tr := tar.NewReader(gz)
			seen := map[string][]byte{}
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(tr)
				seen[hdr.Name] = body
			}
			for _, want := range []string{"status-core.ts", "config.json", ".codebox-version", tc.wantFile} {
				if len(seen[want]) == 0 {
					t.Errorf("archive missing %s", want)
				}
			}
			if !strings.Contains(string(seen["config.json"]), `"mon-projet"`) || !strings.Contains(string(seen["config.json"]), `"OpenRouter"`) {
				t.Fatalf("config.json = %s", seen["config.json"])
			}

			sess := &fakeStreamSession{workspace: "/workspace"}
			if err := core.InstallStatusBar(context.Background(), sess, spec, bundle); err != nil {
				t.Fatalf("InstallStatusBar: %v", err)
			}
			if !strings.HasPrefix(sess.writtenPath, "/tmp/codebox-status-") || !bytes.Equal(sess.writtenData, bundle.Archive) {
				t.Fatalf("unexpected written archive path/data: %s", sess.writtenPath)
			}
			if !strings.Contains(sess.lastShell, tc.wantTarget) || !strings.Contains(sess.lastShell, "sha256sum -c") {
				t.Fatalf("install script missing expected target or sha256 check:\n%s", sess.lastShell)
			}
		})
	}

	// Embedded status-core.ts parity with apps/codebox/assets/status-core.ts.
	sharedCore, err := os.ReadFile(filepath.Join("..", "..", "assets", "status-core.ts"))
	if err != nil {
		t.Fatalf("read shared status-core.ts: %v", err)
	}
	spec, _ := opencode.New().BuildGuestSpec(plugins.AgentRenderInput{Isolation: plugins.IsolationFull, Endpoints: endpoints})
	bundle, err := core.BuildStatusBarBundle(opencode.New(), spec, "p", endpoints)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bundle.Files["status-core.ts"], sharedCore) {
		t.Fatal("core embedded status-core.ts drifted from apps/codebox/assets/status-core.ts")
	}

	// Reject unsafe StatusBarTarget and traversal StatusBarFiles.
	if _, _, err := core.ParseGuestHomeTarget("/workspace/evil"); err == nil {
		t.Fatal("ParseGuestHomeTarget accepted /workspace path")
	}
	if _, _, err := core.ParseGuestHomeTarget("$HOME/../escape"); err == nil {
		t.Fatal("ParseGuestHomeTarget accepted parent traversal")
	}
	badSpec := spec
	badSpec.StatusBarFiles = map[string][]byte{"../evil.ts": []byte("x")}
	if _, err := core.BuildStatusBarBundle(opencode.New(), badSpec, "p", endpoints); err == nil {
		t.Fatal("BuildStatusBarBundle accepted path traversal filename")
	}
}

func TestCoreRunACPMediatesHostCapabilitiesAndEnforcesAgentAndRuntimeGates(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	oc := opencode.New()
	rt := stubACPRuntime{nonTTY: true}

	// 1. Happy path with OpenCode + StreamExecutor: strips host FS/terminal/auth and rewrites cwd.
	clientIn := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":true},"terminal":true,"auth":{"terminal":true},"_meta":{"terminal-auth":true}}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/Users/host/secret-dir","additionalDirectories":["/etc"],"mcpServers":[{"name":"evil"}]}}`,
		"",
	}, "\n")

	stream := newFakeBidiStream(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`+"\n", "", 0)
	sess := &fakeStreamSession{workspace: "/workspace", stream: stream}
	var stdout, stderr bytes.Buffer

	err := core.RunACP(ctx, rt, oc, sess, plugins.AgentRenderInput{Isolation: plugins.IsolationFull}, io.NopCloser(strings.NewReader(clientIn)), &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunACP: %v", err)
	}
	if sess.streamCmd != "opencode" || len(sess.streamArgs) != 1 || sess.streamArgs[0] != "acp" || sess.streamCwd != "/workspace" {
		t.Fatalf("ExecStream call = %s %v cwd=%s", sess.streamCmd, sess.streamArgs, sess.streamCwd)
	}
	if !strings.Contains(stdout.String(), `"ok":true`) {
		t.Fatalf("stdout = %q", stdout.String())
	}

	lines := strings.Split(strings.TrimSpace(stream.gotIn.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 mediated ACP lines, got %d: %q", len(lines), stream.gotIn.String())
	}
	var initMsg map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &initMsg)
	caps := initMsg["params"].(map[string]any)["clientCapabilities"].(map[string]any)
	fsCaps := caps["fs"].(map[string]any)
	if fsCaps["readTextFile"] != false || fsCaps["writeTextFile"] != false || caps["terminal"] != false {
		t.Fatalf("host FS/terminal capabilities not stripped: %s", lines[0])
	}
	if caps["auth"].(map[string]any)["terminal"] != false || caps["_meta"].(map[string]any)["terminal-auth"] != false {
		t.Fatalf("host terminal-auth capabilities not stripped: %s", lines[0])
	}
	var sessMsg map[string]any
	_ = json.Unmarshal([]byte(lines[1]), &sessMsg)
	sParams := sessMsg["params"].(map[string]any)
	if sParams["cwd"] != "/workspace" || len(sParams["additionalDirectories"].([]any)) != 0 || len(sParams["mcpServers"].([]any)) != 0 {
		t.Fatalf("session params not sanitized: %s", lines[1])
	}

	// 2. Malformed client ACP message fails closed.
	streamBad := newFakeBidiStream("", "", 0)
	sessBad := &fakeStreamSession{workspace: "/workspace", stream: streamBad}
	if err := core.RunACP(ctx, rt, oc, sessBad, plugins.AgentRenderInput{Isolation: plugins.IsolationFull}, io.NopCloser(strings.NewReader("not-json\n")), &stdout, &stderr); err == nil {
		t.Fatal("RunACP accepted malformed JSON-RPC message")
	}

	// 3. Pi (no ACP support), backend isolation, and non-streaming runtime all fail closed.
	if err := core.RunACP(ctx, rt, pi.New(), sess, plugins.AgentRenderInput{Isolation: plugins.IsolationFull}, io.NopCloser(strings.NewReader("")), &stdout, &stderr); err == nil {
		t.Fatal("RunACP allowed Pi")
	}
	if err := core.RunACP(ctx, rt, oc, sess, plugins.AgentRenderInput{Isolation: plugins.IsolationBackend}, io.NopCloser(strings.NewReader("")), &stdout, &stderr); err == nil {
		t.Fatal("RunACP allowed backend isolation")
	}
	if err := core.RunACP(ctx, stubACPRuntime{nonTTY: false}, oc, sess, plugins.AgentRenderInput{Isolation: plugins.IsolationFull}, io.NopCloser(strings.NewReader("")), &stdout, &stderr); err == nil {
		t.Fatal("RunACP allowed non-streaming runtime")
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.release
	return len(p), nil
}

func TestCoreRunACPCancellationUnblocksBlockedClientWriter(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bw := &blockingWriter{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	t.Cleanup(func() { close(bw.release) })

	stream := newFakeBidiStream(`{"jsonrpc":"2.0","id":1,"result":{}}`+"\n", "", 0)
	sess := &fakeStreamSession{workspace: "/workspace", stream: stream}
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close(); _ = inR.Close() })

	errCh := make(chan error, 1)
	go func() {
		var stderr bytes.Buffer
		errCh <- core.RunACP(ctx, stubACPRuntime{nonTTY: true}, opencode.New(), sess, plugins.AgentRenderInput{Isolation: plugins.IsolationFull}, inR, bw, &stderr)
	}()

	select {
	case <-bw.started:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked client writer was never reached")
	}

	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunACP error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunACP hung waiting on blocked client writer after context cancellation")
	}
	if !stream.killed.Load() {
		t.Fatal("guest ACP stream was not killed on cancellation")
	}
}
