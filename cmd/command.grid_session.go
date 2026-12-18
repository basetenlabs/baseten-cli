package cmd

import "time"

var commandGridSession = Command{
	Name:        "session",
	Hidden:      true,
	Summary:     "Manage Grid coding sessions (PRE-RELEASE)",
	Description: gridPrereleaseNotice + "A session runs OpenCode in a sandbox. Conversations in one session share files and credentials.",
	Children: []Command{
		{
			Name:        "create",
			Hidden:      true,
			Summary:     "Start a Grid coding session (PRE-RELEASE)",
			Description: gridPrereleaseNotice + "Start a paid sandbox. Anyone with shell access to the sandbox can use its credentials. " + gridTeamDescription,
			Flags:       GridSessionCreateFlags{},
			Output: &CommandOutput[GridSession]{
				TextDescription: "The session name. JSON includes the session ID, team, status and expiry.",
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
	Name string `flag:"name" desc:"Session name. Omit to generate one."`
	Yes  bool   `flag:"yes" desc:"Skip confirmation. Required when stdin is not a terminal."`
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
