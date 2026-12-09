package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/plugin"
)

const (
	defaultACPGuestWorkspace = "/workspace"
	acpKillTimeout           = 5 * time.Second
)

// NewACPPolicyReader wraps client ACP JSON-RPC stdin with codebox's fail-closed
// security policy:
//   - Disables host filesystem callbacks (fs.readTextFile, fs.writeTextFile),
//     host terminal execution (terminal), and host terminal-auth callbacks.
//   - Rewrites session cwd to guestWorkspace and empties additionalDirectories
//     and mcpServers so external clients cannot reach outside the sandbox.
func NewACPPolicyReader(input io.ReadCloser, guestWorkspace string) io.ReadCloser {
	ws := strings.TrimSpace(guestWorkspace)
	if ws == "" {
		ws = defaultACPGuestWorkspace
	}
	return &acpPolicyReader{
		source:         bufio.NewReader(input),
		closeInput:     input.Close,
		guestWorkspace: ws,
	}
}

type acpPolicyReader struct {
	source         *bufio.Reader
	closeInput     func() error
	guestWorkspace string
	pending        []byte
	terminalErr    error
}

func (r *acpPolicyReader) Read(p []byte) (int, error) {
	for {
		if len(r.pending) > 0 {
			n := copy(p, r.pending)
			r.pending = r.pending[n:]
			if len(r.pending) == 0 && r.terminalErr != nil {
				err := r.terminalErr
				r.terminalErr = nil
				return n, err
			}
			return n, nil
		}
		if r.terminalErr != nil {
			err := r.terminalErr
			r.terminalErr = nil
			return 0, err
		}

		line, err := r.source.ReadBytes('\n')
		if len(line) == 0 {
			return 0, err
		}
		transformed, policyErr := mediateACPClientMessage(line, r.guestWorkspace)
		if policyErr != nil {
			return 0, policyErr
		}
		r.pending = transformed
		if err != nil {
			r.terminalErr = err
		}
	}
}

func (r *acpPolicyReader) Close() error {
	return r.closeInput()
}

// RunACP validates runtime + agent + isolation ACP capabilities, starts the
// agent's non-TTY ACP command over sess's StreamExecutor, enforces
// NewACPPolicyReader on stdin, and relays stdio until the guest process exits.
func RunACP(
	ctx context.Context,
	rt plugin.RuntimePlugin,
	agent plugin.AgentPlugin,
	sess plugin.GuestSession,
	input plugin.AgentRenderInput,
	stdin io.ReadCloser,
	stdout, stderr io.Writer,
) error {
	if rt == nil {
		return errors.New("aucun runtime sélectionné pour ACP")
	}
	if agent == nil {
		return errors.New("aucun agent sélectionné pour ACP")
	}
	if sess == nil {
		return errors.New("session invitée manquante pour ACP")
	}
	if stdin == nil || stdout == nil || stderr == nil {
		return errors.New("flux d'entrée/sortie ACP incomplets")
	}

	iso := input.Isolation
	if iso == "" {
		iso = plugin.IsolationFull
	}
	if iso != plugin.IsolationFull {
		return errors.New("ACP nécessite l'isolation full")
	}
	if !rt.Capabilities().SupportsNonTTYStream {
		return fmt.Errorf("le runtime %s ne prend pas en charge les flux ACP non-TTY", rt.Meta().DisplayName)
	}
	if !agent.Capabilities().SupportsACP {
		return fmt.Errorf("l'agent %s ne prend pas en charge ACP", agent.Meta().DisplayName)
	}

	streamExec, ok := sess.(plugin.StreamExecutor)
	if !ok {
		return fmt.Errorf("la session du runtime %s ne fournit pas l'exécution ACP en flux", rt.Meta().DisplayName)
	}

	cmd, args, err := agent.ACPCommand(input)
	if err != nil {
		return err
	}
	ws := strings.TrimSpace(sess.WorkspacePath())
	if ws == "" {
		ws = defaultACPGuestWorkspace
	}

	stream, err := streamExec.ExecStream(ctx, ws, cmd, args...)
	if err != nil {
		return fmt.Errorf("démarrage du serveur ACP (%s) : %w", agent.Meta().DisplayName, err)
	}
	return relayACPStream(ctx, agent.Meta().DisplayName, ws, stream, stdin, stdout, stderr)
}

func relayACPStream(
	ctx context.Context,
	agentName, guestWorkspace string,
	stream plugin.BidirectionalStream,
	stdin io.ReadCloser,
	stdout, stderr io.Writer,
) (retErr error) {
	defer func() { retErr = errors.Join(retErr, stream.Close()) }()

	sink := stream.Stdin()
	if sink == nil {
		return errors.New("le flux ACP de la sandbox n'a pas d'entrée standard")
	}
	mediated := NewACPPolicyReader(stdin, guestWorkspace)

	relayCtx, cancelRelay := context.WithCancelCause(ctx)
	defer cancelRelay(nil)

	var wg sync.WaitGroup
	inErrCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, copyErr := io.Copy(sink, mediated)
		closeErr := sink.Close()
		err := errors.Join(copyErr, closeErr)
		if err != nil {
			cancelRelay(err)
			_ = killACPStream(stream)
		}
		inErrCh <- err
	}()

	outErrCh := make(chan error, 2)
	copyOut := func(src io.Reader, dst io.Writer, label string) {
		defer wg.Done()
		if src == nil {
			outErrCh <- nil
			return
		}
		buf := make([]byte, 32*1024)
		for {
			n, readErr := src.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				if writeErr := writeACPChunkContext(relayCtx, dst, chunk); writeErr != nil {
					wrapped := fmt.Errorf("%s : %w", label, writeErr)
					cancelRelay(wrapped)
					_ = killACPStream(stream)
					_ = stream.Close()
					outErrCh <- wrapped
					return
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrClosedPipe) || errors.Is(readErr, os.ErrClosed) || relayCtx.Err() != nil {
					outErrCh <- nil
					return
				}
				wrapped := fmt.Errorf("%s : %w", label, readErr)
				cancelRelay(wrapped)
				_ = killACPStream(stream)
				_ = stream.Close()
				outErrCh <- wrapped
				return
			}
		}
	}
	wg.Add(2)
	go copyOut(stream.Stdout(), stdout, "écriture de la sortie ACP")
	go copyOut(stream.Stderr(), stderr, "écriture des diagnostics ACP")

	type waitResult struct {
		code int
		err  error
	}
	waitCh := make(chan waitResult, 1)
	go func() {
		code, err := stream.Wait(relayCtx)
		waitCh <- waitResult{code: code, err: err}
	}()

	var waitRes waitResult
	var inErr error
	inFinishedBeforeWait := false
	select {
	case <-ctx.Done():
		cancelRelay(ctx.Err())
		_ = killACPStream(stream)
		_ = stream.Close()
		_ = mediated.Close()
		<-waitCh
		wg.Wait()
		return ctx.Err()
	case inErr = <-inErrCh:
		inFinishedBeforeWait = true
		select {
		case waitRes = <-waitCh:
		case <-ctx.Done():
			cancelRelay(ctx.Err())
			_ = killACPStream(stream)
			_ = stream.Close()
			<-waitCh
			wg.Wait()
			return ctx.Err()
		}
	case waitRes = <-waitCh:
		_ = mediated.Close()
		inErr = <-inErrCh
	}

	wg.Wait()
	outErr1 := <-outErrCh
	outErr2 := <-outErrCh

	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !inFinishedBeforeWait && (errors.Is(inErr, os.ErrClosed) || errors.Is(inErr, io.ErrClosedPipe)) {
		inErr = nil
	}
	if ioErr := errors.Join(inErr, outErr1, outErr2); ioErr != nil {
		if waitRes.err != nil && !errors.Is(waitRes.err, context.Canceled) {
			return errors.Join(ioErr, waitRes.err)
		}
		return ioErr
	}
	if waitRes.err != nil {
		return fmt.Errorf("exécution ACP (%s) : %w", agentName, waitRes.err)
	}
	if waitRes.code != 0 {
		return fmt.Errorf("le processus ACP %s s'est terminé avec le code %d", agentName, waitRes.code)
	}
	return nil
}

// writeACPChunkContext prevents a blocked client writer from stalling ACP
// cancellation. The caller retains ownership of writer and must unblock or
// close it after RunACP returns.
func writeACPChunkContext(ctx context.Context, writer io.Writer, data []byte) error {
	done := make(chan error, 1)
	go func() {
		n, err := writer.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func killACPStream(stream plugin.BidirectionalStream) error {
	killCtx, cancel := context.WithTimeout(context.Background(), acpKillTimeout)
	defer cancel()
	return stream.Kill(killCtx)
}

func mediateACPClientMessage(line []byte, guestWorkspace string) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(line, &envelope); err != nil {
		return nil, errors.New("message ACP client mal formé")
	}
	methodRaw, ok := envelope["method"]
	if !ok {
		return line, nil
	}
	var method string
	if err := json.Unmarshal(methodRaw, &method); err != nil {
		return nil, errors.New("méthode ACP client invalide")
	}

	var err error
	switch method {
	case "initialize":
		err = mediateACPInitialize(envelope)
	case "session/new", "session/load", "session/resume", "session/fork":
		err = mediateACPSession(envelope, guestWorkspace, true)
	case "session/list":
		err = mediateACPSession(envelope, guestWorkspace, false)
	default:
		return line, nil
	}
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(envelope)
	if err != nil {
		return nil, fmt.Errorf("sérialisation du message ACP médiateur : %w", err)
	}
	return append(out, '\n'), nil
}

func mediateACPInitialize(envelope map[string]json.RawMessage) error {
	params, err := acpRequiredObject(envelope, "params")
	if err != nil {
		return err
	}
	capabilitiesRaw, ok := params["clientCapabilities"]
	if !ok || bytes.Equal(bytes.TrimSpace(capabilitiesRaw), []byte("null")) {
		return nil
	}
	var capabilities map[string]json.RawMessage
	if err := json.Unmarshal(capabilitiesRaw, &capabilities); err != nil {
		return errors.New("clientCapabilities ACP invalide")
	}
	if fsRaw, ok := capabilities["fs"]; ok && !bytes.Equal(bytes.TrimSpace(fsRaw), []byte("null")) {
		var fsObj map[string]json.RawMessage
		if err := json.Unmarshal(fsRaw, &fsObj); err != nil {
			return errors.New("capacités de fichiers du poste ACP invalides")
		}
		fsObj["readTextFile"] = json.RawMessage("false")
		fsObj["writeTextFile"] = json.RawMessage("false")
		capabilities["fs"] = acpMarshalRaw(fsObj)
	}
	if _, ok := capabilities["terminal"]; ok {
		capabilities["terminal"] = json.RawMessage("false")
	}
	if authRaw, ok := capabilities["auth"]; ok && !bytes.Equal(bytes.TrimSpace(authRaw), []byte("null")) {
		var authObj map[string]json.RawMessage
		if err := json.Unmarshal(authRaw, &authObj); err != nil {
			return errors.New("capacités d'authentification ACP invalides")
		}
		authObj["terminal"] = json.RawMessage("false")
		capabilities["auth"] = acpMarshalRaw(authObj)
	}
	if metaRaw, ok := capabilities["_meta"]; ok && !bytes.Equal(bytes.TrimSpace(metaRaw), []byte("null")) {
		var metaObj map[string]json.RawMessage
		if err := json.Unmarshal(metaRaw, &metaObj); err != nil {
			return errors.New("métadonnées de capacités ACP invalides")
		}
		if _, ok := metaObj["terminal-auth"]; ok {
			metaObj["terminal-auth"] = json.RawMessage("false")
			capabilities["_meta"] = acpMarshalRaw(metaObj)
		}
	}
	params["clientCapabilities"] = acpMarshalRaw(capabilities)
	envelope["params"] = acpMarshalRaw(params)
	return nil
}

func mediateACPSession(envelope map[string]json.RawMessage, guestWorkspace string, cwdRequired bool) error {
	paramsRaw, ok := envelope["params"]
	if !ok || bytes.Equal(bytes.TrimSpace(paramsRaw), []byte("null")) {
		if cwdRequired {
			return errors.New("paramètres de session ACP manquants")
		}
		return nil
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		return errors.New("paramètres de session ACP invalides")
	}
	if err := acpSanitizeArray(params, "additionalDirectories"); err != nil {
		return err
	}
	if err := acpSanitizeArray(params, "mcpServers"); err != nil {
		return err
	}
	cwdRaw, ok := params["cwd"]
	if !ok {
		if cwdRequired {
			return errors.New("le répertoire de travail ACP est requis")
		}
	} else if !bytes.Equal(bytes.TrimSpace(cwdRaw), []byte("null")) {
		var cwd string
		if err := json.Unmarshal(cwdRaw, &cwd); err != nil || (cwdRequired && cwd == "") {
			return errors.New("répertoire de travail ACP invalide")
		}
		params["cwd"] = acpMarshalRaw(guestWorkspace)
	} else if cwdRequired {
		return errors.New("le répertoire de travail ACP est requis")
	}
	envelope["params"] = acpMarshalRaw(params)
	return nil
}

func acpRequiredObject(envelope map[string]json.RawMessage, name string) (map[string]json.RawMessage, error) {
	raw, ok := envelope[name]
	if !ok {
		return nil, fmt.Errorf("%s ACP manquant", name)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("%s ACP invalide", name)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("%s ACP invalide", name)
	}
	return obj, nil
}

func acpSanitizeArray(params map[string]json.RawMessage, name string) error {
	raw, ok := params[name]
	if !ok {
		return nil
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return fmt.Errorf("%s doit être un tableau dans le périmètre codebox", name)
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return fmt.Errorf("%s ACP invalide", name)
	}
	params[name] = json.RawMessage("[]")
	return nil
}

func acpMarshalRaw(v any) json.RawMessage {
	out, _ := json.Marshal(v)
	return out
}
