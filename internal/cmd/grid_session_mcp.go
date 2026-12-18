package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func gridSessionConnectMCP(ctx *CommandContext, api *managementapi.Client, sessionID string, endpoint *url.URL) error {
	path := "/" + url.PathEscape(sessionID) + "/mcp"
	var login struct {
		Connected        bool   `json:"connected"`
		AuthorizationURL string `json:"authorization_url"`
		Attempt          string `json:"attempt"`
	}
	if err := gridSessionRequest(ctx, api, http.MethodPost, path, struct{}{}, &login); err != nil || login.Connected {
		return err
	}
	if login.Attempt == "" {
		return errors.New("missing MCP sign-in attempt")
	}
	redirect, err := gridSessionMCPRedirect(ctx, endpoint, login.AuthorizationURL)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = gridSessionRequest(cleanup, api, http.MethodPost, path, map[string]string{"attempt": login.Attempt}, &login)
		return err
	}
	body := map[string]string{"attempt": login.Attempt, "redirect_url": redirect}
	if err := gridSessionRequest(ctx, api, http.MethodPost, path, body, &login); err != nil {
		return errors.New("could not complete MCP sign-in")
	}
	if !login.Connected {
		return errors.New("MCP is not connected")
	}
	return nil
}

// The browser redirects to the laptop. Only listen for the matching sign-in.
func gridSessionMCPRedirect(ctx *CommandContext, endpoint *url.URL, raw string) (string, error) {
	login, err := url.Parse(raw)
	if err != nil || login.Scheme != "https" || !strings.EqualFold(login.Host, endpoint.Host) || login.User != nil {
		return "", errors.New("MCP authorization URL does not match the requested server")
	}
	q, err := url.ParseQuery(login.RawQuery)
	if err != nil || len(q["state"]) != 1 || len(q["redirect_uri"]) != 1 || len(q["code_challenge"]) != 1 || len(q["code_challenge_method"]) != 1 {
		return "", errors.New("invalid MCP authorization parameters")
	}
	state := q.Get("state")
	if state == "" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		return "", errors.New("MCP authorization requires state and PKCE")
	}
	callback, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || callback.Scheme != "http" || (callback.Hostname() != "127.0.0.1" && callback.Hostname() != "localhost") || callback.Port() == "" || callback.User != nil || callback.RawQuery != "" || callback.Fragment != "" {
		return "", errors.New("MCP authorization requires a loopback redirect")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+callback.Port())
	if err != nil {
		return "", err
	}
	redirects := make(chan string, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || r.Method != http.MethodGet || r.Host != callback.Host || r.URL.Path != callback.Path || r.URL.IsAbs() || len(query["state"]) != 1 || query.Get("state") != state {
				http.NotFound(w, r)
				return
			}
			var result string
			if len(query["code"]) == 1 && query.Get("code") != "" && !query.Has("error") {
				redirect := *callback
				redirect.RawQuery = r.URL.RawQuery
				result = redirect.String()
			}
			select {
			case redirects <- result:
				fmt.Fprintln(w, "Return to your terminal to finish MCP sign-in.")
			default:
				http.Error(w, "Sign-in already handled.", http.StatusGone)
			}
		}),
	}
	go srv.Serve(listener)
	defer srv.Close()
	ctx.Logf("Opening %s for MCP authorization…\n", endpoint.Host)
	if err := ctx.OpenURL(raw); err != nil {
		return "", errors.New("could not open the MCP authorization page")
	}
	select {
	case result := <-redirects:
		stop, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
		if result == "" {
			return "", errors.New("MCP authorization was not granted")
		}
		return result, nil
	case <-time.After(5 * time.Minute):
		return "", errors.New("MCP authorization timed out")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
