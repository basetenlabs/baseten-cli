package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OpenCode's integration API (unlike the management API) wraps results in data.
// Never log the response: it can contain a pending authorization URL.
func (s *gridSessionServer) request(ctx context.Context, method, path string, body, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.target.String()+path, input)
	if err != nil {
		return errors.New("invalid OpenCode request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.RoundTrip(req)
	if err != nil {
		return errors.New("could not reach OpenCode")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("OpenCode returned HTTP %d", resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	envelope := struct {
		Data any `json:"data"`
	}{Data: result}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope); err != nil {
		return errors.New("invalid response from OpenCode")
	}
	return nil
}

// OpenCode may still be discovering the server when the session becomes ready.
// Return the integration ID if sign-in is needed, or an empty ID when connected.
func (s *gridSessionServer) waitMCP(ctx *CommandContext, afterLogin bool) (string, error) {
	for i := 0; i < 30; i++ {
		if i > 0 {
			if err := ctx.Sleep(time.Second); err != nil {
				return "", err
			}
		}
		var servers []struct {
			Name          string `json:"name"`
			IntegrationID string `json:"integrationID"`
			Status        struct {
				Status string `json:"status"`
			} `json:"status"`
		}
		if err := s.request(ctx, http.MethodGet, "/api/mcp", nil, &servers); err != nil {
			return "", err
		}
		for _, server := range servers {
			if server.Name != "remote" {
				continue
			}
			switch server.Status.Status {
			case "connected":
				return "", nil
			case "needs_auth":
				if !afterLogin && server.IntegrationID != "" {
					return server.IntegrationID, nil
				}
			case "failed":
				return "", errors.New("OpenCode could not connect to the MCP server")
			}
		}
	}
	return "", errors.New("timed out waiting for the MCP server")
}

func (s *gridSessionServer) connectMCP(ctx *CommandContext, endpoint *url.URL) error {
	id, err := s.waitMCP(ctx, false)
	if err != nil || id == "" {
		return err
	}
	path := "/api/integration/" + url.PathEscape(id)
	var integration struct {
		Methods []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"methods"`
	}
	if err := s.request(ctx, http.MethodGet, path, nil, &integration); err != nil {
		return err
	}
	var methodID string
	for _, m := range integration.Methods {
		if m.Type == "oauth" {
			methodID = m.ID
			break
		}
	}
	if methodID == "" {
		return errors.New("MCP server does not offer OAuth")
	}
	path += "/connect/oauth"
	var attempt struct {
		URL       string `json:"url"`
		AttemptID string `json:"attemptID"`
		Paste     bool   `json:"paste"`
	}
	if err := s.request(ctx, http.MethodPost, path, map[string]string{"methodID": methodID}, &attempt); err != nil {
		return err
	}
	if !attempt.Paste || attempt.AttemptID == "" {
		return errors.New("OpenCode does not support remote sign-in for this MCP server")
	}
	path += "/" + url.PathEscape(attempt.AttemptID)
	redirect, err := gridSessionMCPRedirect(ctx, endpoint, attempt.URL)
	if err != nil {
		cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = s.request(cancelCtx, http.MethodDelete, path, nil, nil)
		return err
	}
	// Despite the field name, OpenCode accepts the full redirect URL, as if it
	// had been pasted into its sign-in prompt. It handles the token exchange.
	if err := s.request(ctx, http.MethodPost, path+"/complete", map[string]string{"code": redirect}, nil); err != nil {
		return err
	}
	_, err = s.waitMCP(ctx, true)
	return err
}

// The browser redirects to the laptop, not the sandbox. Listen only on loopback
// for this sign-in and pass the matching redirect back to the same OpenCode server.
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
