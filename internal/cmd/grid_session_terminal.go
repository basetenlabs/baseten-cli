package cmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-cli/internal/harness"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/sandbox"
)

func commandGridSessionConnect(ctx *CommandContext, f *cmd.GridSessionRefFlags) error {
	if _, tty := ctx.TerminalWidth(); !tty || !ctx.IsInteractive() || ctx.JSON {
		return cmd.NewErrUsagef("OpenCode needs a terminal on stdin and stdout")
	}
	bin, err := ctx.Execer().LookPath("opencode")
	if err != nil {
		return errors.New("opencode not found on PATH; install OpenCode 2 to connect")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	session, err := gridSessionByName(ctx, cl.API(), *f)
	if err != nil {
		return err
	}
	if err := gridSessionWait(ctx, cl.API(), session); err != nil {
		return err
	}
	server, err := gridSessionOpenCode(ctx, cl, session)
	if err != nil {
		return err
	}
	// The TUI speaks OpenCode HTTP. Bridge it to the authenticated sandbox port
	// on loopback only, with a fresh local password for each connection.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	host := listener.Addr().String()
	localToken := rand.Text()
	srv := &http.Server{
		Handler:           server.handler(host, localToken),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	defer srv.Close()
	go srv.Serve(listener)
	base := "http://" + host
	ctx.Logf("Session %s. Exit OpenCode to disconnect; reconnect with %s\n", session.Name, gridSessionCommand(ctx, "connect", session))
	child := harness.CommandContext(ctx, bin, "--server", base, "--continue")
	child.Stdin, child.Stdout, child.Stderr = ctx.Stdin, ctx.Stdout, ctx.Stderr
	// Tab state belongs to the sandbox, not this connection or its reusable name.
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return err
	}
	state, err := filepath.Abs(filepath.Join(dir, "grid-sessions", "session-"+session.ID))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	// OpenCode keys tabs by the client's working directory, even for remote servers.
	child.Dir = state
	// Pass only terminal and runtime settings, never the caller's credentials.
	child.Env = []string{"OPENCODE_PASSWORD=" + localToken, "XDG_STATE_HOME=" + state}
	for _, name := range []string{"HOME", "PATH", "TMPDIR", "TERM", "COLORTERM", "TERM_PROGRAM", "NO_COLOR", "LANG", "LC_ALL", "LC_CTYPE"} {
		if value, ok := os.LookupEnv(name); ok {
			child.Env = append(child.Env, name+"="+value)
		}
	}
	return ctx.Execer().Exec(child)
}

var gridSessionIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type gridSessionServer struct {
	box    *sandbox.Sandbox
	target *url.URL
	token  string
}

func gridSessionOpenCode(ctx *CommandContext, cl *client.ManagementClient, session *cmd.GridSession) (*gridSessionServer, error) {
	if !gridSessionIdentifier.MatchString(session.ID) || session.TeamID == "" {
		return nil, errors.New("missing or invalid Grid session identity")
	}
	var connection struct {
		ServerURL string `json:"server_url"`
		LoginPath string `json:"login_path"`
	}
	if err := gridSessionRequest(ctx, cl.API(), http.MethodPost, "/"+session.ID+"/connect", nil, &connection); err != nil {
		return nil, fmt.Errorf("connecting to Grid session: %w", err)
	}
	target, err := url.Parse(connection.ServerURL)
	if err != nil || target.Host == "" || target.User != nil || connection.LoginPath == "" {
		return nil, errors.New("invalid Grid session connection")
	}
	sandboxes, err := ctx.NewSandboxClient(cl, &session.TeamID)
	if err != nil {
		return nil, err
	}
	box, err := sandboxes.SandboxFromURL(sandbox.SandboxFromURLOptions{URL: connection.ServerURL})
	if err != nil {
		return nil, err
	}
	token, err := gridSessionRedeem(ctx, box, target.JoinPath(connection.LoginPath).String())
	if err != nil {
		return nil, err
	}
	return &gridSessionServer{box: box, target: target, token: token}, nil
}

func gridSessionRedeem(ctx context.Context, box *sandbox.Sandbox, link string) (string, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := gridSessionJSONRequest(requestCtx, http.MethodGet, link, nil)
	if err != nil {
		return "", errors.New("invalid OpenCode pairing link")
	}
	resp, err := box.API().HTTPClient.Do(req)
	if err != nil {
		return "", errors.New("could not reach OpenCode to redeem the pairing link")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenCode pairing failed (HTTP %d)", resp.StatusCode)
	}
	var session struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&session); err != nil || session.Token == "" {
		return "", errors.New("invalid pairing response from OpenCode")
	}
	return session.Token, nil
}

// The sandbox uses Authorization, so send the private OpenCode login as a
// cookie. Never forward the local client's password or other cookies.
func (s *gridSessionServer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.RequestURI = ""
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	req.AddCookie(&http.Cookie{Name: "opencode_session", Value: s.token})
	return s.box.API().HTTPClient.Do(req)
}

func (s *gridSessionServer) handler(host, localToken string) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: s,
		ErrorLog:  log.New(io.Discard, "", 0),
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(s.target)
			req.Out.Header.Del("Origin")
			req.Out.Header.Del("Referer")
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			return nil
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if r.Method == http.MethodConnect || r.URL.IsAbs() || r.URL.Opaque != "" || r.Host != host || (origin != "" && origin != "http://"+host) {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		if user, password, ok := r.BasicAuth(); !ok || user != "opencode" || password != localToken {
			http.Error(w, "not paired", http.StatusUnauthorized)
			return
		}
		// The sandbox execution API shares the port's host. Keep every request under the fixed port prefix.
		if strings.ContainsAny(r.URL.Path, `\%`) || strings.Contains("/"+r.URL.Path+"/", "/../") {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
