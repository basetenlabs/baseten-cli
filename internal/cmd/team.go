package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/basetenlabs/baseten-go/sandbox"
)

// ResolveTeam translates a --team flag value (team name or team ID) into a
// team ID by listing teams from the management API. Returns "" when input
// is "" so the server can route to the org's default team.
//
// An exact match on Id wins over a name match: this lets users always pass
// an ID without colliding with a same-spelled name.
func ResolveTeam(ctx context.Context, api *managementapi.Client, input string) (string, error) {
	if input == "" {
		return "", nil
	}
	team, err := ResolveTeamOrOnly(ctx, api, input)
	if err != nil {
		return "", err
	}
	return team.Id, nil
}

// ResolveTeamOrOnly is ResolveTeam for callers that also need the team's name. An
// empty input selects the only team there is; with several, the user has to say
// which, the CLI never picks one.
func ResolveTeamOrOnly(ctx context.Context, api *managementapi.Client, input string) (*managementapi.Team, error) {
	resp, err := api.GetTeams(ctx, managementapi.GetV1TeamsParams{})
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	if input == "" {
		switch len(resp.Teams) {
		case 1:
			return &resp.Teams[0], nil
		case 0:
			return nil, errors.New("no teams found")
		}
		names := make([]string, len(resp.Teams))
		for i, t := range resp.Teams {
			names[i] = strconv.Quote(t.Name)
		}
		return nil, cmd.NewErrUsagef("there are %d teams; pass --team with one of %s", len(resp.Teams), strings.Join(names, ", "))
	}
	return matchTeam(resp.Teams, input)
}

// ResolveTeams resolves repeated --team flag values (team names or IDs) into
// team IDs, listing teams once for all of them. Returns nil when none are given
// so the filter is omitted.
func ResolveTeams(ctx context.Context, api *managementapi.Client, inputs []string) (*[]string, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	resp, err := api.GetTeams(ctx, managementapi.GetV1TeamsParams{})
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	ids := make([]string, len(inputs))
	for i, input := range inputs {
		team, err := matchTeam(resp.Teams, input)
		if err != nil {
			return nil, err
		}
		ids[i] = team.Id
	}
	return &ids, nil
}

// matchTeam picks the team a name or ID refers to, preferring an exact ID match.
func matchTeam(teams []managementapi.Team, input string) (*managementapi.Team, error) {
	var found *managementapi.Team
	for i := range teams {
		t := &teams[i]
		switch {
		case t.Id == input:
			return t, nil
		case t.Name == input:
			if found != nil {
				return nil, fmt.Errorf("multiple teams named %q; pass the team ID instead", input)
			}
			found = t
		}
	}
	if found != nil {
		return found, nil
	}
	return nil, fmt.Errorf("no team matched %q", input)
}

// CallWithTeam runs call for the team a --team flag names, or with nil when the
// flag is empty so the server uses the caller's only team. When the caller
// belongs to several, the server says so: on a terminal the user picks one and
// call runs again with it, otherwise the error says to pass --team. Teams are
// only listed for the picker, and only when the error does not list them, so no
// request is spent on them for callers who have only one.
//
// Only the call that gets the error runs again, so call should make the
// command's first team-scoped request and nothing with side effects before it.
func CallWithTeam[T any](ctx *CommandContext, api *managementapi.Client, team string, call func(teamID *string) (T, error)) (T, error) {
	if team != "" {
		id, err := ResolveTeam(ctx, api, team)
		if err != nil {
			var zero T
			return zero, err
		}
		return call(&id)
	}
	out, err := call(nil)
	// Older servers send no details, and a body we can't decode leaves them
	// empty, so both return the error unchanged. The sandbox client parses
	// the body itself, so its details are re-encoded to decode the same way.
	var details struct {
		Reason string `json:"reason"`
		Teams  []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"teams"`
	}
	var mre *managementapi.ResponseError
	var sre *sandbox.APIError
	switch {
	case errors.As(err, &mre):
		body := struct {
			Details any `json:"details"`
		}{Details: &details}
		_ = json.Unmarshal([]byte(mre.Body), &body)
	case errors.As(err, &sre):
		raw, _ := json.Marshal(sre.Details)
		_ = json.Unmarshal(raw, &details)
	default:
		return out, err
	}
	if details.Reason != "AMBIGUOUS_TEAM" {
		return out, err
	}
	// Not every server lists the teams in the error.
	if !ctx.IsInteractive() {
		// The API error stays in the chain for --output json, but its raw body
		// stays out of the message.
		msg := "you belong to multiple teams; pass --team with a team name or ID from 'baseten org team list'"
		if len(details.Teams) > 0 {
			names := make([]string, len(details.Teams))
			for i, t := range details.Teams {
				names[i] = strconv.Quote(t.Name)
			}
			msg = fmt.Sprintf("you belong to %d teams; pass --team with one of %s", len(details.Teams), strings.Join(names, ", "))
		}
		return out, &cmd.ErrValidation{CommandErrorMeta: cmd.NewCommandErrorMeta(msg, err)}
	}
	var options []huh.Option[string]
	for _, t := range details.Teams {
		options = append(options, huh.NewOption(t.Name, t.ID))
	}
	// Not every server lists the teams in the error, so they are listed here.
	if len(options) == 0 {
		resp, listErr := api.GetTeams(ctx, managementapi.GetV1TeamsParams{})
		if listErr != nil {
			var zero T
			return zero, fmt.Errorf("list teams: %w", listErr)
		}
		for _, t := range resp.Teams {
			options = append(options, huh.NewOption(t.Name, t.Id))
		}
	}
	var chosen string
	if err := ctx.RunPrompt(huh.NewSelect[string]().Title("Use which team?").Options(options...).Value(&chosen)); err != nil {
		var zero T
		return zero, err
	}
	return call(&chosen)
}
