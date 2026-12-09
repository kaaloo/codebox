// Package storeutil provides shared low-level primitives for built-in secret
// store and secret source plugins (command execution, owner-only atomic writes,
// cross-process lockfiles, and input validation).
//
// It depends exclusively on internal/plugin and the Go standard library (plus
// golang.org/x/sys/windows on Windows for transient filesystem error codes).
package storeutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

// ExecResult is the captured outcome of an OS helper command. A non-zero
// ExitCode is returned with a nil error; error is non-nil only when the process
// could not be launched or waited on.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// CommandRunner executes host-side credential store CLIs (security,
// secret-tool, powershell). Tests inject a fake runner so all OS store plugins
// are unit-tested on every platform.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (ExecResult, error)
	RunStdin(ctx context.Context, stdin io.Reader, name string, args ...string) (ExecResult, error)
}

// OSCommandRunner executes commands via os/exec with separated stdout and
// stderr buffers so diagnostic warnings on stderr cannot corrupt secret output.
type OSCommandRunner struct{}

func (OSCommandRunner) Run(ctx context.Context, name string, args ...string) (ExecResult, error) {
	return runCommand(ctx, nil, name, args...)
}

func (OSCommandRunner) RunStdin(ctx context.Context, stdin io.Reader, name string, args ...string) (ExecResult, error) {
	return runCommand(ctx, stdin, name, args...)
}

func runCommand(ctx context.Context, stdin io.Reader, name string, args ...string) (ExecResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := ExecResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

// ServiceName validates kind and maps it to codebox's native store service name
// ("codebox/<kind>"). Validating kind blocks command/script injection in OS
// store CLIs such as PowerShell or `security -i`.
func ServiceName(kind plugin.CredentialKind) (string, error) {
	if err := plugin.ValidateCredentialKind(kind); err != nil {
		return "", err
	}
	return "codebox/" + string(kind), nil
}

// ValidateSingleLineSecret rejects empty secrets, NUL bytes, and CR/LF line
// breaks that cannot safely traverse line-oriented store transports. Never
// include the secret value in the returned error.
func ValidateSingleLineSecret(value string) error {
	if value == "" {
		return errors.New("la valeur de l'identifiant ne peut pas être vide")
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("la valeur de l'identifiant contient un retour à la ligne ou un octet nul interdit")
	}
	return nil
}

// ValidateKeychainSecret enforces the stricter token constraints required by
// macOS `security -i`, whose interactive stdin parser splits on whitespace,
// quotes, and backslashes. Never include the secret value in the returned error.
func ValidateKeychainSecret(value string) error {
	if err := ValidateSingleLineSecret(value); err != nil {
		return err
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 || c == 0x7f || c == ' ' || c == '\'' || c == '"' || c == '\\' {
			return errors.New("la valeur de l'identifiant contient un caractère incompatible avec le trousseau Keychain")
		}
	}
	return nil
}

// StoreErrorf builds a typed *plugin.StoreError with a formatted detail message.
func StoreErrorf(op, kind, state, format string, args ...any) *plugin.StoreError {
	return &plugin.StoreError{
		Op:    op,
		Kind:  kind,
		State: state,
		Err:   fmt.Errorf(format, args...),
	}
}

// ClassifyExecError maps a process-launch failure or unexpected non-zero exit
// to an unavailable *plugin.StoreError.
func ClassifyExecError(op, kind string, res ExecResult, launchErr error) *plugin.StoreError {
	if launchErr != nil {
		return &plugin.StoreError{
			Op:    op,
			Kind:  kind,
			State: plugin.StoreStateUnavailable,
			Err:   launchErr,
		}
	}
	return StoreErrorf(op, kind, plugin.StoreStateUnavailable, "code %d : %s", res.ExitCode, strings.TrimSpace(res.Stderr))
}
