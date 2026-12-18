package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("grid session create", commandGridSessionCreate)
	Register("grid session connect", commandGridSessionConnect)
	Register("grid session pair", commandGridSessionPair)
	Register("grid session list", commandGridSessionList)
	Register("grid session delete", commandGridSessionDelete)
}

// Grid sessions aren't in the generated management client yet. Use its authenticated
// transport and response errors so team selection and CLI exit codes work as usual.
func gridSessionRequest(ctx context.Context, api *managementapi.Client, method, suffix string, body, out any) error {
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, api.BaseURL+"/v1/grid/sessions"+suffix, input)
	if err != nil {
		return err
	}
	for k, values := range api.Headers {
		for _, value := range values {
			req.Header.Add(k, value)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := api.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return &managementapi.ResponseError{StatusCode: resp.StatusCode, Body: string(data)}
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		return fmt.Errorf("unexpected content type %q, expected application/json", ct)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

var gridSessionRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9._-]+$`)

func commandGridSessionCreate(ctx *CommandContext, f *cmd.GridSessionCreateFlags) error {
	for _, repo := range f.GitHubRepo {
		if !gridSessionRepo.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
			return cmd.NewErrUsagef("--github-repo must be OWNER/REPO")
		}
	}
	var endpoint *url.URL
	if f.MCPURL != "" {
		u, err := url.Parse(f.MCPURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(f.MCPURL, " {}?#") {
			return cmd.NewErrUsagef("--mcp-url must be an HTTPS URL without credentials, query parameters or fragments")
		}
		if u.Port() != "" {
			if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
				return cmd.NewErrUsagef("--mcp-url port must be between 1 and 65535")
			}
		}
		endpoint = u
	}
	_, tty := ctx.TerminalWidth()
	interactive := tty && ctx.IsInteractive() && !ctx.JSON
	if !f.Yes {
		question := "Start a paid session? Anyone with shell access to the sandbox can use its credentials."
		if interactive {
			question += " This creates a public, password-protected browser preview."
		}
		if err := ctx.ConfirmYesNo(question); err != nil {
			return err
		}
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	session, err := CallWithTeam(ctx, cl.API(), f.Team, func(teamID *string) (cmd.GridSession, error) {
		body := struct {
			TeamID      *string  `json:"team_id,omitempty"`
			Name        string   `json:"name,omitempty"`
			GitHubRepos []string `json:"github_repos,omitempty"`
			MCPURL      string   `json:"mcp_url,omitempty"`
		}{
			TeamID:      teamID,
			Name:        f.Name,
			GitHubRepos: f.GitHubRepo,
			MCPURL:      f.MCPURL,
		}
		var session cmd.GridSession
		err := gridSessionRequest(ctx, cl.API(), http.MethodPost, "", body, &session)
		return session, err
	})
	if err != nil {
		return fmt.Errorf("creating Grid session: %w", err)
	}
	if !interactive && len(f.GitHubRepo) > 0 && session.Status == "STARTING" {
		ctx.Logf("To finish GitHub sign-in, run in a terminal: %s\n", gridSessionCommand(ctx, "connect", &session))
	}
	if ctx.JSON {
		ctx.OutputJSON(session)
		return nil
	}
	if !interactive {
		ctx.OutputLine(session.Name)
		return nil
	}
	ctx.Logf("Created session %s. To delete it: %s\n", session.Name, gridSessionCommand(ctx, "delete", &session))
	if err := gridSessionWait(ctx, cl.API(), &session); err != nil {
		return err
	}
	ctx.Outputf("Open in terminal:\n  %s\n", gridSessionCommand(ctx, "connect", &session))
	if endpoint != nil {
		server, err := gridSessionOpenCode(ctx, cl, &session)
		if err == nil {
			err = server.connectMCP(ctx, endpoint)
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			ctx.Warnf("MCP setup failed: %v. The session is running; finish sign-in in OpenCode's MCP panel.", err)
		} else {
			ctx.LogLine("MCP connected.")
		}
	}
	link, err := gridSessionPair(ctx, cl.API(), &session)
	if err != nil {
		// Session creation succeeded. A failed preview must not prompt a second create.
		ctx.Warn("Could not create a browser link. The terminal connection is still available.")
	} else {
		ctx.Outputf("\nOpen in browser (one use, %d seconds; keep private):\n  %s\n", link.ExpiresIn, link.PairingURL)
	}
	ctx.Outputf("\nNew link or phone pairing:\n  %s\n", gridSessionCommand(ctx, "pair", &session))
	return nil
}

func gridSessionCommand(ctx *CommandContext, action string, session *cmd.GridSession) string {
	args := []string{os.Args[0], "grid", "session", action, "--name", session.Name, "--team", session.TeamID}
	if profile := ctx.authInfo.profileFlag; profile != "" {
		args = append(args, "--profile", profile)
	}
	command, _ := sandboxCommandLine(args)
	return command
}

func gridSessionWait(ctx *CommandContext, api *managementapi.Client, session *cmd.GridSession) error {
	if session.Status == "STARTING" {
		ctx.Logf("Waiting for Grid session %s…\n", session.Name)
	}
	var lastCode string
	for i := 0; session.Status == "STARTING"; i++ {
		if i == 600 {
			return fmt.Errorf("session %s is still starting; check 'baseten grid session list' before trying again", session.Name)
		}
		if i != 0 {
			if err := ctx.Sleep(2 * time.Second); err != nil {
				return err
			}
		}
		// The device code belongs only in the interactive sign-in prompt,
		// never in session listings or structured command output.
		var current struct {
			cmd.GridSession
			GitHubDeviceCode string `json:"github_device_code"`
		}
		if err := gridSessionRequest(ctx, api, http.MethodGet, "/"+url.PathEscape(session.ID), nil, &current); err != nil {
			return fmt.Errorf("checking Grid session %s: %w", session.Name, err)
		}
		if current.ID != session.ID || current.TeamID != session.TeamID || current.Name != session.Name {
			return fmt.Errorf("identity of Grid session %s changed during setup", session.Name)
		}
		if code := current.GitHubDeviceCode; current.Status == "STARTING" && code != "" && code != lastCode {
			if _, tty := ctx.TerminalWidth(); !tty || !ctx.IsInteractive() || ctx.JSON {
				return fmt.Errorf("GitHub sign-in pending; run in a terminal: %s", gridSessionCommand(ctx, "connect", session))
			}
			if !gridSessionIdentifier.MatchString(code) {
				return fmt.Errorf("invalid GitHub device code")
			}
			ctx.Logf("Open https://github.com/login/device and enter %s\nWaiting for GitHub authorization…\n", code)
			lastCode = code
		}
		session.Status = current.Status
	}
	if session.Status != "RUNNING" {
		return fmt.Errorf("Grid session %s is %s, not running", session.Name, session.Status)
	}
	return nil
}

func gridSessionList(ctx *CommandContext, api *managementapi.Client, team, name string) ([]cmd.GridSession, error) {
	return CallWithTeam(ctx, api, team, func(teamID *string) ([]cmd.GridSession, error) {
		q := url.Values{}
		if teamID != nil {
			q.Set("team_id", *teamID)
		}
		if name != "" {
			q.Set("name", name)
		}
		var sessions cmd.GridSessionList
		err := gridSessionRequest(ctx, api, http.MethodGet, "?"+q.Encode(), nil, &sessions)
		return sessions.Items, err
	})
}

func commandGridSessionList(ctx *CommandContext, f *cmd.GridSessionListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	items, err := gridSessionList(ctx, cl.API(), f.Team, "")
	if err != nil {
		return fmt.Errorf("listing Grid sessions: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.GridSessionList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No Grid sessions found.")
		return nil
	}
	var rows [][]string
	for _, s := range items {
		rows = append(rows, []string{s.Name, s.Status, sandboxFormatTime(s.ExpiresAt)})
	}
	ctx.OutputTable(TableOutput{Headers: []string{"NAME", "STATUS", "EXPIRES"}, Rows: rows})
	return nil
}

func gridSessionByName(ctx *CommandContext, api *managementapi.Client, f cmd.GridSessionRefFlags) (*cmd.GridSession, error) {
	if f.Name == "" {
		return nil, cmd.NewErrUsagef("--name must not be empty")
	}
	items, err := gridSessionList(ctx, api, f.Team, f.Name)
	if err != nil {
		return nil, fmt.Errorf("looking up Grid session %q: %w", f.Name, err)
	}
	if len(items) == 0 {
		return nil, cmd.NewErrNotFound(fmt.Errorf("Grid session %q not found", f.Name))
	}
	if len(items) != 1 || items[0].Name != f.Name || items[0].ID == "" {
		return nil, fmt.Errorf("expected one exact match for Grid session %q", f.Name)
	}
	return &items[0], nil
}

func commandGridSessionDelete(ctx *CommandContext, f *cmd.GridSessionDeleteFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	session, err := gridSessionByName(ctx, cl.API(), f.GridSessionRefFlags)
	if err != nil {
		return err
	}
	if !f.Yes {
		if err := ctx.ConfirmYesNo(fmt.Sprintf("Delete session %q in %s, including its files and chats?", session.Name, session.TeamName)); err != nil {
			return err
		}
	}
	var deleted cmd.GridSessionTombstone
	if err := gridSessionRequest(ctx, cl.API(), http.MethodDelete, "/"+url.PathEscape(session.ID), nil, &deleted); err != nil {
		return fmt.Errorf("deleting Grid session: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(deleted)
	} else {
		ctx.Logf("Deleted Grid session %s.\n", session.Name)
	}
	return nil
}

func gridSessionPair(ctx *CommandContext, api *managementapi.Client, session *cmd.GridSession) (*cmd.GridSessionLink, error) {
	var link cmd.GridSessionLink
	if err := gridSessionRequest(ctx, api, http.MethodPost, "/"+url.PathEscape(session.ID)+"/pair", nil, &link); err != nil {
		return nil, fmt.Errorf("pairing Grid session: %w", err)
	}
	u, err := url.Parse(link.PairingURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || link.ExpiresIn <= 0 {
		return nil, fmt.Errorf("invalid pairing link for Grid session %s", session.Name)
	}
	return &link, nil
}

func commandGridSessionPair(ctx *CommandContext, f *cmd.GridSessionRefFlags) error {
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
	link, err := gridSessionPair(ctx, cl.API(), session)
	if err != nil {
		return err
	}
	if ctx.JSON {
		ctx.OutputJSON(link)
	} else {
		ctx.Logf("This link works once within %d seconds. Keep it private.\n", link.ExpiresIn)
		ctx.OutputLine(link.PairingURL)
		gridSessionQR(ctx, link.PairingURL)
	}
	return nil
}
