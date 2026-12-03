package cmd

import (
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

const orgTeamPrereleaseNotice = "PRE-RELEASE: team management commands are not GA yet. " +
	"Their arguments, flags, and output may change.\n\n"

const orgTeamUnavailable = "Organizations without team management get not found."

const orgTeamRoleTemporary = "Temporary; may be removed once fine-grained access control is available."

const orgTeamUserReadsDeprecation = "May be deprecated later in favor of another way to look up a team's users."

const orgTeamRoleColumnsTemporary = "The team role fields are temporary and may be removed once fine-grained " +
	"access control is available."

// commandOrgTeam groups the `baseten org team` subcommands.
var commandOrgTeam = Command{
	Name:        "team",
	Summary:     "Manage teams",
	Description: "List, inspect, create, update and delete the teams in the organization, and manage their users.",
	Children: []Command{
		{
			Name:    "create",
			Summary: "Create a team (PRE-RELEASE)",
			Description: orgTeamPrereleaseNotice +
				"Create a team. Requires an organization admin, who has access to the new team " +
				"without being added to it. Creating a team isn't idempotent: if the command fails " +
				"with a timeout, run 'baseten org team describe --team <name>' before retrying. " +
				orgTeamUnavailable,
			Flags: OrgTeamCreateFlags{},
			Output: &CommandOutput[managementapi.Team]{
				TextDescription: "Prints the new team's ID on stdout, and \"Created team <name>\" on stderr.",
				Examples: []CommandExample{
					{
						Description: "Create a team.",
						Command:     "baseten org team create --name research",
					},
					{
						Description: "Create a team with an emoji icon.",
						Command:     "baseten org team create --name research --icon 🔬",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new team's ID.",
					Command:     "baseten org team create --name research --jq '.id'",
				},
			},
		},
		{
			Name:    "delete",
			Summary: "Delete a team (PRE-RELEASE)",
			Description: orgTeamPrereleaseNotice +
				"Delete a team, its inactive models, chains and training projects, its secrets and " +
				"service accounts, and revoke its team API keys. This can't be undone. Deactivate the " +
				"team's deployments and stop its training jobs first. The default team can't be " +
				"deleted. Requires an organization admin. Asks you to type the team's name to confirm " +
				"unless --yes is passed. " + orgTeamUnavailable,
			Flags: OrgTeamDeleteFlags{},
			Output: &CommandOutput[managementapi.TeamTombstone]{
				TextDescription: "Prints \"Deleted team <name> (<id>)\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Delete a team by name, confirming at the prompt.",
						Command:     "baseten org team delete --team research",
					},
					{
						Description: "Delete a team from a script.",
						Command:     "baseten org team delete --team <team> --yes",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the deleted team's ID.",
					Command:     "baseten org team delete --team <team> --yes --jq '.id'",
				},
			},
		},
		{
			Name:        "describe",
			Summary:     "Describe a team",
			Description: "Describe a single team by name or ID.",
			Flags:       OrgTeamDescribeFlags{},
			Output: &CommandOutput[managementapi.Team]{
				TextDescription: "Field-per-line summary of the team.",
				Examples: []CommandExample{
					{
						Description: "Describe a team by ID or name.",
						Command:     "baseten org team describe --team <team>",
					},
				},
				JQExample: CommandExample{
					Description: "Print the team's name.",
					Command:     "baseten org team describe --team <team> --jq '.name'",
				},
			},
		},
		{
			Name:        "list",
			Summary:     "List teams",
			Description: "List the teams in the organization.",
			Flags:       OrgTeamListFlags{},
			Output: &CommandOutput[managementapi.Teams]{
				TextDescription: "Table with columns: ID, NAME, DEFAULT, CREATED. When no teams " +
					"exist, prints \"No teams found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List all teams in the org.",
						Command:     "baseten org team list",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the team names.",
					Command:     "baseten org team list --jq '.teams[].name'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a team (PRE-RELEASE)",
			Description: orgTeamPrereleaseNotice +
				"Rename a team or change its icon. Renaming a team keeps its ID. Requires an " +
				"organization admin. " + orgTeamUnavailable,
			Flags: OrgTeamUpdateFlags{},
			Output: &CommandOutput[managementapi.Team]{
				TextDescription: "Prints \"Updated team <name>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Rename a team.",
						Command:     "baseten org team update --team research --new-name applied-research",
					},
					{
						Description: "Clear a team's icon.",
						Command:     "baseten org team update --team research --icon ''",
					},
				},
				JQExample: CommandExample{
					Description: "Print the team's new name.",
					Command:     "baseten org team update --team <team> --new-name applied-research --jq '.name'",
				},
			},
		},
		{
			Name:    "user",
			Summary: "Manage a team's users (PRE-RELEASE)",
			Description: orgTeamPrereleaseNotice +
				"List a team's users and give, change or remove their team roles.",
			Children: []Command{
				{
					Name:    "add",
					Summary: "Add a user to a team (PRE-RELEASE)",
					Description: orgTeamPrereleaseNotice +
						"Give a user a team role. Fails when the user already has a team role on the team; " +
						"run 'baseten org team user update' to change it. Organization admins have access to " +
						"every team and can't be given a team role. Requires an organization admin. " +
						orgTeamRoleTemporary + " " + orgTeamUnavailable,
					Flags: OrgTeamUserAddFlags{},
					Output: &CommandOutput[managementapi.TeamUser]{
						TextDescription: "Prints \"Added <user> to team <team> as <team role>\" to stderr; no stdout output.",
						Examples: []CommandExample{
							{
								Description: "Add a user to a team by email.",
								Command:     "baseten org team user add --team research --user-email ada@example.com --team-role team-member",
							},
						},
						JQExample: CommandExample{
							Description: "Print the user's team role.",
							CommandLines: []string{
								"baseten org team user add --team <team> --user-id <user>",
								"--team-role team-viewer --jq '.direct_team_role'",
							},
						},
					},
				},
				{
					Name:    "describe",
					Summary: "Describe a user's team roles (PRE-RELEASE)",
					Description: orgTeamPrereleaseNotice +
						"Describe the team role a user was given and the one that applies to them. Fails " +
						"when the user has no access to the team. " + orgTeamUserReadsDeprecation + " " + orgTeamUnavailable,
					Flags: OrgTeamUserDescribeFlags{},
					Output: &CommandOutput[managementapi.TeamUser]{
						TextDescription: "Field-per-line summary of the user's team roles. " + orgTeamRoleColumnsTemporary,
						Examples: []CommandExample{
							{
								Description: "Describe a user's team roles by email.",
								Command:     "baseten org team user describe --team research --user-email ada@example.com",
							},
						},
						JQExample: CommandExample{
							Description: "Print the team role that applies to the user.",
							Command:     "baseten org team user describe --team <team> --user-id <user> --jq '.effective_team_role'",
						},
					},
				},
				{
					Name:    "list",
					Summary: "List a team's users (PRE-RELEASE)",
					Description: orgTeamPrereleaseNotice +
						"List the users with access to a team and their team roles, including users whose " +
						"access comes only from a directory group or from being an organization admin. " +
						"Service accounts and invited users aren't listed. " + orgTeamUserReadsDeprecation + " " + orgTeamUnavailable,
					Flags: OrgTeamUserListFlags{},
					Output: &CommandOutput[OrgTeamUserList]{
						TextDescription: "Table with columns: USER ID, EMAIL, NAME, DIRECT TEAM ROLE (the team " +
							"role the user was given, or - for none), EFFECTIVE TEAM ROLE (the one that applies, " +
							"or admin for an organization admin). When none exist, prints \"No team users found.\" " +
							"to stderr. " + orgTeamRoleColumnsTemporary,
						Examples: []CommandExample{
							{
								Description: "List a team's users.",
								Command:     "baseten org team user list --team research",
							},
							{
								Description: "List only the users given a team role.",
								Command:     "baseten org team user list --team research --direct-only",
							},
						},
						JQExample: CommandExample{
							Description: "Print the emails of the users given a team role.",
							Command:     "baseten org team user list --team research --direct-only --jq '.items[].user_email'",
						},
					},
				},
				{
					Name:    "remove",
					Summary: "Remove a user from a team (PRE-RELEASE)",
					Description: orgTeamPrereleaseNotice +
						"Remove the team role a user was given, which removes them from the team, and " +
						"reassign their models, chains and training projects in the team to an organization " +
						"admin. Access through a directory group or from being an organization admin remains. " +
						"Fails when the user wasn't given a team role. Users can't be removed from the default " +
						"team. Requires an organization admin. " + orgTeamRoleTemporary + " " + orgTeamUnavailable,
					Flags: OrgTeamUserRemoveFlags{},
					Output: &CommandOutput[managementapi.TeamUserTombstone]{
						TextDescription: "Prints \"Removed <user> from team <team>\" to stderr; no stdout output.",
						Examples: []CommandExample{
							{
								Description: "Remove a user from a team by email.",
								Command:     "baseten org team user remove --team research --user-email ada@example.com",
							},
						},
						JQExample: CommandExample{
							Description: "Print the removed user's ID.",
							Command:     "baseten org team user remove --team <team> --user-email ada@example.com --jq '.user_id'",
						},
					},
				},
				{
					Name:    "update",
					Summary: "Change a user's team role (PRE-RELEASE)",
					Description: orgTeamPrereleaseNotice +
						"Replace the team role a user was given. Fails when the user wasn't given a team " +
						"role; run 'baseten org team user add' to give them one. Requires an organization " +
						"admin. " + orgTeamRoleTemporary + " " + orgTeamUnavailable,
					Flags: OrgTeamUserUpdateFlags{},
					Output: &CommandOutput[managementapi.TeamUser]{
						TextDescription: "Prints \"Set <user>'s team role in team <team> to <team role>\" to stderr; no stdout output.",
						Examples: []CommandExample{
							{
								Description: "Make a user a team admin.",
								CommandLines: []string{
									"baseten org team user update --team research --user-email ada@example.com",
									"--team-role team-admin",
								},
							},
						},
						JQExample: CommandExample{
							Description: "Print the user's new team role.",
							CommandLines: []string{
								"baseten org team user update --team <team> --user-id <user>",
								"--team-role team-viewer --jq '.direct_team_role'",
							},
						},
					},
				},
			},
		},
	},
}

// OrgTeamUserList is the JSON output of `baseten org team user list`: the
// users aggregated across all pages.
type OrgTeamUserList struct {
	Items []managementapi.TeamUser `json:"items"`
}

// OrgTeamRefFlags picks one team.
type OrgTeamRefFlags struct {
	Team string `flag:"team" desc:"Team name or ID. Run 'baseten org team list' to see teams." required:"true"`
}

// OrgTeamUserRefFlags picks one user.
type OrgTeamUserRefFlags struct {
	UserID    string `flag:"user-id" desc:"User ID." oneof:"user-ref"`
	UserEmail string `flag:"user-email" desc:"User email." oneof:"user-ref"`
}

type OrgTeamListFlags struct {
	CommandFlags
}

type OrgTeamDescribeFlags struct {
	CommandFlags

	Team string `flag:"team" desc:"Team name or ID. Run 'baseten org team list' to see teams." oneof:"team-ref"`
	// TeamID and TeamName are the spellings released before --team.
	TeamID   string `flag:"team-id" hidden:"true" desc:"Deprecated spelling of --team for a team ID." oneof:"team-ref"`
	TeamName string `flag:"team-name" hidden:"true" desc:"Deprecated spelling of --team for a team name." oneof:"team-ref"`
}

type OrgTeamCreateFlags struct {
	CommandFlags

	Name string `flag:"name" desc:"Name, unique in the organization." required:"true"`
	Icon string `flag:"icon" desc:"Emoji icon, up to 10 characters."`
}

type OrgTeamUpdateFlags struct {
	CommandFlags
	OrgTeamRefFlags

	NewName string               `flag:"new-name" desc:"New name, unique in the organization."`
	Icon    OptionalFlag[string] `flag:"icon" desc:"New emoji icon, up to 10 characters. Pass an empty string to clear it."`
}

type OrgTeamDeleteFlags struct {
	CommandFlags
	OrgTeamRefFlags

	Yes bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}

type OrgTeamUserListFlags struct {
	CommandFlags
	OrgTeamRefFlags

	DirectOnly bool `flag:"direct-only" desc:"Only list users given a team role on this team, leaving out users whose access comes only from a directory group or from being an organization admin."`
}

type OrgTeamUserDescribeFlags struct {
	CommandFlags
	OrgTeamRefFlags
	OrgTeamUserRefFlags
}

type OrgTeamUserAddFlags struct {
	CommandFlags
	OrgTeamRefFlags
	OrgTeamUserRefFlags

	TeamRole string `flag:"team-role" desc:"Team role to give the user." required:"true" enum:"team-viewer,team-member,team-admin"`
}

type OrgTeamUserUpdateFlags struct {
	CommandFlags
	OrgTeamRefFlags
	OrgTeamUserRefFlags

	TeamRole string `flag:"team-role" desc:"New team role." required:"true" enum:"team-viewer,team-member,team-admin"`
}

type OrgTeamUserRemoveFlags struct {
	CommandFlags
	OrgTeamRefFlags
	OrgTeamUserRefFlags
}
