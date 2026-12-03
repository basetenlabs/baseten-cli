package cmd

import (
	"context"
	"fmt"
	"time"

	"charm.land/huh/v2"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

func init() {
	Register("org team create", commandOrgTeamCreate)
	Register("org team delete", commandOrgTeamDelete)
	Register("org team describe", commandOrgTeamDescribe)
	Register("org team list", commandOrgTeamList)
	Register("org team update", commandOrgTeamUpdate)
	Register("org team user add", commandOrgTeamUserAdd)
	Register("org team user describe", commandOrgTeamUserDescribe)
	Register("org team user list", commandOrgTeamUserList)
	Register("org team user remove", commandOrgTeamUserRemove)
	Register("org team user update", commandOrgTeamUserUpdate)
}

func commandOrgTeamList(ctx *CommandContext, flags *cmd.OrgTeamListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teams, err := cl.API().GetTeams(ctx, managementapi.GetV1TeamsParams{})
	if err != nil {
		return fmt.Errorf("listing teams: %w", err)
	}

	if ctx.JSON {
		ctx.OutputJSON(teams)
		return nil
	}
	if len(teams.Teams) == 0 {
		ctx.LogLine("No teams found.")
		return nil
	}
	rows := make([][]string, 0, len(teams.Teams))
	for _, t := range teams.Teams {
		def := ""
		if t.Default {
			def = "yes"
		}
		rows = append(rows, []string{t.Id, t.Name, def, t.CreatedAt.UTC().Format(time.RFC3339)})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"ID", "NAME", "DEFAULT", "CREATED"},
		Rows:    rows,
	})
	return nil
}

// orgTeamByRef fetches the team --team-id or --team-name names.
func orgTeamByRef(ctx context.Context, api *managementapi.Client, ref cmd.OrgTeamRefFlags) (*managementapi.Team, error) {
	if ref.TeamID == "" && ref.TeamName == "" {
		return nil, cmd.NewErrUsagef("--team-id or --team-name must not be empty")
	}
	if ref.TeamID != "" {
		team, err := api.GetTeamsTeamId(ctx, ref.TeamID)
		if err != nil {
			return nil, fmt.Errorf("fetch team %s: %w", ref.TeamID, err)
		}
		return team, nil
	}
	resp, err := api.GetTeams(ctx, managementapi.GetV1TeamsParams{Name: &ref.TeamName})
	if err != nil {
		return nil, fmt.Errorf("look up team %q: %w", ref.TeamName, err)
	}
	switch len(resp.Teams) {
	case 0:
		return nil, cmd.NewErrNotFound(fmt.Errorf("no team named %q", ref.TeamName))
	case 1:
		return &resp.Teams[0], nil
	}
	return nil, cmd.NewErrUsagef("multiple teams named %q; pass --team-id instead", ref.TeamName)
}

// orgTeamIDByRef is orgTeamByRef for callers that need only the ID, so
// --team-id costs no request.
func orgTeamIDByRef(ctx context.Context, api *managementapi.Client, ref cmd.OrgTeamRefFlags) (string, error) {
	if ref.TeamID != "" {
		return ref.TeamID, nil
	}
	team, err := orgTeamByRef(ctx, api, ref)
	if err != nil {
		return "", err
	}
	return team.Id, nil
}

func commandOrgTeamDescribe(ctx *CommandContext, flags *cmd.OrgTeamDescribeFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := orgTeamByRef(ctx, cl.API(), flags.OrgTeamRefFlags)
	if err != nil {
		return err
	}

	if ctx.JSON {
		ctx.OutputJSON(team)
		return nil
	}
	def := "no"
	if team.Default {
		def = "yes"
	}
	ctx.Outputf("ID:       %s\n", team.Id)
	ctx.Outputf("Name:     %s\n", team.Name)
	ctx.Outputf("Icon:     %s\n", deref(team.Icon))
	ctx.Outputf("Default:  %s\n", def)
	ctx.Outputf("Created:  %s\n", team.CreatedAt.UTC().Format(time.RFC3339))
	return nil
}

func commandOrgTeamCreate(ctx *CommandContext, flags *cmd.OrgTeamCreateFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	req := managementapi.CreateTeamRequest{Name: flags.Name}
	if flags.Icon != "" {
		req.Icon = &flags.Icon
	}
	team, err := cl.API().PostTeams(ctx, req)
	if err != nil {
		return fmt.Errorf("creating team: %w", err)
	}
	if ctx.JSON {
		ctx.OutputJSON(team)
		return nil
	}
	ctx.Logf("Created team %s\n", team.Name)
	ctx.OutputLine(team.Id)
	return nil
}

func commandOrgTeamUpdate(ctx *CommandContext, flags *cmd.OrgTeamUpdateFlags) error {
	req := managementapi.UpdateTeamRequest{Icon: flags.Icon.APIOptional()}
	if flags.NewName != "" {
		req.Name = &flags.NewName
	}
	if req == (managementapi.UpdateTeamRequest{}) {
		return cmd.NewErrUsagef("nothing to update; pass --new-name or --icon")
	}
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	id, err := orgTeamIDByRef(ctx, cl.API(), flags.OrgTeamRefFlags)
	if err != nil {
		return err
	}
	team, err := cl.API().PatchTeams(ctx, id, req)
	if err != nil {
		return fmt.Errorf("updating team %s: %w", id, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(team)
		return nil
	}
	ctx.Logf("Updated team %s\n", team.Name)
	return nil
}

func commandOrgTeamDelete(ctx *CommandContext, flags *cmd.OrgTeamDeleteFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	team, err := orgTeamByRef(ctx, cl.API(), flags.OrgTeamRefFlags)
	if err != nil {
		return err
	}

	if !flags.Yes {
		if !ctx.IsInteractive() {
			return cmd.NewErrUsagef("cannot confirm deletion: stdin is not a terminal; pass --yes to skip the prompt")
		}
		var typed string
		err := ctx.RunPrompt(huh.NewInput().
			Title(fmt.Sprintf("Type the team name %q to confirm deletion", team.Name)).
			Value(&typed))
		if err != nil {
			return err
		}
		if typed != team.Name {
			return fmt.Errorf("typed name %q does not match team name %q; deletion aborted", typed, team.Name)
		}
	}

	tomb, err := cl.API().DeleteTeams(ctx, team.Id)
	if err != nil {
		return fmt.Errorf("deleting team %s: %w", team.Id, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(tomb)
		return nil
	}
	ctx.Logf("Deleted team %s (%s)\n", tomb.Name, tomb.Id)
	return nil
}

// orgTeamUserIDByRef returns the ID of the user --user-id or --user-email names.
func orgTeamUserIDByRef(ctx context.Context, api *managementapi.Client, ref cmd.OrgTeamUserRefFlags) (string, error) {
	if ref.UserID == "" && ref.UserEmail == "" {
		return "", cmd.NewErrUsagef("--user-id or --user-email must not be empty")
	}
	if ref.UserID != "" {
		return ref.UserID, nil
	}
	user, err := orgUserByEmail(ctx, api, ref.UserEmail)
	if err != nil {
		return "", err
	}
	return user.UserId, nil
}

// orgTeamAndUserIDs resolves the team and user a team user command names.
func orgTeamAndUserIDs(ctx context.Context, api *managementapi.Client, team cmd.OrgTeamRefFlags, user cmd.OrgTeamUserRefFlags) (string, string, error) {
	teamID, err := orgTeamIDByRef(ctx, api, team)
	if err != nil {
		return "", "", err
	}
	userID, err := orgTeamUserIDByRef(ctx, api, user)
	if err != nil {
		return "", "", err
	}
	return teamID, userID, nil
}

// teamUserLabel names a user in a confirmation line: their email when they
// have one, else their ID.
func teamUserLabel(email *string, id string) string {
	if e := deref(email); e != "" {
		return e
	}
	return id
}

func directTeamRoleText(role *managementapi.TeamRole) string {
	if role == nil {
		return "-"
	}
	return enumFromAPIValue(string(*role))
}

func commandOrgTeamUserList(ctx *CommandContext, flags *cmd.OrgTeamUserListFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teamID, err := orgTeamIDByRef(ctx, cl.API(), flags.OrgTeamRefFlags)
	if err != nil {
		return err
	}

	var items []managementapi.TeamUser
	var params managementapi.GetV1TeamsTeamIdUsersParams
	if flags.DirectOnly {
		params.DirectOnly = &flags.DirectOnly
	}
	for {
		resp, err := cl.API().GetTeamsUsers(ctx, teamID, params)
		if err != nil {
			return fmt.Errorf("listing users of team %s: %w", teamID, err)
		}
		items = append(items, resp.Items...)
		if !resp.Pagination.HasMore || resp.Pagination.Cursor == nil {
			break
		}
		params.Cursor = resp.Pagination.Cursor
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.OrgTeamUserList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No team users found.")
		return nil
	}
	rows := make([][]string, 0, len(items))
	for _, u := range items {
		rows = append(rows, []string{
			u.UserId, deref(u.UserEmail), deref(u.UserName),
			directTeamRoleText(u.DirectTeamRole), enumFromAPIValue(string(u.EffectiveTeamRole)),
		})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"USER ID", "EMAIL", "NAME", "DIRECT TEAM ROLE", "EFFECTIVE TEAM ROLE"},
		Rows:    rows,
	})
	return nil
}

func commandOrgTeamUserDescribe(ctx *CommandContext, flags *cmd.OrgTeamUserDescribeFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teamID, userID, err := orgTeamAndUserIDs(ctx, cl.API(), flags.OrgTeamRefFlags, flags.OrgTeamUserRefFlags)
	if err != nil {
		return err
	}
	u, err := cl.API().GetTeamsUsersUserId(ctx, teamID, userID)
	if err != nil {
		return fmt.Errorf("describe user %s in team %s: %w", userID, teamID, err)
	}

	if ctx.JSON {
		ctx.OutputJSON(u)
		return nil
	}
	ctx.Outputf("User ID:              %s\n", u.UserId)
	ctx.Outputf("Email:                %s\n", deref(u.UserEmail))
	ctx.Outputf("Name:                 %s\n", deref(u.UserName))
	ctx.Outputf("Team ID:              %s\n", u.TeamId)
	ctx.Outputf("Team:                 %s\n", u.TeamName)
	ctx.Outputf("Direct Team Role:     %s\n", directTeamRoleText(u.DirectTeamRole))
	ctx.Outputf("Effective Team Role:  %s\n", enumFromAPIValue(string(u.EffectiveTeamRole)))
	return nil
}

func commandOrgTeamUserAdd(ctx *CommandContext, flags *cmd.OrgTeamUserAddFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teamID, userID, err := orgTeamAndUserIDs(ctx, cl.API(), flags.OrgTeamRefFlags, flags.OrgTeamUserRefFlags)
	if err != nil {
		return err
	}
	u, err := cl.API().PostTeamsUsers(ctx, teamID, managementapi.CreateTeamUserRequest{
		UserId:   userID,
		TeamRole: managementapi.TeamRole(enumToAPIValue(flags.TeamRole)),
	})
	if err != nil {
		return fmt.Errorf("adding user %s to team %s: %w", userID, teamID, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(u)
		return nil
	}
	ctx.Logf("Added %s to team %s as %s\n", teamUserLabel(u.UserEmail, u.UserId), u.TeamName, directTeamRoleText(u.DirectTeamRole))
	return nil
}

func commandOrgTeamUserUpdate(ctx *CommandContext, flags *cmd.OrgTeamUserUpdateFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teamID, userID, err := orgTeamAndUserIDs(ctx, cl.API(), flags.OrgTeamRefFlags, flags.OrgTeamUserRefFlags)
	if err != nil {
		return err
	}
	u, err := cl.API().PatchTeamsUsers(ctx, teamID, userID, managementapi.UpdateTeamUserRequest{
		TeamRole: managementapi.TeamRole(enumToAPIValue(flags.TeamRole)),
	})
	if err != nil {
		return fmt.Errorf("updating user %s in team %s: %w", userID, teamID, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(u)
		return nil
	}
	ctx.Logf("Set %s's team role in team %s to %s\n", teamUserLabel(u.UserEmail, u.UserId), u.TeamName, directTeamRoleText(u.DirectTeamRole))
	return nil
}

func commandOrgTeamUserRemove(ctx *CommandContext, flags *cmd.OrgTeamUserRemoveFlags) error {
	cl, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	teamID, userID, err := orgTeamAndUserIDs(ctx, cl.API(), flags.OrgTeamRefFlags, flags.OrgTeamUserRefFlags)
	if err != nil {
		return err
	}
	tomb, err := cl.API().DeleteTeamsUsers(ctx, teamID, userID)
	if err != nil {
		return fmt.Errorf("removing user %s from team %s: %w", userID, teamID, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(tomb)
		return nil
	}
	ctx.Logf("Removed %s from team %s\n", teamUserLabel(tomb.UserEmail, tomb.UserId), tomb.TeamName)
	return nil
}
