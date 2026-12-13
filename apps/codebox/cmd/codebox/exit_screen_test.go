package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/core"
	"github.com/etalab-ia/codebox/packages/i18n"
	"github.com/etalab-ia/codebox/packages/i18n/i18ntest"
	"github.com/etalab-ia/codebox/packages/plugins"
)

// The exit screen (issue #174) and the apply flow (issue #173) are terminal
// flows: their interactive branches are gated on a terminal probe that a test
// cannot satisfy with a pipe. The probe is a var seam, the same pattern as
// stdinIsTTYFn, so these tests pin both branches of the contract.

// forceExitTTY pins the exit screen's terminal probe for the test.
func forceExitTTY(t *testing.T, tty bool) {
	t.Helper()
	orig := exitIsTTYFn
	exitIsTTYFn = func() bool { return tty }
	t.Cleanup(func() { exitIsTTYFn = orig })
}

// forceExitStopReply answers the (o/N) prompt with a fixed reply.
func forceExitStopReply(t *testing.T, reply string) {
	t.Helper()
	orig := exitStopPromptFn
	exitStopPromptFn = func() string { return reply }
	t.Cleanup(func() { exitStopPromptFn = orig })
}

// exitScreenBackend is the RuntimePlugin/RuntimeInstance double for the exit
// screen: the screen probes IsRunning and, only on an explicit stop answer,
// calls Stop.
type exitScreenBackend struct {
	id      string
	running bool
	stopped bool
	stopErr error
}

func (b *exitScreenBackend) Meta() plugins.PluginMeta {
	id := b.id
	if id == "" {
		id = string(codebox.RuntimeMicrosandbox)
	}
	return plugins.PluginMeta{ID: id, DisplayName: id}
}
func (b *exitScreenBackend) Capabilities() plugins.RuntimeCapabilities {
	return plugins.RuntimeCapabilities{WorkspaceMode: plugins.WorkspaceSealed, SecretTransport: plugins.SecretTransportProxy}
}
func (b *exitScreenBackend) SupportedOS() []string                              { return nil }
func (b *exitScreenBackend) ConfigFields() []plugins.FieldSpec                  { return nil }
func (b *exitScreenBackend) CheckInstalled(context.Context) (bool, string)      { return true, "" }
func (b *exitScreenBackend) RunningInstances(context.Context) ([]string, error) { return nil, nil }
func (b *exitScreenBackend) StopInstance(context.Context, string) error         { return nil }
func (b *exitScreenBackend) RevokeCredential(context.Context, plugins.RevokeRequest) (plugins.RevokeResult, error) {
	return plugins.RevokeResult{}, nil
}
func (b *exitScreenBackend) GuestLoopbackURL(int) (string, error) { return "", nil }
func (b *exitScreenBackend) Open(plugins.RuntimeOpenSpec) (plugins.RuntimeInstance, error) {
	return b, nil
}
func (b *exitScreenBackend) PluginID() string                                      { return b.Meta().ID }
func (b *exitScreenBackend) InstanceName() string                                  { return "inst" }
func (b *exitScreenBackend) Start(context.Context) error                           { return nil }
func (b *exitScreenBackend) Restart(context.Context) error                         { return nil }
func (b *exitScreenBackend) Recreate(context.Context) error                        { return nil }
func (b *exitScreenBackend) Clean(context.Context) error                           { return nil }
func (b *exitScreenBackend) Doctor(context.Context) error                          { return nil }
func (b *exitScreenBackend) Logs(context.Context, bool) error                      { return nil }
func (b *exitScreenBackend) Shell(context.Context) error                           { return nil }
func (b *exitScreenBackend) IsRunning(context.Context) (bool, error)               { return b.running, nil }
func (b *exitScreenBackend) Endpoint(context.Context) (string, error)              { return "", nil }
func (b *exitScreenBackend) Status(context.Context) (string, error)                { return "running", nil }
func (b *exitScreenBackend) WaitReady(context.Context) error                       { return nil }
func (b *exitScreenBackend) Session(context.Context) (plugins.GuestSession, error) { return nil, nil }

func (b *exitScreenBackend) Stop(context.Context) error {
	if b.stopErr != nil {
		return b.stopErr
	}
	b.stopped = true
	return nil
}

func newExitScreenDispatcher(t *testing.T, rt *exitScreenBackend) *core.Dispatcher {
	t.Helper()
	reg := plugins.NewRegistry()
	if rt != nil {
		if err := reg.RegisterRuntime(rt); err != nil {
			t.Fatal(err)
		}
	}
	d, err := core.NewDispatcher(reg, core.ProjectLaunchContext{
		InstanceName: "inst",
		ProjectRoot:  t.TempDir(),
		StateDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFormatMemoryMB(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	cases := []struct {
		mb   int
		want string
	}{
		{4096, "4 GB"},
		{2048, "2 GB"},
		{1024, "1 GB"},
		{2560, "2.5 GB"},
		{1000, "0.9 GB"},
		{1029, "1 GB"}, // the fraction rounds away
		{0, ""},
		{-512, ""},
	}
	for _, tc := range cases {
		if got := formatMemoryMB(tc.mb); got != tc.want {
			t.Errorf("formatMemoryMB(%d) = %q, want %q", tc.mb, got, tc.want)
		}
	}
}

func TestReservedMemoryPhrase(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	cases := []struct {
		name string
		cfg  codebox.Config
		rt   codebox.Runtime
		want string
	}{
		{"microsandbox sizes from MemoryMB", codebox.Config{MemoryMB: 4096}, codebox.RuntimeMicrosandbox, "4 GB"},
		{"zero microsandbox memory reports none", codebox.Config{}, codebox.RuntimeMicrosandbox, ""},
		{"non-microsandbox runtime reports none", codebox.Config{MemoryMB: 4096}, codebox.Runtime("other-rt"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reservedMemoryPhrase(tc.cfg, tc.rt); got != tc.want {
				t.Errorf("reservedMemoryPhrase = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResumeDurationPhrase(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	store := codebox.NewLaunchTimingStore(codebox.DefaultFS, t.TempDir())
	if err := store.Observe("single", codebox.LaunchWarm, 25*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := store.Observe("range", codebox.LaunchWarm, 40*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := store.Observe("range", codebox.LaunchWarm, 20*time.Second); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		rt     codebox.Runtime
		launch *codebox.LaunchUX
		want   string
	}{
		{"non-microsandbox runtime announces nothing", codebox.Runtime("other-rt"), nil, ""},
		{"nil launch falls back", codebox.RuntimeMicrosandbox, nil, "about 30 seconds"},
		{"empty key falls back", codebox.RuntimeMicrosandbox, &codebox.LaunchUX{TimingStore: store}, "about 30 seconds"},
		{"nil store falls back", codebox.RuntimeMicrosandbox, &codebox.LaunchUX{TimingKey: "k"}, "about 30 seconds"},
		{"unmeasured key falls back", codebox.RuntimeMicrosandbox, &codebox.LaunchUX{TimingKey: "unmeasured", TimingStore: store}, "about 30 seconds"},
		{"single measurement", codebox.RuntimeMicrosandbox, &codebox.LaunchUX{TimingKey: "single", TimingStore: store}, "25 seconds"},
		{"measured range", codebox.RuntimeMicrosandbox, &codebox.LaunchUX{TimingKey: "range", TimingStore: store}, "20 seconds to 40 seconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resumeDurationPhrase(tc.rt, tc.launch); got != tc.want {
				t.Errorf("resumeDurationPhrase = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGuestChangeMarker(t *testing.T) {
	cases := []struct {
		status byte
		want   string
	}{
		{'A', "+"},
		{'D', "-"},
		{'M', "~"},
		{'?', "~"},
	}
	for _, tc := range cases {
		if got := guestChangeMarker(tc.status); got != tc.want {
			t.Errorf("guestChangeMarker(%q) = %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestFormatApplyList(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	two := []codebox.GuestChange{
		{Rel: "src/app.js", Status: 'M', Additions: 12, Deletions: 3},
		{Rel: "README.md", Status: 'A', Additions: 84, Deletions: 0},
	}
	if got, want := formatApplyList(two, nil, nil),
		"Agent changes in the sandbox: 2 files\n\n"+
			"  ~ src/app.js +12 \u22123\n"+
			"  + README.md  +84 \u22120\n"; got != want {
		t.Errorf("formatApplyList =\n%q\nwant\n%q", got, want)
	}

	recovered := map[string]bool{"src/app.js": true}
	if got, want := formatApplyList(two, recovered, nil),
		"Agent changes in the sandbox: 2 files\n\n"+
			"  ~ src/app.js +12 \u22123   (already recovered)\n"+
			"  + README.md  +84 \u22120\n"; got != want {
		t.Errorf("formatApplyList(recovered) =\n%q\nwant\n%q", got, want)
	}

	refused := map[string]string{"README.md": "outside project"}
	if got, want := formatApplyList(two, nil, refused),
		"Agent changes in the sandbox: 2 files\n\n"+
			"  ~ src/app.js +12 \u22123\n"+
			"  + README.md  +84 \u22120   (excluded: outside project)\n"; got != want {
		t.Errorf("formatApplyList(refused) =\n%q\nwant\n%q", got, want)
	}

	binary := []codebox.GuestChange{{Rel: "logo.png", Status: 'A', Binary: true}}
	if got, want := formatApplyList(binary, nil, nil),
		"Agent changes in the sandbox: 1 file\n\n"+
			"  + logo.png binary\n"; got != want {
		t.Errorf("formatApplyList(binary) =\n%q\nwant\n%q", got, want)
	}

	synthetic := []codebox.GuestChange{{Rel: "src/app.js", Status: 'M', Synthetic: true}}
	if got, want := formatApplyList(synthetic, nil, nil),
		"Agent changes in the sandbox: 1 file\n\n"+
			"  ~ src/app.js restored\n"; got != want {
		t.Errorf("formatApplyList(synthetic) =\n%q\nwant\n%q", got, want)
	}
}

func TestExitStopQuestionCostLines(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, true)
	forceExitStopReply(t, "\n") // the default keeps the machine running

	store := codebox.NewLaunchTimingStore(codebox.DefaultFS, t.TempDir())
	if err := store.Observe("measured", codebox.LaunchWarm, 25*time.Second); err != nil {
		t.Fatal(err)
	}
	measuredLaunch := &codebox.LaunchUX{TimingKey: "measured", TimingStore: store}

	cases := []struct {
		name     string
		cfg      codebox.Config
		rt       codebox.Runtime
		launch   *codebox.LaunchUX
		keepLine string
		stopLine string
	}{
		{
			name:     "microsandbox announces reserved memory and the resume fallback",
			cfg:      codebox.Config{MemoryMB: 4096},
			rt:       codebox.RuntimeMicrosandbox,
			launch:   nil,
			keepLine: "  No (recommended): resume is immediate; it keeps 4 GB of memory reserved.\n",
			stopLine: "  Yes: memory is freed; the next resume takes about 30 seconds.\n",
		},
		{
			name:     "microsandbox with zero memory announces no reserved memory",
			cfg:      codebox.Config{},
			rt:       codebox.RuntimeMicrosandbox,
			launch:   nil,
			keepLine: "  No (recommended): resume is immediate.\n",
			stopLine: "  Yes: memory is freed; the next resume takes about 30 seconds.\n",
		},
		{
			name:     "non-microsandbox runtime announces neither reserved memory nor resume delay",
			cfg:      codebox.Config{},
			rt:       codebox.Runtime("other-rt"),
			launch:   nil,
			keepLine: "  No (recommended): resume is immediate.\n",
			stopLine: "  Yes: memory is freed.\n",
		},
		{
			name:     "a measured resume replaces the fallback figure",
			cfg:      codebox.Config{MemoryMB: 4096},
			rt:       codebox.RuntimeMicrosandbox,
			launch:   measuredLaunch,
			keepLine: "  No (recommended): resume is immediate; it keeps 4 GB of memory reserved.\n",
			stopLine: "  Yes: memory is freed; the next resume takes 25 seconds.\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &exitScreenBackend{running: true}
			out := captureStdout(t, func() {
				exitStopQuestion(context.Background(), b, tc.cfg, tc.rt, tc.launch)
			})
			if !strings.Contains(out, "\nStop the sandbox?\n") {
				t.Errorf("question missing from:\n%s", out)
			}
			if !strings.Contains(out, tc.keepLine) {
				t.Errorf("keep line missing from:\n%s", out)
			}
			if !strings.Contains(out, tc.stopLine) {
				t.Errorf("stop line missing from:\n%s", out)
			}
			if b.stopped {
				t.Error("the default answer stopped the machine")
			}
		})
	}
}

func TestExitScreenStopAnswerStopsTheMachine(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, true)
	forceExitStopReply(t, "y\n")
	b := &exitScreenBackend{running: true}
	d := newExitScreenDispatcher(t, b)
	out := captureStdout(t, func() {
		exitScreen(context.Background(), d, nil, codebox.Config{MemoryMB: 4096}, string(codebox.RuntimeMicrosandbox), "inst", nil)
	})
	want := "\nSession ended.\n" +
		"\nStop the sandbox?\n" +
		"  No (recommended): resume is immediate; it keeps 4 GB of memory reserved.\n" +
		"  Yes: memory is freed; the next resume takes about 30 seconds.\n" +
		"The sandbox is stopped.\n" +
		"To resume this session: codebox\n"
	if out != want {
		t.Errorf("exitScreen output =\n%q\nwant\n%q", out, want)
	}
	if !b.stopped {
		t.Error("the stop answer did not stop the machine")
	}
}

func TestExitScreenAnswers(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, true)
	cases := []struct {
		name    string
		reply   string
		stops   bool
		closing string
	}{
		{"empty keeps", "\n", false, "The sandbox remains running.\n"},
		{"n keeps", "n\n", false, "The sandbox remains running.\n"},
		{"N keeps", "N\n", false, "The sandbox remains running.\n"},
		{"anything else keeps", "maybe\n", false, "The sandbox remains running.\n"},
		{"o stops", "o\n", true, "The sandbox is stopped.\n"},
		{"OUI stops", " OUI \n", true, "The sandbox is stopped.\n"},
		{"y stops", "y\n", true, "The sandbox is stopped.\n"},
		{"yes stops", "yes\n", true, "The sandbox is stopped.\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forceExitStopReply(t, tc.reply)
			b := &exitScreenBackend{running: true}
			d := newExitScreenDispatcher(t, b)
			out := captureStdout(t, func() {
				exitScreen(context.Background(), d, nil, codebox.Config{}, string(codebox.RuntimeMicrosandbox), "inst", nil)
			})
			if b.stopped != tc.stops {
				t.Errorf("stopped = %v, want %v", b.stopped, tc.stops)
			}
			if !strings.Contains(out, tc.closing) {
				t.Errorf("closing line %q missing from:\n%s", tc.closing, out)
			}
		})
	}
}

func TestExitScreenStopFailureIsReported(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, true)
	forceExitStopReply(t, "y\n")
	b := &exitScreenBackend{running: true, stopErr: errors.New("machine did not respond")}
	d := newExitScreenDispatcher(t, b)
	var out, errOut string
	out = captureStdout(t, func() {
		errOut = captureStderr(t, func() {
			exitScreen(context.Background(), d, nil, codebox.Config{}, string(codebox.RuntimeMicrosandbox), "inst", nil)
		})
	})
	if !strings.Contains(errOut, "Stop failed: machine did not respond") {
		t.Errorf("failure missing from stderr:\n%s", errOut)
	}
	if !strings.Contains(out, "To resume this session: codebox") {
		t.Errorf("resume line missing from stdout:\n%s", out)
	}
	if strings.Contains(out, "The sandbox is stopped.") || strings.Contains(out, "The sandbox remains running.") {
		t.Errorf("a stop verdict was printed despite the failure:\n%s", out)
	}
	if b.stopped {
		t.Error("the backend recorded a stop despite the failure")
	}
}

func TestExitScreenNonTTYSkipsTheQuestions(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, false)
	b := &exitScreenBackend{running: true}
	d := newExitScreenDispatcher(t, b)
	out := captureStdout(t, func() {
		exitScreen(context.Background(), d, nil, codebox.Config{}, string(codebox.RuntimeMicrosandbox), "inst", nil)
	})
	want := "\nSession ended.\n" +
		"The sandbox remains running; run 'codebox stop' to stop it.\n" +
		"To resume this session: codebox\n"
	if out != want {
		t.Errorf("exitScreen output =\n%q\nwant\n%q", out, want)
	}
	if b.stopped {
		t.Error("the machine was stopped without a question")
	}
}

func TestExitScreenNotRunningSkipsEverything(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	forceExitTTY(t, true) // the questions must be skipped because it is not running, not because of the pipe
	b := &exitScreenBackend{running: false}
	d := newExitScreenDispatcher(t, b)
	out := captureStdout(t, func() {
		exitScreen(context.Background(), d, nil, codebox.Config{}, string(codebox.RuntimeMicrosandbox), "inst", nil)
	})
	want := "\nSession ended.\nTo resume this session: codebox\n"
	if out != want {
		t.Errorf("exitScreen output =\n%q\nwant\n%q", out, want)
	}
}

func TestExitScreenWithoutBackendIsSilent(t *testing.T) {
	d := newExitScreenDispatcher(t, nil)
	out := captureStdout(t, func() {
		exitScreen(context.Background(), d, nil, codebox.Config{}, string(codebox.RuntimeMicrosandbox), "inst", nil)
	})
	if out != "" {
		t.Errorf("exitScreen printed %q without a backend", out)
	}
}

func TestWorkspaceApplyUsageListsTheCommand(t *testing.T) {
	setupTestEnv(t)
	var code int
	var err error
	usage := captureStderr(t, func() {
		code, err = workspaceCmd(nil, codebox.Config{}, "exit-test")
	})
	if code != 2 || err != nil {
		t.Fatalf("code=%d err=%v, want 2 and no error", code, err)
	}
	if !strings.Contains(usage, "apply [--all]") {
		t.Errorf("usage is missing apply:\n%s", usage)
	}
}

func TestWorkspaceApplyRejectsUnknownOption(t *testing.T) {
	setupTestEnv(t)
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	var code int
	var err error
	code, err = workspaceCmd([]string{"apply", "--al"}, codebox.Config{}, "exit-test")
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if err == nil || err.Error() != "unknown workspace apply option: --al (expected: --all)" {
		t.Fatalf("err = %v, want the unknown-option rejection", err)
	}
}

// TestGuestBranchLine pins the exit screen's branch wording (#306): the
// states must stay distinct and none may announce a false state.
func TestGuestBranchLine(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleEnglish)
	cases := []struct {
		name   string
		status codebox.GuestBranchStatus
		want   string
	}{
		{
			"nothing to report",
			codebox.GuestBranchStatus{PRKnown: true},
			"",
		},
		{
			"pushed with a draft PR",
			codebox.GuestBranchStatus{Branch: "my-fix", Pushed: true, PRKnown: true, PRURL: "https://github.com/o/r/pull/12", PRDraft: true},
			"Branch pushed: my-fix, draft pull request: https://github.com/o/r/pull/12",
		},
		{
			"pushed with a ready PR is not called a draft",
			codebox.GuestBranchStatus{Branch: "my-fix", Pushed: true, PRKnown: true, PRURL: "https://github.com/o/r/pull/12", PRDraft: false},
			"Branch pushed: my-fix, pull request: https://github.com/o/r/pull/12",
		},
		{
			"pushed with an unverifiable PR state",
			codebox.GuestBranchStatus{Branch: "my-fix", Pushed: true, PRKnown: false},
			"Branch pushed: my-fix (pull request not verified: gh or network unavailable)",
		},
		{
			"pushed without a PR",
			codebox.GuestBranchStatus{Branch: "my-fix", Pushed: true, PRKnown: true},
			"Branch pushed: my-fix",
		},
		{
			"created but never pushed",
			codebox.GuestBranchStatus{Branch: "my-fix"},
			"Branch created in the sandbox but not pushed: my-fix",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := guestBranchLine(tc.status); got != tc.want {
				t.Errorf("guestBranchLine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExitScreenFrenchRendering(t *testing.T) {
	i18ntest.UseLocale(t, i18n.LocaleFrench)
	if got := formatMemoryMB(2560); got != "2,5 Go" {
		t.Errorf("formatMemoryMB(2560) in FR = %q, want %q", got, "2,5 Go")
	}
	if got := reservedMemoryPhrase(codebox.Config{MemoryMB: 8192}, codebox.RuntimeMicrosandbox); got != "8 Go" {
		t.Errorf("reservedMemoryPhrase(8 GB) in FR = %q, want %q", got, "8 Go")
	}
	if got := resumeDurationPhrase(codebox.RuntimeMicrosandbox, nil); got != "environ 30 secondes" {
		t.Errorf("resumeDurationPhrase fallback in FR = %q, want %q", got, "environ 30 secondes")
	}
	if got := guestBranchLine(codebox.GuestBranchStatus{Branch: "my-fix", Pushed: true, PRKnown: true, PRURL: "https://github.com/o/r/pull/12", PRDraft: true}); got != "Branche pushée : my-fix, pull request en draft : https://github.com/o/r/pull/12" {
		t.Errorf("guestBranchLine in FR = %q", got)
	}

	forceExitTTY(t, true)
	forceExitStopReply(t, "o\n")
	b := &exitScreenBackend{running: true}
	d := newExitScreenDispatcher(t, b)
	out := captureStdout(t, func() {
		exitScreen(context.Background(), d, nil, codebox.Config{MemoryMB: 4096}, string(codebox.RuntimeMicrosandbox), "inst", nil)
	})
	want := "\nSession terminée.\n" +
		"\nArrêter la sandbox ?\n" +
		"  Non (recommandé) : la reprise est immédiate ; elle garde 4 Go de mémoire réservés.\n" +
		"  Oui : la mémoire est libérée ; la prochaine reprise prend environ 30 secondes.\n" +
		"La sandbox est arrêtée.\n" +
		"Pour reprendre cette session : codebox\n"
	if out != want {
		t.Errorf("exitScreen FR output =\n%q\nwant\n%q", out, want)
	}
}
