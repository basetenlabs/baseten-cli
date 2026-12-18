package cmd

import "time"

const gridSessionPairingNotice = "Pairing creates a public, password-protected preview. Anyone with the one-time link can run commands in the sandbox and use its credentials. Keep it private."

var commandGridSession = Command{
	Name:        "session",
	Hidden:      true,
	Summary:     "Manage Grid coding sessions (PRE-RELEASE)",
	Description: gridPrereleaseNotice + "A session runs OpenCode in a sandbox. Conversations in one session share files and credentials.",
	Children: []Command{
		{
			Name:    "create",
			Hidden:  true,
			Summary: "Start a Grid coding session (PRE-RELEASE)",
			Description: gridPrereleaseNotice + "Start a paid sandbox. Anyone with shell access to the sandbox can use its credentials. Interactive create also prints a browser link. JSON and redirected output do not create a preview. " + gridSessionPairingNotice + "\n\n" +
				"With --github-repo, approve the device code once for all requested repositories. After a JSON or redirected create, run 'grid session connect' in a terminal to finish GitHub sign-in.\n\n" +
				"With --mcp-url, interactive create opens the browser if the server needs OAuth. Otherwise sign in from OpenCode's MCP panel. " + gridTeamDescription,
			Flags: GridSessionCreateFlags{},
			Output: &CommandOutput[GridSession]{
				TextDescription: "A connect command and one-use browser link in a terminal; the session name when redirected. JSON includes the session ID, team, status and expiry.",
				Examples: []CommandExample{{
					Description: "Start a session.",
					Command:     "baseten grid session create --name review",
				}},
				JQExample: CommandExample{
					Description: "Print the generated name.",
					Command:     "baseten grid session create --yes --jq '.name'",
				},
			},
		},
		{
			Name:        "connect",
			Hidden:      true,
			Summary:     "Open a Grid session in the terminal (PRE-RELEASE)",
			Description: gridPrereleaseNotice + "Requires the OpenCode 2 CLI. Closing the terminal leaves the session running. " + gridTeamDescription,
			Flags:       GridSessionRefFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "An interactive OpenCode terminal.",
				Examples: []CommandExample{{
					Description: "Reconnect to an existing session.",
					Command:     "baseten grid session connect --name review",
				}},
				JSONOutputUnimportant: true,
			},
		},
		{
			Name:        "pair",
			Hidden:      true,
			Summary:     "Pair a browser or phone with a Grid session (PRE-RELEASE)",
			Description: gridPrereleaseNotice + gridSessionPairingNotice + " " + gridTeamDescription,
			Flags:       GridSessionRefFlags{},
			Output: &CommandOutput[GridSessionLink]{
				TextDescription: "A one-time login link and, on wide color terminals, its QR code.",
				Examples: []CommandExample{{
					Description: "Pair a phone.",
					Command:     "baseten grid session pair --name review",
				}},
				JQExample: CommandExample{
					Description: "Print the lifetime of the issued link in seconds.",
					Command:     "baseten grid session pair --name review --jq '.expires_in'",
				},
			},
		},
		{
			Name:        "list",
			Hidden:      true,
			Summary:     "List Grid coding sessions (PRE-RELEASE)",
			Description: gridPrereleaseNotice + "List your sessions, not the individual conversations in each session. " + gridTeamDescription,
			Flags:       GridSessionListFlags{},
			Output: &CommandOutput[GridSessionList]{
				TextDescription: "A table of session names, status and expiry.",
				Examples: []CommandExample{{
					Description: "List sessions.",
					Command:     "baseten grid session list",
				}},
				JQExample: CommandExample{
					Description: "Print the session names.",
					Command:     "baseten grid session list --jq '.items[].name'",
				},
			},
		},
		{
			Name:        "delete",
			Hidden:      true,
			Summary:     "Delete a Grid coding session (PRE-RELEASE)",
			Description: gridPrereleaseNotice + "Delete the sandbox, including all files and conversations, and revoke its Grid key. " + gridTeamDescription,
			Flags:       GridSessionDeleteFlags{},
			Output: &CommandOutput[GridSessionTombstone]{
				TextDescription: "Confirmation on stderr; JSON contains the deleted session ID.",
				Examples: []CommandExample{{
					Description: "Delete a session.",
					Command:     "baseten grid session delete --name review",
				}},
				JQExample: CommandExample{
					Description: "Print the deleted ID.",
					Command:     "baseten grid session delete --name review --yes --jq '.id'",
				},
			},
		},
	},
}

type GridSessionCreateFlags struct {
	CommandFlags
	GridTeamFlags
	Name       string   `flag:"name" desc:"Session name. Omit to generate one."`
	MCPURL     string   `flag:"mcp-url" desc:"The HTTPS URL of a trusted MCP server, without credentials."`
	GitHubRepo []string `flag:"github-repo" desc:"A GitHub repository (OWNER/REPO) to clone into the sandbox. Repeat for more repositories."`
	Yes        bool     `flag:"yes" desc:"Skip confirmation. Required when stdin is not a terminal."`
}

type GridSessionListFlags struct {
	CommandFlags
	GridTeamFlags
}

type GridSessionRefFlags struct {
	CommandFlags
	GridTeamFlags
	Name string `flag:"name" desc:"Session name from 'baseten grid session list'." required:"true"`
}

type GridSessionDeleteFlags struct {
	GridSessionRefFlags
	Yes bool `flag:"yes" desc:"Skip confirmation. Required when stdin is not a terminal."`
}

type GridSession struct {
	ID        string     `json:"id"`
	TeamID    string     `json:"team_id"`
	TeamName  string     `json:"team_name"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type GridSessionList struct {
	Items []GridSession `json:"items"`
}

type GridSessionTombstone struct {
	ID string `json:"id"`
}

type GridSessionLink struct {
	PairingURL string `json:"pairing_url"`
	ExpiresIn  int    `json:"expires_in"`
}
