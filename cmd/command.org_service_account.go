package cmd

import (
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

// commandOrgServiceAccount groups the `baseten org service-account` subcommands.
var commandOrgServiceAccount = Command{
	Name:    "service-account",
	Summary: "Manage service accounts (PRE-RELEASE)",
	Description: "Manage service accounts, the identities that workload identity federation " +
		"tokens act as. Trust rules map a workload's tokens to a service account.",
	Children: []Command{
		{
			Name:    "create",
			Summary: "Create a service account (PRE-RELEASE)",
			Description: "Create a service account. Pass --team for a team account, including --type grid. " +
				"Omit --team only for --type workspace-manage-api-keys. " +
				"--model-id, --model-api-slug and, with workspace-invoke, " +
				"--environment restrict the access; omit them for no restriction. With " +
				"workspace-manage-all, --environment instead adds a restricted environment the " +
				"account may also manage.",
			Flags: OrgServiceAccountCreateFlags{},
			Output: &CommandOutput[managementapi.ServiceAccount]{
				TextDescription: "Prints the new service account's ID on stdout, and " +
					"\"Created service account <name>\" on stderr.",
				Examples: []CommandExample{
					{
						Description: "Create a team account that manages everything in the team.",
						Command:     "baseten org service-account create --name ci-deployer --team <team> --type workspace-manage-all",
					},
					{
						Description: "Create a service account that can call the team's Grid routes.",
						Command:     "baseten org service-account create --name ci-grid --team <team> --type grid",
					},
					{
						Description: "Create an account that may only call one model's production environment.",
						CommandLines: []string{
							"baseten org service-account create --name invoker --type workspace-invoke",
							"--team <team> --model-id <model-id> --environment production",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new account's ID.",
					Command:     "baseten org service-account create --name ci --team <team> --type grid --jq '.id'",
				},
			},
		},
		{
			Name:        "list",
			Summary:     "List service accounts (PRE-RELEASE)",
			Description: "List the service accounts you can administer.",
			Flags:       OrgServiceAccountListFlags{},
			Output: &CommandOutput[OrgServiceAccountList]{
				TextDescription: "Table with columns: ID, NAME, TYPE, TEAM (a team ID, or - for an " +
					"organization account), DISABLED, CREATED, LAST USED. When none exist, prints " +
					"\"No service accounts found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List all service accounts.",
						Command:     "baseten org service-account list",
					},
					{
						Description: "List one team's disabled accounts.",
						Command:     "baseten org service-account list --team <team> --disabled true",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the account names.",
					Command:     "baseten org service-account list --jq '.items[].name'",
				},
			},
		},
		{
			Name:        "describe",
			Summary:     "Describe a service account (PRE-RELEASE)",
			Description: "Describe a service account by name or ID.",
			Flags:       OrgServiceAccountDescribeFlags{},
			Output: &CommandOutput[managementapi.ServiceAccount]{
				TextDescription: "Field-per-line summary of the service account.",
				Examples: []CommandExample{
					{
						Description: "Describe a service account by name.",
						Command:     "baseten org service-account describe --name ci-deployer",
					},
				},
				JQExample: CommandExample{
					Description: "Print the account's access type.",
					Command:     "baseten org service-account describe --name ci-deployer --jq '.preset_permissions.type'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a service account (PRE-RELEASE)",
			Description: "Update a service account's name, description, access or whether it's disabled. Access is " +
				"replaced as a whole: to change it, pass --type together with every --model-id, " +
				"--environment and --model-api-slug the account should keep. The owning team " +
				"can't change.",
			Flags: OrgServiceAccountUpdateFlags{},
			Output: &CommandOutput[managementapi.ServiceAccount]{
				TextDescription: "Prints \"Updated service account <name>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Rename a service account.",
						Command:     "baseten org service-account update --name ci-deployer --new-name ci",
					},
					{
						Description: "Disable a service account.",
						Command:     "baseten org service-account update --name ci-deployer --disabled true",
					},
					{
						Description: "Restrict an account to calling the production environment.",
						Command:     "baseten org service-account update --name invoker --type workspace-invoke --environment production",
					},
				},
				JQExample: CommandExample{
					Description: "Print the account's updated access.",
					Command:     "baseten org service-account update --name ci --type workspace-manage-all --jq '.preset_permissions'",
				},
			},
		},
		{
			Name:        "delete",
			Summary:     "Delete a service account (PRE-RELEASE)",
			Description: "Delete a service account by name or ID.",
			Flags:       OrgServiceAccountDeleteFlags{},
			Output: &CommandOutput[managementapi.DeletedServiceAccount]{
				TextDescription: "Prints \"Deleted service account <id>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Delete a service account by name.",
						Command:     "baseten org service-account delete --name ci-deployer",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the deleted account's ID.",
					Command:     "baseten org service-account delete --name ci-deployer --jq '.id'",
				},
			},
		},
		{
			Name:    "access",
			Summary: "Describe a service account's roles and access (PRE-RELEASE)",
			Description: orgRolePrereleaseNotice +
				"List every role a service account holds, through an assignment to it or through " +
				"organization and team membership, and the permissions they grant. " + orgRoleUnavailable,
			Flags: OrgServiceAccountAccessFlags{},
			Output: &CommandOutput[managementapi.EffectiveAccess]{
				TextDescription: orgSubjectAccessText,
				Examples: []CommandExample{
					{
						Description: "Describe a service account's access.",
						Command:     "baseten org service-account access --name ci-deployer",
					},
				},
				JQExample: CommandExample{
					Description: "Print the names of the roles it holds.",
					Command:     "baseten org service-account access --name ci-deployer --jq '.assignments[].role_name'",
				},
			},
		},
	},
}

// OrgServiceAccountList is the JSON output of `baseten org service-account list`:
// the accounts aggregated across all pages.
type OrgServiceAccountList struct {
	Items []managementapi.ServiceAccount `json:"items"`
}

// OrgServiceAccountRefFlags picks one service account.
type OrgServiceAccountRefFlags struct {
	ID   string `flag:"id" desc:"Service account ID." oneof:"service-account-ref"`
	Name string `flag:"name" desc:"Service account name." oneof:"service-account-ref"`
}

// OrgServiceAccountPermissionFlags set a service account's access.
type OrgServiceAccountPermissionFlags struct {
	ModelIDs      []string `flag:"model-id" desc:"Restrict the account to a model. May be repeated. Only valid with --type workspace-invoke or workspace-export-metrics."`
	Environments  []string `flag:"environment" desc:"With --type workspace-invoke, an environment the account may call; with workspace-manage-all, a restricted environment it may also manage. May be repeated."`
	ModelAPISlugs []string `flag:"model-api-slug" desc:"Restrict the account to a Model API. May be repeated. Only valid with --type workspace-invoke-model-apis."`
}

type OrgServiceAccountAccessFlags struct {
	CommandFlags
	OrgServiceAccountRefFlags
}

type OrgServiceAccountCreateFlags struct {
	CommandFlags
	OrgServiceAccountPermissionFlags

	Name        string `flag:"name" desc:"Name, unique in the organization." required:"true"`
	Type        string `flag:"type" desc:"What the account may do." required:"true" enum:"workspace-export-metrics,workspace-invoke,workspace-invoke-model-apis,workspace-manage-all,workspace-manage-api-keys,grid"`
	Team        string `flag:"team" desc:"Team name or ID that owns the account. Omit for an organization account. Can't be changed. Run 'baseten org team list' to see teams."`
	Description string `flag:"description" desc:"Optional description."`
}

type OrgServiceAccountListFlags struct {
	CommandFlags

	Team     string             `flag:"team" desc:"Only list this team's accounts, by team name or ID."`
	Disabled OptionalFlag[bool] `flag:"disabled" desc:"Only list disabled (true) or enabled (false) accounts."`
}

type OrgServiceAccountDescribeFlags struct {
	CommandFlags
	OrgServiceAccountRefFlags
}

type OrgServiceAccountUpdateFlags struct {
	CommandFlags
	OrgServiceAccountRefFlags
	OrgServiceAccountPermissionFlags

	NewName     string               `flag:"new-name" desc:"New name, unique in the organization."`
	Description OptionalFlag[string] `flag:"description" desc:"New description. Pass an empty string to clear it."`
	Type        string               `flag:"type" desc:"New access type. Required with --model-id, --environment or --model-api-slug." enum:"workspace-export-metrics,workspace-invoke,workspace-invoke-model-apis,workspace-manage-all,workspace-manage-api-keys,grid"`
	Disabled    OptionalFlag[bool]   `flag:"disabled" desc:"Disable (true) the account so no token can be exchanged for it, or enable it again (false). Access tokens already issued keep working until they expire."`
}

type OrgServiceAccountDeleteFlags struct {
	CommandFlags
	OrgServiceAccountRefFlags
}
