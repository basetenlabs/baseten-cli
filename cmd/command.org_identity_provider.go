package cmd

import (
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

// commandOrgIdentityProvider groups the `baseten org identity-provider`
// subcommands.
var commandOrgIdentityProvider = Command{
	Name:    "identity-provider",
	Summary: "Manage identity providers (PRE-RELEASE)",
	Description: "Manage the OIDC identity providers whose tokens the organization accepts " +
		"for workload identity federation.",
	Children: []Command{
		{
			Name:    "list-predefined",
			Summary: "List predefined identity providers (PRE-RELEASE)",
			Description: "List the identity providers Baseten supports. Pass a value from the " +
				"KIND column to 'baseten org identity-provider create --kind'.",
			Flags: OrgIdentityProviderListPredefinedFlags{},
			Output: &CommandOutput[managementapi.PredefinedIdentityProviders]{
				TextDescription: "Table with columns: KIND, NAME, ISSUER URL. ISSUER URL shows an " +
					"example when each account, tenant, or cluster has its own issuer, which you pass " +
					"as --issuer-url.",
				Examples: []CommandExample{
					{
						Description: "List the predefined identity providers.",
						Command:     "baseten org identity-provider list-predefined",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the issuer URLs.",
					Command:     "baseten org identity-provider list-predefined --jq '.items[] | .issuer_url // .issuer_url_example'",
				},
			},
		},
		{
			Name:    "create",
			Summary: "Add an identity provider (PRE-RELEASE)",
			Description: "Add one of the identity providers Baseten supports, or any other OIDC " +
				"issuer with --kind custom. AWS IAM, Amazon EKS, Azure managed identity, and Azure " +
				"Kubernetes Service also take your --issuer-url, in the format " +
				"'baseten org identity-provider list-predefined' shows. A custom provider takes " +
				"--name and --issuer-url, and finds its signing keys through the issuer's OpenID " +
				"discovery document unless you pass --jwks-url or --jwks-file.",
			Flags: OrgIdentityProviderCreateFlags{},
			Output: &CommandOutput[managementapi.IdentityProvider]{
				TextDescription: "Prints the new provider's ID on stdout, and \"Created identity " +
					"provider <name>\" on stderr.",
				Examples: []CommandExample{
					{
						Description: "Add GitHub Actions.",
						Command:     "baseten org identity-provider create --kind github-actions",
					},
					{
						Description: "Add an Amazon EKS cluster's issuer.",
						CommandLines: []string{
							"baseten org identity-provider create --kind aws-eks --name prod-eks",
							"--issuer-url https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLE",
						},
					},
					{
						Description: "Add a custom issuer whose keys are at a fixed URL.",
						CommandLines: []string{
							"baseten org identity-provider create --kind custom --name keycloak",
							"--issuer-url https://sso.example.com/realms/ci",
							"--jwks-url https://sso.example.com/realms/ci/certs",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new provider's ID.",
					Command:     "baseten org identity-provider create --kind gcp --jq '.id'",
				},
			},
		},
		{
			Name:        "list",
			Summary:     "List identity providers (PRE-RELEASE)",
			Description: "List the organization's identity providers.",
			Flags:       OrgIdentityProviderListFlags{},
			Output: &CommandOutput[OrgIdentityProviderList]{
				TextDescription: "Table with columns: ID, NAME, KIND, ISSUER URL, CREATED. When " +
					"none exist, prints \"No identity providers found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List all identity providers.",
						Command:     "baseten org identity-provider list",
					},
					{
						Description: "List only Amazon EKS providers.",
						Command:     "baseten org identity-provider list --kind aws-eks",
					},
					{
						Description: "List only custom providers.",
						Command:     "baseten org identity-provider list --kind custom",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the issuer URLs.",
					Command:     "baseten org identity-provider list --jq '.items[] | (.predefined // .custom).issuer_url'",
				},
			},
		},
		{
			Name:    "describe",
			Summary: "Describe an identity provider (PRE-RELEASE)",
			Description: "Describe an identity provider by name or ID. --name also accepts a " +
				"predefined provider's value, such as github-actions.",
			Flags: OrgIdentityProviderDescribeFlags{},
			Output: &CommandOutput[managementapi.IdentityProvider]{
				TextDescription: "Field-per-line summary of the identity provider.",
				Examples: []CommandExample{
					{
						Description: "Describe the GitHub Actions provider.",
						Command:     "baseten org identity-provider describe --name github-actions",
					},
				},
				JQExample: CommandExample{
					Description: "Print the provider's issuer URL.",
					Command:     "baseten org identity-provider describe --name github-actions --jq '.predefined.issuer_url'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update an identity provider (PRE-RELEASE)",
			Description: "Update an identity provider's name or description, or where a custom " +
				"provider's signing keys are. Changing a custom provider's keys replaces them as a whole.",
			Flags: OrgIdentityProviderUpdateFlags{},
			Output: &CommandOutput[managementapi.IdentityProvider]{
				TextDescription: "Prints \"Updated identity provider <name>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Rename an identity provider.",
						Command:     "baseten org identity-provider update --name prod-eks --new-name eks",
					},
					{
						Description: "Point a custom provider at a JWK Set file's keys.",
						Command:     "baseten org identity-provider update --name keycloak --jwks-file jwks.json",
					},
				},
				JQExample: CommandExample{
					Description: "Print the provider's new name.",
					Command:     "baseten org identity-provider update --name prod-eks --new-name eks --jq '.name'",
				},
			},
		},
		{
			Name:    "verify",
			Summary: "Check an identity provider before adding it (PRE-RELEASE)",
			Description: "Check an identity provider as 'baseten org identity-provider create' would, " +
				"without adding it. For a custom provider this fetches its signing keys. Exits non-zero " +
				"when the provider isn't valid.",
			Flags: OrgIdentityProviderVerifyFlags{},
			Output: &CommandOutput[managementapi.Verification]{
				TextDescription: "Prints \"Identity provider is valid\" to stderr, or fails with the " +
					"reason it isn't; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Check that Baseten can fetch a custom issuer's keys.",
						CommandLines: []string{
							"baseten org identity-provider verify --kind custom",
							"--issuer-url https://sso.example.com/realms/ci",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print why an Amazon EKS issuer is rejected, or null.",
					CommandLines: []string{
						"baseten org identity-provider verify --kind aws-eks",
						"--issuer-url https://example.com --jq '.error'",
					},
				},
			},
		},
		{
			Name:        "delete",
			Summary:     "Delete an identity provider (PRE-RELEASE)",
			Description: "Delete an identity provider by name or ID.",
			Flags:       OrgIdentityProviderDeleteFlags{},
			Output: &CommandOutput[managementapi.DeletedIdentityProvider]{
				TextDescription: "Prints \"Deleted identity provider <id>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Delete an identity provider by name.",
						Command:     "baseten org identity-provider delete --name prod-eks",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the deleted provider's ID.",
					Command:     "baseten org identity-provider delete --name prod-eks --jq '.id'",
				},
			},
		},
	},
}

// OrgIdentityProviderList is the JSON output of `baseten org identity-provider
// list`: the providers aggregated across all pages.
type OrgIdentityProviderList struct {
	Items []managementapi.IdentityProvider `json:"items"`
}

// OrgIdentityProviderRefFlags picks one identity provider.
type OrgIdentityProviderRefFlags struct {
	ID   string `flag:"id" desc:"Identity provider ID." oneof:"identity-provider-ref"`
	Name string `flag:"name" desc:"Identity provider name, or a predefined provider's value such as github-actions." oneof:"identity-provider-ref"`
}

// OrgIdentityProviderJWKSFlags say where a custom identity provider's signing
// keys are. At most one may be passed.
type OrgIdentityProviderJWKSFlags struct {
	JWKSDiscovery bool   `flag:"jwks-discovery" desc:"Find a custom provider's signing keys through the issuer's OpenID discovery document, the default when adding one."`
	JWKSURL       string `flag:"jwks-url" desc:"Fetch a custom provider's signing keys from this JWK Set URL."`
	JWKSFile      string `flag:"jwks-file" desc:"Send a custom provider's public signing keys from this JWK Set file, as they are. Use - for stdin."`
}

type OrgIdentityProviderListPredefinedFlags struct {
	CommandFlags
}

type OrgIdentityProviderCreateFlags struct {
	CommandFlags

	Kind        string `flag:"kind" desc:"Which provider, or custom for any other OIDC issuer. Can't be changed." enum:"github-actions,gcp,baseten,aws-iam,aws-eks,azure-managed-identity-v1,azure-managed-identity-v2,azure-aks,gcp-gke,gitlab,custom" required:"true"`
	Name        string `flag:"name" desc:"Name, unique in the organization. Required for custom. Defaults to the provider's display name, so pass one when adding a second issuer of the same provider."`
	IssuerURL   string `flag:"issuer-url" desc:"Your issuer, for custom, aws-iam, aws-eks, azure-managed-identity-v1, azure-managed-identity-v2, azure-aks, and gcp-gke: the exact iss claim of your tokens. Can't be passed for other providers, or changed."`
	Description string `flag:"description" desc:"Optional description."`
	OrgIdentityProviderJWKSFlags
}

type OrgIdentityProviderListFlags struct {
	CommandFlags

	Kind string `flag:"kind" desc:"Only list providers of this kind." enum:"github-actions,gcp,baseten,aws-iam,aws-eks,azure-managed-identity-v1,azure-managed-identity-v2,azure-aks,gcp-gke,gitlab,custom"`
}

type OrgIdentityProviderDescribeFlags struct {
	CommandFlags
	OrgIdentityProviderRefFlags
}

type OrgIdentityProviderUpdateFlags struct {
	CommandFlags
	OrgIdentityProviderRefFlags

	NewName     string               `flag:"new-name" desc:"New name, unique in the organization."`
	Description OptionalFlag[string] `flag:"description" desc:"New description. Pass an empty string to clear it."`
	OrgIdentityProviderJWKSFlags
}

type OrgIdentityProviderVerifyFlags struct {
	CommandFlags

	Kind      string `flag:"kind" desc:"Which provider, or custom for any other OIDC issuer." enum:"github-actions,gcp,baseten,aws-iam,aws-eks,azure-managed-identity-v1,azure-managed-identity-v2,azure-aks,gcp-gke,gitlab,custom" required:"true"`
	IssuerURL string `flag:"issuer-url" desc:"Your issuer, for custom, aws-iam, aws-eks, azure-managed-identity-v1, azure-managed-identity-v2, azure-aks, and gcp-gke: the exact iss claim of your tokens."`
	OrgIdentityProviderJWKSFlags
}

type OrgIdentityProviderDeleteFlags struct {
	CommandFlags
	OrgIdentityProviderRefFlags
}
