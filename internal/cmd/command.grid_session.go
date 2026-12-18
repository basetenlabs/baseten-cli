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
	"strings"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("grid session create", commandGridSessionCreate)
	Register("grid session connect", commandGridSessionConnect)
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

func commandGridSessionCreate(ctx *CommandContext, f *cmd.GridSessionCreateFlags) error {
	if !f.Yes {
		if err := ctx.ConfirmYesNo("Start a paid session? Anyone with shell access to the sandbox can use its credentials."); err != nil {
			return err
		}
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	session, err := CallWithTeam(ctx, cl.API(), f.Team, func(teamID *string) (cmd.GridSession, error) {
		body := struct {
			TeamID *string `json:"team_id,omitempty"`
			Name   string  `json:"name,omitempty"`
		}{TeamID: teamID, Name: f.Name}
		var session cmd.GridSession
		err := gridSessionRequest(ctx, cl.API(), http.MethodPost, "", body, &session)
		return session, err
	})
	if err != nil {
		return fmt.Errorf("creating Grid session: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(session)
		return nil
	}
	if _, tty := ctx.TerminalWidth(); !tty || !ctx.IsInteractive() {
		ctx.OutputLine(session.Name)
		return nil
	}
	ctx.Outputf("Open in terminal:\n  %s\n", gridSessionCommand(ctx, "connect", &session))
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
	for i := 0; session.Status == "STARTING"; i++ {
		if i == 600 {
			return fmt.Errorf("session %s is still starting; check 'baseten grid session list' before trying again", session.Name)
		}
		if i != 0 {
			if err := ctx.Sleep(2 * time.Second); err != nil {
				return err
			}
		}
		var current cmd.GridSession
		if err := gridSessionRequest(ctx, api, http.MethodGet, "/"+url.PathEscape(session.ID), nil, &current); err != nil {
			return fmt.Errorf("checking Grid session %s: %w", session.Name, err)
		}
		if current.ID != session.ID || current.TeamID != session.TeamID || current.Name != session.Name {
			return fmt.Errorf("identity of Grid session %s changed during setup", session.Name)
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
