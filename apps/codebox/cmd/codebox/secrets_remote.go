package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/gatewayclient"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
)

// Seams for the interactive login flow. Tests replace these and never open a
// browser or bind a real loopback port unless they explicitly ask for one.
var (
	codeboxServerBaseURLFn = codebox.CodeboxServerURL
	codeboxServerStoreFn   = func() (codebox.CredentialStore, error) {
		store := codebox.DefaultCredentialStore()
		if store == nil {
			return nil, errors.New(ui18n.T("secrets.remote.error.no_native_store"))
		}
		return store, nil
	}
	codeboxServerOpenURLFn           = openBrowserURL
	codeboxServerHTTPFn              = func() *http.Client { return &http.Client{Timeout: 30 * time.Second} }
	codeboxServerClientFn            = buildGatewayClient
	codeboxServerLoginOut  io.Writer = os.Stdout
	codeboxServerLoginIn   io.Reader = os.Stdin
)

// ErrCodeboxServerNotConfigured means the CLI has no gateway URL. The local
// secret workflow remains available; this is not an error for projects that
// do not declare a remote source.
var ErrCodeboxServerNotConfigured = errors.New("no codebox server configured; set CODEBOX_SERVER_URL or use a published build with a gateway endpoint")

func secretsRemoteCmd(args []string) (int, error) {
	return secretsRemoteCmdWithInvocation(InvocationContext{}, args)
}

func secretsRemoteCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		printSecretsRemoteUsage()
		return 0, nil
	}
	switch args[0] {
	case "login":
		return secretsLoginCmd(args[1:])
	case "logout":
		return secretsLogoutCmd(args[1:])
	case "check":
		return secretsCheckCmd(args[1:])
	case "init":
		return secretsInitCmdWithInvocation(inv, args[1:])
	case "push":
		return secretsPushCmd(args[1:])
	case "members":
		return secretsMembersCmd(args[1:])
	default:
		return 2, errors.New(ui18n.Tf("secrets.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
	}
}

func printSecretsRemoteUsage() {
	fmt.Println(ui18n.T("secrets.remote.usage"))
}

func gatewayBaseURL() (string, error) {
	base, err := codeboxServerBaseURLFn()
	if err != nil {
		return "", err
	}
	if base == "" {
		return "", secretsWrappedError{
			msg: ui18n.T("secrets.remote.error.server_not_configured"),
			err: ErrCodeboxServerNotConfigured,
		}
	}
	return base, nil
}

func gatewaySessionToken() (string, error) {
	store, err := codeboxServerStoreFn()
	if err != nil {
		return "", err
	}
	token, err := store.Get(context.Background(), codebox.CredentialCodeboxServer)
	if err != nil {
		return "", secretsWrappedError{
			msg: ui18n.Tf("secrets.remote.error.no_session", map[string]any{"Err": err}),
			err: err,
		}
	}
	return token, nil
}

func gatewayClient() (*gatewayclient.Client, error) {
	return codeboxServerClientFn()
}

func buildGatewayClient() (*gatewayclient.Client, error) {
	base, err := gatewayBaseURL()
	if err != nil {
		return nil, err
	}
	token, err := gatewaySessionToken()
	if err != nil {
		return nil, err
	}
	return gatewayclient.New(base, token, codeboxServerHTTPFn())
}

func secretsLoginCmd(args []string) (int, error) {
	terminal := false
	for _, arg := range args {
		switch arg {
		case "--terminal":
			terminal = true
		case "--help", "-h":
			printSecretsRemoteUsage()
			return 0, nil
		default:
			return 2, errors.New(ui18n.Tf("secrets.login.error.unknown_flag", map[string]any{"Flag": arg}))
		}
	}
	base, err := gatewayBaseURL()
	if err != nil {
		return 1, err
	}
	store, err := codeboxServerStoreFn()
	if err != nil {
		return 1, err
	}
	urlBuilder := &gatewayclient.Client{}
	if terminal {
		loginURL := urlBuilder.TerminalLoginURLWithBase(base)
		fmt.Fprint(codeboxServerLoginOut, ui18n.Tf("secrets.login.terminal_prompt", map[string]any{"URL": loginURL}))
		var code string
		if _, err := fmt.Fscan(codeboxServerLoginIn, &code); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.login.error.read_code", map[string]any{"Err": err}),
				err: err,
			}
		}
		tokenResp, err := gatewayclient.ExchangeTicket(context.Background(), base, strings.TrimSpace(code), codeboxServerHTTPFn())
		if err != nil {
			return 1, err
		}
		if err := store.Put(context.Background(), codebox.CredentialCodeboxServer, tokenResp.Token); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.login.error.save_session", map[string]any{"Err": err}),
				err: err,
			}
		}
		if tokenResp.IDToken != "" {
			if err := store.Put(context.Background(), codebox.CredentialCodeboxServerIDToken, tokenResp.IDToken); err != nil {
				return 1, secretsWrappedError{
					msg: ui18n.Tf("secrets.login.error.save_id_token", map[string]any{"Err": err}),
					err: err,
				}
			}
		}
		fmt.Fprintln(codeboxServerLoginOut, ui18n.Tf("secrets.login.terminal_success", map[string]any{
			"Email":     tokenResp.Identity.Email,
			"ExpiresAt": tokenResp.ExpiresAt.Format(time.RFC3339),
		}))
		return 0, nil
	}

	callbackState, err := newLoopbackLoginState()
	if err != nil {
		return 1, fmt.Errorf("create loopback login state: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 1, fmt.Errorf("open loopback listener: %w", err)
	}
	defer func() { _ = listener.Close() }()
	port := listener.Addr().(*net.TCPAddr).Port
	loginURL := urlBuilder.LoginURLWithBase(base, port, callbackState)
	fmt.Fprintln(codeboxServerLoginOut, ui18n.Tf("secrets.login.opening_browser", map[string]any{"URL": loginURL}))
	if err := codeboxServerOpenURLFn(loginURL); err != nil {
		return 1, secretsWrappedError{
			msg: ui18n.Tf("secrets.login.error.open_browser", map[string]any{"Err": err}),
			err: err,
		}
	}

	type result struct {
		token   string
		idToken string
		err     error
	}
	ch := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(callbackState)) != 1 {
			// An unbound callback must not consume the result channel: the genuine
			// browser callback still needs to complete this login attempt.
			http.Error(w, ui18n.T("secrets.login.callback.invalid_state"), http.StatusForbidden)
			return
		}
		token := r.URL.Query().Get("token")
		if token == "" {
			http.Error(w, ui18n.T("secrets.login.callback.missing_token"), http.StatusBadRequest)
			ch <- result{err: errors.New("gateway callback did not include a token")}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>codebox</title><p>" + ui18n.T("secrets.login.callback.success") + "</p>"))
		ch <- result{token: token, idToken: r.URL.Query().Get("id_token")}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			return 1, res.err
		}
		if err := store.Put(context.Background(), codebox.CredentialCodeboxServer, res.token); err != nil {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.login.error.save_session", map[string]any{"Err": err}),
				err: err,
			}
		}
		if res.idToken != "" {
			if err := store.Put(context.Background(), codebox.CredentialCodeboxServerIDToken, res.idToken); err != nil {
				return 1, secretsWrappedError{
					msg: ui18n.Tf("secrets.login.error.save_id_token", map[string]any{"Err": err}),
					err: err,
				}
			}
		}
		fmt.Fprintln(codeboxServerLoginOut, ui18n.T("secrets.login.browser_success"))
		return 0, nil
	case <-time.After(5 * time.Minute):
		return 1, errors.New(ui18n.T("secrets.login.error.timeout"))
	}
}

func secretsLogoutCmd(args []string) (int, error) {
	terminal := false
	for _, arg := range args {
		switch arg {
		case "--terminal":
			terminal = true
		case "--help", "-h":
			printSecretsRemoteUsage()
			return 0, nil
		default:
			return 2, errors.New(ui18n.Tf("secrets.logout.error.unknown_flag", map[string]any{"Flag": arg}))
		}
	}
	store, err := codeboxServerStoreFn()
	if err != nil {
		return 1, err
	}
	ctx := context.Background()
	session, sessionErr := store.Get(ctx, codebox.CredentialCodeboxServer)
	idToken, idTokenErr := store.Get(ctx, codebox.CredentialCodeboxServerIDToken)
	var logoutURL string
	var upstreamErr error
	if sessionErr == nil && session != "" && idTokenErr == nil && idToken != "" {
		client, err := gatewayClient()
		if err != nil {
			upstreamErr = err
		} else {
			logoutURL, upstreamErr = client.LogoutURL(ctx, idToken)
		}
	}

	// Local logout is never held hostage by discovery, ProConnect availability or
	// browser behavior. Remove both host credentials before opening the browser.
	for _, kind := range []codebox.CredentialKind{codebox.CredentialCodeboxServer, codebox.CredentialCodeboxServerIDToken} {
		if err := store.Remove(ctx, kind); err != nil && !errors.Is(err, codebox.ErrCredentialNotFound) {
			return 1, secretsWrappedError{
				msg: ui18n.Tf("secrets.logout.error.remove_local", map[string]any{
					"Kind": string(kind),
					"Err":  err,
				}),
				err: err,
			}
		}
	}
	fmt.Fprintln(codeboxServerLoginOut, ui18n.T("secrets.logout.done"))
	if upstreamErr != nil {
		fmt.Fprintln(codeboxServerLoginOut, ui18n.T("secrets.logout.upstream_failed"))
		return 0, nil
	}
	if logoutURL == "" {
		if sessionErr == nil && idTokenErr != nil {
			fmt.Fprintln(codeboxServerLoginOut, ui18n.T("secrets.logout.no_id_token"))
		}
		return 0, nil
	}
	if terminal {
		fmt.Fprintln(codeboxServerLoginOut, ui18n.Tf("secrets.logout.terminal_url", map[string]any{"URL": logoutURL}))
		return 0, nil
	}
	fmt.Fprintln(codeboxServerLoginOut, ui18n.T("secrets.logout.opening_browser"))
	if err := codeboxServerOpenURLFn(logoutURL); err != nil {
		return 1, secretsWrappedError{
			msg: ui18n.Tf("secrets.logout.error.open_browser", map[string]any{"Err": err}),
			err: err,
		}
	}
	return 0, nil
}

func secretsCheckCmd(args []string) (int, error) {
	if len(args) != 0 {
		return 2, errors.New(ui18n.T("secrets.check.error.no_args"))
	}
	client, err := gatewayClient()
	if err != nil {
		return 1, err
	}
	who, err := client.WhoAmI(context.Background())
	if err != nil {
		return 1, err
	}
	fmt.Fprintln(codeboxServerLoginOut, ui18n.Tf("secrets.check.status", map[string]any{
		"Email":     who.Email,
		"ACR":       who.ACR,
		"ExpiresAt": who.ExpiresAt.Format(time.RFC3339),
	}))
	return 0, nil
}

func openBrowserURL(raw string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", raw)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw)
	default:
		cmd = exec.Command("xdg-open", raw)
	}
	return cmd.Start()
}

func newLoopbackLoginState() (string, error) {
	state := make([]byte, 32)
	if _, err := rand.Read(state); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(state), nil
}

func projectSecretsManifest(root string) (*codebox.ProjectManifest, error) {
	path := codebox.ProjectManifestPath(root)
	manifest, err := codebox.ReadProjectManifest(codebox.DefaultFS, path)
	if err != nil {
		return nil, err
	}
	return &manifest, nil
}

func requiredProjectID(root string) (string, error) {
	manifest, err := projectSecretsManifest(root)
	if err != nil {
		return "", err
	}
	if manifest.Secrets == nil || manifest.Secrets.ProjectID == "" {
		return "", errors.New(ui18n.T("secrets.remote.error.no_project_declaration"))
	}
	return manifest.Secrets.ProjectID, nil
}
