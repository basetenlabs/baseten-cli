package cmd

import (
	"time"

	"github.com/basetenlabs/baseten-go/client/managementapi"
)

const gridPrereleaseNotice = "PRE-RELEASE: Grid commands are not GA yet. " +
	"Their arguments, flags, and output may change.\n\n"

// OAuthLoginGrid is the login from `baseten grid login`. Its sessions outlast
// the standard login's, but Baseten accepts its tokens only for what harnesses
// need: minting Grid tokens and reading routes, connections, teams and team
// settings.
var OAuthLoginGrid = OAuthLogin{ClientID: "baseten-cli-long-lived", Name: "grid", Command: "baseten grid login"}

var commandGrid = Command{
	Name:        "grid",
	Summary:     "Manage Baseten Grid (PRE-RELEASE)",
	Description: "Configure harness integrations and manage routes with Baseten Grid. These commands are pre-release; their arguments, flags, and output may change.",
	Children: []Command{
		{
			Name:    "setup",
			Summary: "Set up harness authentication and configuration (PRE-RELEASE)",
			Description: gridPrereleaseNotice +
				"Configure installed harnesses with your team's routes and a Grid API key.\n\n" +
				"Setup offers a picker of installed harnesses when --harness is omitted. Repeat --harness to select several. " +
				"The claude harness configures Claude Code and, when the app is installed, Claude Desktop. " +
				"The team's routes with model metadata are added to each harness's model picker, replacing it. Claude Code and Claude Desktop list the routes that serve " +
				"the Anthropic Messages API, and Codex lists the routes that serve the OpenAI Responses API. The first listed route is the primary route unless --primary-route-id is set. " +
				"Use 'baseten grid route list' to find route IDs; harness configurations use the corresponding route names.\n\n" +
				"Setup sets Grid as the gateway in each harness's settings, replacing the model and endpoint settings it manages; 'baseten grid teardown' removes them but does not restore previous values. Running setup again refreshes them. Use --dry-run to see each change first. " +
				"The Grid API key is created on first setup and reused afterward. With --use-session-credential, the session's API key is installed instead and never created or deleted by this CLI. " +
				"Setup records its team and options so 'grid sync' can replay them. Restart the harness after setup. " +
				"For Codex, setup also signs Codex out of ChatGPT and turns off ChatGPT login while Grid is set up, unless you answer No or pass --keep-chatgpt-login, and restarts Codex's background server if one is running, asking first when Codex sessions are attached to it. " +
				"For OpenCode, setup writes OpenCode 2's native settings format unless the file has V1 settings or an OpenCode 1 install is present; when using the native format and all OpenCode installs are 2.5.1 or newer, setup configures a command identity running 'baseten grid token' instead of a long-lived Grid API key. " +
				"For Oh My Pi (omp), setup adds the baseten-harness provider to models.yml and sets modelRoles.default in config.yml if unset. Use --primary-route-id to switch from another provider. The background route sets modelRoles.tiny for titles and summaries. Use --background-route-id to replace an existing tiny model. Other roles, including smol, are left alone. Each omp profile uses one team. Run setup again with --team to change just that profile. " +
				"For Claude Desktop, setup adds a config to the app's third-party config library and switches the app to third-party mode; quit and reopen the app to load it.\n\n" +
				"Setup also adds a served-model indicator for intelligent routes in Claude Code, Pi, and OpenCode 2. " +
				"To turn it off, set BASETEN_CLAUDE_SERVED_MODEL, BASETEN_PI_SERVED_MODEL, or BASETEN_OPENCODE_SERVED_MODEL to 0.\n\n" +
				"With --git-context, setup makes each harness add the git origin URL, branch, and commit to the session context when a session starts inside a git repository. This is used for training an improved custom router.\n\n" +
				"With --claude-extended-prompt-cache, setup gives Claude Code's main conversation a 1-hour prompt cache, while subagents and background requests keep 5 minutes. One-hour cache writes cost more than five-minute ones.\n\n" +
				"Setup uses a separate, longer-lasting login for Grid, and logs in with the browser when it is missing.",
			Flags:               GridSetupFlags{},
			OAuthLoginsOverride: []OAuthLogin{OAuthLoginGrid},
			Output: &CommandOutput[GridPlanList]{
				TextDescription: "Which harnesses were set up and what to restart. --dry-run lists each setting setup will add, update or remove and stops; --verbose lists the same changes before asking to apply.",
				Examples: []CommandExample{
					{
						Description: "Configure installed harnesses interactively.",
						Command:     "baseten grid setup",
					},
					{
						Description: "Preview Oh My Pi's model catalog and default route.",
						Command:     "baseten grid setup --harness omp --dry-run",
					},
					{
						Description: "Install a pre-minted key from the environment instead of creating one.",
						Command:     "baseten grid setup --harness claude --use-session-credential --yes",
					},
					{
						Description: "Preview configuration for one harness.",
						CommandLines: []string{
							"baseten grid setup --harness claude",
							"--primary-route-id <route-id> --dry-run",
						},
					},
					{
						Description: "Apply a configuration without prompting.",
						CommandLines: []string{
							"baseten grid setup --harness codex",
							"--team <team> --primary-route-id <route-id> --yes",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print the configuration file paths.",
					Command:     "baseten grid setup --harness claude --dry-run --jq '.items[].config'",
				},
			},
		},
		{
			Name:    "sync",
			Summary: "Refresh configured harnesses with their recorded setup (PRE-RELEASE)",
			Description: gridPrereleaseNotice +
				"Reapply the setup of every harness configured on this machine, using the team, location, and options recorded by its last 'grid setup'. " +
				"Sync takes no harness selection: to change which harnesses are configured or their other options, run 'grid setup' or 'grid teardown'. " +
				"Stored routes the team has removed fall back to their defaults with a warning. Only harnesses whose record matches the current profile are synced, " +
				"and a machine with no record needs 'grid setup' first. Harnesses set up with --use-session-credential re-resolve the session's API key; " +
				"when it is unavailable, sync errors instead of creating a replacement.\n\n" +
				"Using --hide-served-model-indicator, --git-context, and --claude-extended-prompt-cache overrides the flags set in previous harness configurations.\n" +
				"When nothing changes, sync does nothing and exits 0, so it is safe to run from a schedule; pass --yes to skip the prompt when changes are found. " +
				"For Codex, sync restarts the app-server daemon like setup does, asking first when sessions are attached unless --yes is passed; an in-progress turn is interrupted, " +
				"and thread history is preserved. A declined or failed restart is retried on the next sync.\n\n" +
				"Sync uses a separate, longer-lasting login for Grid, and logs in with the browser when it is missing.",
			Flags:               GridSyncFlags{},
			OAuthLoginsOverride: []OAuthLogin{OAuthLoginGrid},
			Output: &CommandOutput[GridPlanList]{
				TextDescription: "The refreshed configuration of each harness, like setup. --dry-run lists each setting sync will add, update or remove and stops; --verbose lists the same changes before asking to apply.",
				Examples: []CommandExample{
					{
						Description: "Refresh every configured harness, as a scheduled run does.",
						Command:     "baseten grid sync --yes",
					},
					{
						Description: "Preview what a sync would change.",
						Command:     "baseten grid sync --dry-run",
					},
				},
				JQExample: CommandExample{
					Description: "Print the configuration files a sync would change.",
					Command:     "baseten grid sync --dry-run --jq '.items[] | select(.changed) | .config'",
				},
			},
		},
		{
			Name:    "login",
			Summary: "Log in for Grid harnesses (PRE-RELEASE)",
			Description: gridPrereleaseNotice +
				"Log in to Baseten Grid via browser (OAuth device flow), so that harnesses stay logged in.\n\n" +
				"This login is used by 'grid setup', 'grid sync' and the harnesses themselves; setup and sync log in on their own when it is missing. " +
				"It is separate from 'baseten auth login', which other commands still need, and 'baseten auth logout' removes both.\n\n" +
				"The login is stored on the current profile, or the one --profile names. " +
				"With no profile, a new one named after your email is created and becomes current unless --no-switch is passed.",
			Flags: GridLoginFlags{},
			Output: &CommandOutput[AuthLoginResult]{
				TextDescription: "Prints \"Logged in to Grid as <email> (<workspace>) as profile <profile>\" to stdout on success.",
				Examples: []CommandExample{
					{
						Description: "Log in for Grid.",
						Command:     "baseten grid login",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the profile name.",
					Command:     "baseten grid login --jq '.profile'",
				},
			},
		},
		{
			Name:    "status",
			Summary: "Inspect local harness configuration (PRE-RELEASE)",
			Description: gridPrereleaseNotice +
				"Show the installed versions, configuration path, and configured routes of each harness. " +
				"A harness installed both as a CLI and as a desktop app lists both versions; they share one configuration file. " +
				"Without --harness, shows every harness configured at its default path. Status reads local files only, " +
				"so it works after the harness is uninstalled, but it doesn't check the key or live routes. Rerun setup to refresh routes.",
			Flags: GridStatusFlags{},
			Output: &CommandOutput[GridStatusList]{
				TextDescription: "Local configuration and configured routes. Use --verbose for setting names.",
				Examples: []CommandExample{
					{
						Description: "Inspect Codex configuration.",
						Command:     "baseten grid status --harness codex",
					},
				},
				JQExample: CommandExample{
					Description: "Print each harness's state.",
					Command:     "baseten grid status --jq '.items[] | {harness, state}'",
				},
			},
		},
		{
			Name:    "teardown",
			Summary: "Remove Grid from harnesses (PRE-RELEASE)",
			Description: gridPrereleaseNotice +
				"Remove Grid's settings so the harness's own defaults apply. Previous values are not restored, " +
				"and unrelated settings are kept. Without --harness, removes Grid from every harness set up at its default path. " +
				"It also removes the served-model status line, Stop hook, extension, or plugin and the git context hook, plugin, or extension that setup added, and keeps your own.\n\n" +
				"Teardown also deletes the Grid API key the removed harnesses use, once no other harness on this machine uses it, " +
				"except a key installed with --use-session-credential, whose lifecycle this CLI does not own. " +
				"It forgets the recorded setup so 'grid sync' no longer refreshes the removed harnesses. " +
				"It works after the harness is uninstalled. For Codex, teardown re-enables ChatGPT login and restarts Codex's background server if one is running, asking first when Codex sessions are attached to it. Run 'codex login' to sign back in. " +
				"For Claude Desktop, teardown switches the app back to its own login and removes Grid's config from the library.",
			Flags: GridTeardownFlags{},
			Output: &CommandOutput[GridPlanList]{
				TextDescription: "The settings removed from each harness. Use --verbose for configuration paths and setting names.",
				Examples: []CommandExample{
					{
						Description: "Preview removal.",
						Command:     "baseten grid teardown --harness codex --dry-run",
					},
					{
						Description: "Remove integration settings without prompting.",
						Command:     "baseten grid teardown --harness codex --yes",
					},
				},
				JQExample: CommandExample{
					Description: "List the settings teardown would remove.",
					Command:     "baseten grid teardown --dry-run --jq '.items[].settings'",
				},
			},
		},
		commandGridRoute,
		{
			Name:    "team-settings",
			Summary: "Read and manage team Grid settings (PRE-RELEASE)",
			Children: []Command{
				{
					Name:        "describe",
					Summary:     "Show a team's harness defaults and spend limits (PRE-RELEASE)",
					Description: gridPrereleaseNotice + gridTeamDescription,
					Flags:       GridTeamSettingsDescribeFlags{},
					// Users with only the Grid login can see what their harnesses use.
					OAuthLoginsOverride: []OAuthLogin{OAuthLoginGrid, OAuthLoginDefault},
					Output: &CommandOutput[managementapi.GridTeamSettings]{
						TextDescription: "Team name, monthly spend limits, and a table of harness default routes and their sources.",
						Examples: []CommandExample{{
							Description: "Show your only team's settings.",
							Command:     "baseten grid team-settings describe",
						}},
						JQExample: CommandExample{
							Description: "Print the harness defaults.",
							Command:     "baseten grid team-settings describe --jq '.harness_defaults'",
						},
					},
				},
				{
					Name:    "update",
					Summary: "Update team harness defaults and spend limits (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Changes only supplied fields. Use --harness with --primary-route-id or --background-route-id to set route IDs; pass null to clear a role. " +
						"--clear-harness-defaults clears every harness's configured defaults. Spend limits are exact USD amounts; null removes a limit, and --clear-spend-limit removes both. " +
						"Requires team admin; changing the team-wide limit requires organization admin. " + gridTeamDescription,
					Flags: GridTeamSettingsUpdateFlags{},
					Output: &CommandOutput[managementapi.GridTeamSettings]{
						TextDescription: "The updated team settings, in the same format as describe.",
						Examples: []CommandExample{
							{
								Description: "Set the default monthly limit per member.",
								Command:     "baseten grid team-settings update --per-member-monthly-limit-usd 100",
							},
							{
								Description: "Set Codex's primary route.",
								CommandLines: []string{
									"baseten grid team-settings update",
									"--harness codex --primary-route-id <route-id>",
								},
							},
						},
						JQExample: CommandExample{
							Description: "Clear and print the team-wide limit.",
							CommandLines: []string{
								"baseten grid team-settings update --team-wide-monthly-limit-usd null",
								"--jq '.spend_limit'",
							},
						},
					},
				},
			},
		},
		{
			Name:    "user-settings",
			Summary: "Read and manage team members' Grid spend settings (PRE-RELEASE)",
			Children: []Command{
				{
					Name:        "list",
					Summary:     "List team members' spend settings (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Lists members across teams you administer; use --team to select one. Requires team admin or organization admin.",
					Flags:       GridUserSettingsListFlags{},
					Output: &CommandOutput[GridUserSettingsList]{
						TextDescription: "Table with USER, EMAIL, TEAM, MONTH SPEND, EFFECTIVE LIMIT, and BLOCKED BY columns. Lists all pages; empty results print a message to stderr.",
						Examples: []CommandExample{{
							Description: "List members' settings in a team.",
							Command:     "baseten grid user-settings list --team <team>",
						}},
						JQExample: CommandExample{
							Description: "Print each member's limits.",
							Command:     "baseten grid user-settings list --jq '.items[].spend_limit'",
						},
					},
				},
				{
					Name:        "describe",
					Summary:     "Show a user's spend settings in a team (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Defaults to your own settings (--user-id me). Reading other users requires team admin or organization admin. " + gridTeamDescription,
					Flags:       GridUserSettingsDescribeFlags{},
					Output: &CommandOutput[managementapi.GridTeamUserSettings]{
						TextDescription: "User ID, team name, monthly spend, standing and override limits, effective limit, and blocked status.",
						Examples: []CommandExample{{
							Description: "Show your own settings.",
							Command:     "baseten grid user-settings describe",
						}},
						JQExample: CommandExample{
							Description: "Print your effective monthly limit.",
							Command:     "baseten grid user-settings describe --jq '.spend_limit.effective'",
						},
					},
				},
				{
					Name:    "update",
					Summary: "Update a user's spend limits in a team (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Defaults to --user-id me. Requires team admin or organization admin, even when changing your own limits. " +
						"Omitted limits are unchanged; pass null to clear a limit. Amounts are exact USD strings. " + gridTeamDescription,
					Flags: GridUserSettingsUpdateFlags{},
					Output: &CommandOutput[managementapi.GridTeamUserSettings]{
						TextDescription: "The updated user settings, in the same format as describe.",
						Examples: []CommandExample{{
							Description: "Set a member's standing monthly limit.",
							CommandLines: []string{
								"baseten grid user-settings update --team <team> --user-id <id>",
								"--user-monthly-limit-usd 100",
							},
						}},
						JQExample: CommandExample{
							Description: "Clear and print your current-month override.",
							CommandLines: []string{
								"baseten grid user-settings update --month-override-usd null",
								"--jq '.spend_limit'",
							},
						},
					},
				},
			},
		},
		{
			Name:    "connection",
			Summary: "Manage provider connections (PRE-RELEASE)",
			Children: []Command{
				{
					Name:        "list",
					Summary:     "List provider connections (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "List connections across your teams; use --team to select one.",
					Flags:       GridConnectionListFlags{},
					// Users with only the Grid login can see what their harnesses use.
					OAuthLoginsOverride: []OAuthLogin{OAuthLoginGrid, OAuthLoginDefault},
					Output: &CommandOutput[GridConnectionList]{
						TextDescription: "Table with ID, TEAM, PROVIDER, and SECRET NAME columns. Lists all pages; secret values are never returned.",
						Examples: []CommandExample{{
							Description: "List connections across your teams.",
							Command:     "baseten grid connection list",
						}},
						JQExample: CommandExample{
							Description: "Print connection IDs.",
							Command:     "baseten grid connection list --jq '.items[].id'",
						},
					},
				},
				{
					Name:        "describe",
					Summary:     "Show a provider connection (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Show a connection by ID. Secret values are never returned.",
					Flags:       GridConnectionDescribeFlags{},
					Output: &CommandOutput[managementapi.GridConnection]{
						TextDescription: "Field-per-line summary with the connection's ID, team, provider, secret name, and timestamps.",
						Examples: []CommandExample{{
							Description: "Describe a connection.",
							Command:     "baseten grid connection describe --id <id>",
						}},
						JQExample: CommandExample{
							Description: "Print the connection's team.",
							Command:     "baseten grid connection describe --id <id> --jq '.team_name'",
						},
					},
				},
				{
					Name:        "create",
					Summary:     "Create a provider connection using an existing team secret (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "The secret must belong to the connection's team. Requires team admin. " + gridTeamDescription,
					Flags:       GridConnectionCreateFlags{},
					Output: &CommandOutput[managementapi.GridConnection]{
						TextDescription: "Confirmation on stderr; JSON contains the created connection.",
						Examples: []CommandExample{{
							Description: "Connect Anthropic using a team secret.",
							Command:     "baseten grid connection create --provider anthropic --secret-name <name>",
						}},
						JQExample: CommandExample{
							Description: "Print the new connection ID.",
							CommandLines: []string{
								"baseten grid connection create --provider openai --secret-name <name>",
								"--jq '.id'",
							},
						},
					},
				},
				{
					Name:        "update",
					Summary:     "Point a connection at another team secret (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Requires team admin. The provider must match the existing connection; provider and owning team cannot change.",
					Flags:       GridConnectionUpdateFlags{},
					Output: &CommandOutput[managementapi.GridConnection]{
						TextDescription: "Confirmation on stderr; JSON contains the updated connection.",
						Examples: []CommandExample{{
							Description: "Change the secret used by a connection.",
							CommandLines: []string{
								"baseten grid connection update --id <id>",
								"--provider anthropic --secret-name <name>",
							},
						}},
						JQExample: CommandExample{
							Description: "Print the updated secret metadata.",
							CommandLines: []string{
								"baseten grid connection update --id <id>",
								"--provider anthropic --secret-name <name> --jq '.config'",
							},
						},
					},
				},
				{
					Name:        "delete",
					Summary:     "Delete a provider connection (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Requires team admin. Leaves the referenced secret in place. Pass --yes to skip confirmation.",
					Flags:       GridConnectionDeleteFlags{},
					Output: &CommandOutput[managementapi.GridConnectionTombstone]{
						TextDescription: "Confirmation on stderr; JSON contains the deleted connection ID.",
						Examples: []CommandExample{{
							Description: "Delete a connection.",
							Command:     "baseten grid connection delete --id <id> --yes",
						}},
						JQExample: CommandExample{
							Description: "Print the deleted ID.",
							Command:     "baseten grid connection delete --id <id> --yes --jq '.id'",
						},
					},
				},
			},
		},
		{
			Name:    "token",
			Hidden:  true,
			Summary: "Print a short-lived Grid token",
			Description: "Print a Grid token for the team a harness was set up with, or the team --team names. " +
				"The token is scoped to you and the team and lasts four hours. It is replaced when fewer than 15 minutes remain. stdout is only the token.",
			Flags:               GridTokenFlags{},
			OAuthLoginsOverride: []OAuthLogin{OAuthLoginGrid, OAuthLoginDefault},
			Output: &CommandOutput[JSONUndefined]{
				JSONOutputUnimportant: true,
				TextDescription:       "The token followed by a newline, whatever --output says. On failure, nothing on stdout, the reason on stderr, and exit code 1.",
				Examples: []CommandExample{
					{
						Description: "Print the token Codex uses.",
						Command:     "baseten grid token --harness codex",
					},
				},
			},
		},
		{
			Name:    "claude-served-model",
			Hidden:  true,
			Summary: "Print the model that served Claude Code's latest response",
			Description: "Read the JSON payload Claude Code passes a status line or Stop hook on stdin, and print which model served the latest response in its transcript, " +
				"when that response was requested through one of the --intelligent-route routes, labeled with that route's display name. Otherwise print nothing. Always exits 0, since Claude Code shows any error to the user. " +
				"When BASETEN_CLAUDE_SERVED_MODEL is false, such as 0, print nothing without reading stdin; set it in Claude Code's settings env to turn the display off without rerunning setup.",
			Flags: GridClaudeServedModelFlags{},
			Output: &CommandOutput[JSONUndefined]{
				JSONOutputUnimportant: true,
				TextDescription:       "'<display name> → <model>', or with --hook a Claude Code hook JSON object with a systemMessage, whatever --output says. Nothing when the latest response is not from a router route.",
				Examples: []CommandExample{
					{
						Description: "Show the serving model in a Claude Code status line.",
						Command:     "baseten grid claude-served-model --intelligent-route 'acme/auto=Auto'",
					},
					{
						Description: "Show the serving model after each response from a Claude Code Stop hook.",
						Command:     "baseten grid claude-served-model --intelligent-route 'acme/auto=Auto' --hook",
					},
				},
			},
		},
		{
			Name:    "route-classifier",
			Summary: "Discover managed route classifiers (PRE-RELEASE)",
			Children: []Command{
				{
					Name:        "list",
					Summary:     "List route classifiers available to your organization (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Route classifiers are managed by Baseten. An intelligent route uses one to pick the model for each request.",
					Flags:       GridRouteClassifierListFlags{},
					Output: &CommandOutput[GridRouteClassifierList]{
						TextDescription: "Table with ID, NAME, TRADEOFFS, and DECIDABLE MODELS columns. TRADEOFFS is \"all\" when the route classifier supports every tradeoff. " +
							"Lists all pages; an empty catalog prints a message to stderr.",
						Examples: []CommandExample{{
							Description: "List available route classifiers.",
							Command:     "baseten grid route-classifier list",
						}},
						JQExample: CommandExample{
							Description: "Print route classifier IDs.",
							Command:     "baseten grid route-classifier list --jq '.items[].id'",
						},
					},
				},
				{
					Name:        "describe",
					Summary:     "Show a route classifier (PRE-RELEASE)",
					Description: gridPrereleaseNotice + "Show a route classifier by ID. Route classifiers are managed by Baseten.",
					Flags:       GridRouteClassifierDescribeFlags{},
					Output: &CommandOutput[managementapi.GridRouteClassifier]{
						TextDescription: "Field-per-line summary with the route classifier's ID, name, supported tradeoffs, and decidable models. " +
							"Tradeoffs is \"all\" when the route classifier supports every tradeoff.",
						Examples: []CommandExample{{
							Description: "Describe a route classifier.",
							Command:     "baseten grid route-classifier describe --id <id>",
						}},
						JQExample: CommandExample{
							Description: "Print the models the route classifier picks from.",
							Command:     "baseten grid route-classifier describe --id <id> --jq '.decidable_canonical_model_ids[]'",
						},
					},
				},
			},
		},
	},
}

type GridRouteClassifierList struct {
	Items []managementapi.GridRouteClassifier `json:"items"`
}

type GridRouteClassifierListFlags struct{ CommandFlags }

type GridRouteClassifierDescribeFlags struct {
	CommandFlags
	ID string `flag:"id" desc:"Route classifier ID." required:"true"`
}

const gridTeamDescription = "Omit --team to let the API select your only team; specify a team when you belong to several."

type GridTeamFlags struct {
	Team string `flag:"team" desc:"Team name or ID. Omit to use your only team; required when you belong to several."`
}

type GridTeamListFlags struct {
	Team string `flag:"team" desc:"Team name or ID. Omit to list across all accessible teams."`
}

type GridTeamSettingsDescribeFlags struct {
	CommandFlags
	GridTeamFlags
}

type GridTeamSettingsUpdateFlags struct {
	CommandFlags
	GridTeamFlags
	Harness                  string               `flag:"harness" desc:"Harness whose default route IDs to update." enum:"claude,codex,opencode,pi"`
	PrimaryRouteID           OptionalFlag[string] `flag:"primary-route-id" desc:"Primary route ID; null clears the configured default. Requires --harness." nullable:"true"`
	BackgroundRouteID        OptionalFlag[string] `flag:"background-route-id" desc:"Background route ID for Claude Code or OpenCode; null clears it. Requires --harness." nullable:"true"`
	ClearHarnessDefaults     bool                 `flag:"clear-harness-defaults" desc:"Clear all configured harness defaults. Cannot be combined with --harness or route flags."`
	ClearSpendLimit          bool                 `flag:"clear-spend-limit" desc:"Clear both team spend limits. Requires organization admin. Cannot be combined with --per-member-monthly-limit-usd or --team-wide-monthly-limit-usd."`
	PerMemberMonthlyLimitUSD OptionalFlag[string] `flag:"per-member-monthly-limit-usd" desc:"Default monthly USD limit per member; null removes it." nullable:"true"`
	TeamWideMonthlyLimitUSD  OptionalFlag[string] `flag:"team-wide-monthly-limit-usd" desc:"Team-wide monthly USD limit; null removes it. Requires organization admin." nullable:"true"`
}

type GridUserSettingsList struct {
	Items []managementapi.GridTeamUserSettings `json:"items"`
}

type GridUserSettingsListFlags struct {
	CommandFlags
	GridTeamListFlags
}

type GridUserSettingsUserFlags struct {
	User string `flag:"user-id" desc:"User ID, or me for yourself." default:"me"`
}

type GridUserSettingsDescribeFlags struct {
	CommandFlags
	GridTeamFlags
	GridUserSettingsUserFlags
}

type GridUserSettingsUpdateFlags struct {
	CommandFlags
	GridTeamFlags
	GridUserSettingsUserFlags
	UserMonthlyLimitUSD OptionalFlag[string] `flag:"user-monthly-limit-usd" desc:"Standing monthly USD limit for this user in the team; null removes it." nullable:"true"`
	MonthOverrideUSD    OptionalFlag[string] `flag:"month-override-usd" desc:"USD limit for the current UTC month; null removes the override." nullable:"true"`
}

type GridConnectionList struct {
	Items []managementapi.GridConnection `json:"items"`
}

type GridConnectionListFlags struct {
	CommandFlags
	GridTeamListFlags
}

type GridConnectionConfigFlags struct {
	Provider   string `flag:"provider" desc:"Upstream provider." enum:"anthropic,openai,xai" required:"true"`
	SecretName string `flag:"secret-name" desc:"Name of an existing secret in the connection's team." required:"true"`
}

type GridConnectionDescribeFlags struct {
	CommandFlags
	ID string `flag:"id" desc:"Connection ID." required:"true"`
}

type GridConnectionCreateFlags struct {
	CommandFlags
	GridTeamFlags
	GridConnectionConfigFlags
}

type GridConnectionUpdateFlags struct {
	CommandFlags
	GridConnectionConfigFlags
	ID string `flag:"id" desc:"Connection ID." required:"true"`
}

type GridConnectionDeleteFlags struct {
	CommandFlags
	ID  string `flag:"id" desc:"Connection ID." required:"true"`
	Yes bool   `flag:"yes" desc:"Skip confirmation; required when stdin is not a terminal."`
}

// GridPlan is one configuration file that setup or teardown changes.
// Credentials are never included.
type GridPlan struct {
	Harness          string   `json:"harness"`
	Config           string   `json:"config"`
	Settings         []string `json:"settings"`
	ReplacedSettings []string `json:"replaced_settings,omitempty"`
	Managed          bool     `json:"managed"`
	Changed          bool     `json:"changed"`
}

// GridPlanList is the JSON output of `baseten grid setup` and `baseten grid teardown`.
type GridPlanList struct {
	Items []GridPlan `json:"items"`
	// DeletedAPIKeys lists the prefixes of Grid API keys setup or teardown deleted.
	DeletedAPIKeys []string `json:"deleted_api_keys,omitempty"`
}

// GridHarnessRoute is a route configured in a harness.
type GridHarnessRoute struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// GridHarnessInstall is one copy of a harness found on this machine.
type GridHarnessInstall struct {
	// Kind is "CLI" or "Desktop".
	Kind    string `json:"kind"`
	Binary  string `json:"binary"`
	Version string `json:"version"`
}

// GridHarnessStatus is the local integration state of one harness.
type GridHarnessStatus struct {
	Harness   string `json:"harness"`
	Config    string `json:"config"`
	Installed bool   `json:"installed"`
	// Installs lists every copy of the harness found, the one on PATH first.
	// They all share the configuration file at Config.
	Installs           []GridHarnessInstall `json:"installs,omitempty"`
	State              string               `json:"state"`
	DefaultRoute       string               `json:"default_route,omitempty"`
	BackgroundRoute    string               `json:"background_route,omitempty"`
	Routes             []GridHarnessRoute   `json:"routes,omitempty"`
	ManagedSettings    []string             `json:"managed_settings,omitempty"`
	NameColumnOverride *string              `json:"-"`
}

// GridStatusList is the JSON output of `baseten grid status`.
type GridStatusList struct {
	Items []GridHarnessStatus `json:"items"`
}

// GridHarnessFlags selects the harnesses a command applies to.
type GridHarnessFlags struct {
	Harness   []string `flag:"harness" desc:"Harness to apply to. May be repeated." enum:"claude,codex,opencode,pi,omp"`
	ConfigDir string   `flag:"config-dir" desc:"Harness configuration directory. Requires exactly one --harness. Defaults to the harness's own location."`
}

// GridLoginFlags are the flags for `baseten grid login`.
type GridLoginFlags struct {
	CommandFlags
	RemoteURL       string `flag:"remote-url" desc:"Baseten remote URL for this profile (default: the profile's, or https://app.baseten.co)"`
	NoSwitch        bool   `flag:"no-switch" desc:"Store a new profile without making it the current profile"`
	InsecureStorage bool   `flag:"insecure-storage" desc:"Store credentials in plain text instead of system keyring"`
}

// GridTokenFlags are the flags for `baseten grid token`.
type GridTokenFlags struct {
	CommandFlags
	ConfigDir string `flag:"config-dir" desc:"Agent directory of the omp profile that requested the token."`
	Harness   string `flag:"harness" desc:"Harness the token is for, as configured by 'grid setup'. claude-code is accepted for settings written before the claude harness covered Claude Desktop." enum:"claude,codex,opencode,pi,omp,claude-code" required:"true"`
	Team      string `flag:"team" desc:"Team name or ID the token is for. Defaults to the team the harness was set up with."`
}

type GridClaudeServedModelFlags struct {
	CommandFlags
	IntelligentRoute []string `flag:"intelligent-route" desc:"Intelligent route as <model id>=<display name>. The model ID is as Claude Code settings name it, without a [1m] suffix; the display name labels the output, and without one the model ID does. May be repeated."`
	// Router is the pre-rename spelling, kept for status lines and hooks older builds wrote.
	Router []string      `flag:"router" hidden:"true" desc:"Deprecated spelling of --intelligent-route."`
	Hook   bool          `flag:"hook" desc:"Print Claude Code hook JSON with a systemMessage instead of a status line. The response is the one whose text is the payload's last_assistant_message, when it has one."`
	Wait   time.Duration `flag:"wait" hidden:"true" desc:"Longest time --hook waits for the transcript to record last_assistant_message. Defaults to 500ms."`
}

// GridStatusFlags are the flags for `baseten grid status`.
type GridStatusFlags struct {
	CommandFlags
	GridHarnessFlags
}

// GridSetupFlags are the flags for `baseten grid setup`.
type GridSetupFlags struct {
	CommandFlags
	GridHarnessFlags
	Team                      string `flag:"team" desc:"Team name or ID whose routes to use. Omit to let the API select your only team; when you belong to several, setup asks which one on a terminal. Run 'baseten org team list' to see teams."`
	KeyName                   string `flag:"key-name" desc:"Name of the Grid API key, if setup creates one. Defaults to baseten-harness-<hostname>-<random suffix>."`
	PrimaryRouteID            string `flag:"primary-route-id" desc:"Primary route ID. Defaults to the team's default for the harness, else the first route the harness lists."`
	BackgroundRouteID         string `flag:"background-route-id" desc:"Route ID for lightweight background tasks (Claude Code, OpenCode, and omp). Uses the team default when available, otherwise omp keeps its native fallback and other harnesses use the primary route."`
	SubagentRouteID           string `flag:"subagent-route-id" desc:"Route ID for subagents (Claude Code and OpenCode). Defaults to the harness's own setting."`
	FallbackRouteID           string `flag:"fallback-route-id" desc:"Route ID to fall back to when the default is unavailable (Claude Code). Defaults to the primary route."`
	HideServedModel           bool   `flag:"hide-served-model-indicator" desc:"Hide which model served each response on intelligent routes in the selected harnesses (a status line or Stop hook in Claude Code, an extension in Pi, a plugin in OpenCode 2), and remove it if setup added it before. When omitted, setup shows it, asking first when interactive."`
	GitContext                bool   `flag:"git-context" desc:"Add the git origin URL, branch, and commit to each Claude Code, OpenCode, and Pi session's context, through a SessionStart hook, plugin, or extension. Without it, setup removes them if it added them before."`
	ClaudeExtendedPromptCache bool   `flag:"claude-extended-prompt-cache" desc:"Give Claude Code's main conversation a 1-hour prompt cache; subagents and background requests keep 5 minutes. One-hour cache writes cost more than five-minute ones. Without it, setup removes the cache settings if it added them before."`
	KeepChatGPTLogin          bool   `flag:"keep-chatgpt-login" desc:"Keep Codex signed in to ChatGPT and its ChatGPT login enabled. A ChatGPT workspace can then switch new Codex threads off Grid's model. When omitted, setup signs Codex out, asking first when interactive and signed in."`
	UseSessionCredential      bool   `flag:"use-session-credential" desc:"Install the session's API key (BASETEN_API_KEY or an API-key profile) as the harness credential instead of creating a Grid API key. The key is never created, rotated, or deleted by this CLI. Mutually exclusive with --key-name."`
	DryRun                    bool   `flag:"dry-run" desc:"Show the changes without applying them or creating an API key."`
	Yes                       bool   `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}

// GridSyncFlags are the flags for `baseten grid sync`.
type GridSyncFlags struct {
	CommandFlags
	HideServedModel           bool `flag:"hide-served-model-indicator" desc:"Hide which model served each response on intelligent routes in the synced harnesses (a status line or Stop hook in Claude Code, an extension in Pi, a plugin in OpenCode 2), and remove it if setup added it before. Records the choice; when omitted, sync keeps the recorded one."`
	GitContext                bool `flag:"git-context" desc:"Add the git origin URL, branch, and commit to each Claude Code, OpenCode, and Pi session's context, through a SessionStart hook, plugin, or extension. Records the choice; =false removes them."`
	ClaudeExtendedPromptCache bool `flag:"claude-extended-prompt-cache" desc:"Give Claude Code's main conversation a 1-hour prompt cache; subagents and background requests keep 5 minutes. One-hour cache writes cost more than five-minute ones. Records the choice; =false removes the cache settings."`
	DryRun                    bool `flag:"dry-run" desc:"Show the changes without applying them or creating an API key."`
	Yes                       bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}

// GridTeardownFlags are the flags for `baseten grid teardown`.
type GridTeardownFlags struct {
	CommandFlags
	GridHarnessFlags
	DryRun bool `flag:"dry-run" desc:"Preview removal without changing files."`
	Yes    bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}
