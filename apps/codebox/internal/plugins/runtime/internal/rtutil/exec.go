// Package rtutil provides shared low-level host execution, shell quoting, port
// validation, atomic persistence, and non-secret instance state helpers used by
// Sandbox Runtime plugins.
//
// It depends exclusively on internal/plugin and the Go standard library.
package rtutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// CommandRunner executes host-side commands (such as `limactl`).
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (plugin.ExecResult, error)
	RunEnv(ctx context.Context, env []string, name string, args ...string) (plugin.ExecResult, error)
	RunStdin(ctx context.Context, stdin io.Reader, name string, args ...string) (plugin.ExecResult, error)
}

// CommandStarter launches a detached, long-running process (such as
// `limactl start`) whose stdout/stderr are appended to logPath.
type CommandStarter interface {
	Start(stdin io.Reader, logPath, name string, args ...string) error
}

// InteractiveRunner runs a foreground command attached to the host terminal.
type InteractiveRunner func(ctx context.Context, env []string, name string, args ...string) error

// OSCommandRunner is the production CommandRunner backed by os/exec.
type OSCommandRunner struct{}

func (OSCommandRunner) Run(ctx context.Context, name string, args ...string) (plugin.ExecResult, error) {
	return osRun(ctx, nil, nil, name, args...)
}

func (OSCommandRunner) RunEnv(ctx context.Context, env []string, name string, args ...string) (plugin.ExecResult, error) {
	return osRun(ctx, env, nil, name, args...)
}

func (OSCommandRunner) RunStdin(ctx context.Context, stdin io.Reader, name string, args ...string) (plugin.ExecResult, error) {
	return osRun(ctx, nil, stdin, name, args...)
}

func osRun(ctx context.Context, env []string, stdin io.Reader, name string, args ...string) (plugin.ExecResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = WithEnv(os.Environ(), env...)
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdoutBuf, stderrBuf strings.Builder
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	err := cmd.Run()
	res := plugin.ExecResult{
		Stdout: stdoutBuf.String(),
		Stderr: stderrBuf.String(),
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

const maxStdinPayload = 4096

// OSCommandStarter detaches long-running host processes so they outlive the CLI.
type OSCommandStarter struct{}

func (OSCommandStarter) Start(stdin io.Reader, logPath, name string, args ...string) error {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	cmd := exec.Command(name, args...)

	var stdinPipe *os.File
	if stdin != nil {
		payload, err := io.ReadAll(io.LimitReader(stdin, maxStdinPayload+1))
		if err != nil {
			return err
		}
		if len(payload) > maxStdinPayload {
			return fmt.Errorf("la charge utile sur stdin dépasse %d octets", maxStdinPayload)
		}
		pr, pw, err := os.Pipe()
		if err != nil {
			return err
		}
		if _, err := pw.Write(payload); err != nil {
			_ = pw.Close()
			_ = pr.Close()
			return err
		}
		_ = pw.Close()
		stdinPipe = pr
		cmd.Stdin = pr
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		return err
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		_ = logFile.Close()
		return err
	}
	if stdinPipe != nil {
		_ = stdinPipe.Close()
	}
	_ = logFile.Close()
	return cmd.Process.Release()
}

// OSInteractiveRunner executes a foreground command attached to os.Stdin/Stdout/Stderr.
func OSInteractiveRunner(ctx context.Context, env []string, name string, args ...string) error {
	cmd := interactiveCommand(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = WithEnv(os.Environ(), env...)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func interactiveCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		if resolved, err := exec.LookPath(name); err == nil {
			ext := strings.ToLower(filepath.Ext(resolved))
			if ext == ".cmd" || ext == ".bat" {
				return exec.CommandContext(ctx, "cmd.exe", append([]string{"/c", resolved}, args...)...)
			}
		}
	}
	return exec.CommandContext(ctx, name, args...)
}

// RunOK runs a command and fails when ExitCode != 0.
func RunOK(r CommandRunner, ctx context.Context, name string, args ...string) error {
	res, err := r.Run(ctx, name, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s %s a échoué (code %d) : %s", name, strings.Join(args, " "), res.ExitCode, CommandDiagnostic(res))
	}
	return nil
}

// RunStdinOK runs a command with stdin and fails when ExitCode != 0.
func RunStdinOK(r CommandRunner, ctx context.Context, stdin io.Reader, name string, args ...string) error {
	res, err := r.RunStdin(ctx, stdin, name, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s %s a échoué (code %d) : %s", name, strings.Join(args, " "), res.ExitCode, CommandDiagnostic(res))
	}
	return nil
}

// CommandNotFound reports whether err indicates a missing executable binary.
func CommandNotFound(err error) bool {
	return errors.Is(err, exec.ErrNotFound)
}

// CommandDiagnostic returns the most helpful diagnostic text from a failed
// command result, or a neutral French fallback when both streams are empty.
func CommandDiagnostic(res plugin.ExecResult) string {
	for _, candidate := range []string{res.Stderr, res.Stdout} {
		if detail := strings.TrimSpace(candidate); detail != "" {
			return detail
		}
	}
	return fmt.Sprintf("aucune sortie de diagnostic (code de sortie %d)", res.ExitCode)
}

// WithEnv returns base with KEY=VALUE pairs applied, replacing existing keys.
func WithEnv(base []string, kv ...string) []string {
	replaced := make(map[string]bool, len(kv))
	for _, pair := range kv {
		if i := strings.IndexByte(pair, '='); i >= 0 {
			replaced[pair[:i]] = true
		}
	}
	out := make([]string, 0, len(base)+len(kv))
	for _, entry := range base {
		key := entry
		if i := strings.IndexByte(entry, '='); i >= 0 {
			key = entry[:i]
		}
		if replaced[key] {
			continue
		}
		out = append(out, entry)
	}
	return append(out, kv...)
}

// ShellQuote wraps s in POSIX single quotes, escaping embedded single quotes.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellJoin quotes every argument with ShellQuote and joins them with spaces.
func ShellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = ShellQuote(arg)
	}
	return strings.Join(quoted, " ")
}
