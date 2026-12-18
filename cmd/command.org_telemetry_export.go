package cmd

import (
	"github.com/basetenlabs/baseten-go/client/managementapi"
)

const orgTelemetryExportPrereleaseNotice = "PRE-RELEASE: telemetry export commands are not GA yet. " +
	"Their arguments, flags, and output may change.\n\n"

// commandOrgTelemetryExport groups the `baseten org telemetry-export` subcommands.
var commandOrgTelemetryExport = Command{
	Name:    "telemetry-export",
	Summary: "Manage telemetry exports (PRE-RELEASE)",
	Description: orgTelemetryExportPrereleaseNotice +
		"Send the organization's logs, metrics or GenAI traces to an OTLP endpoint. An organization has " +
		"at most one export of each kind.",
	Children: []Command{
		{
			Name:    "create",
			Summary: "Create a telemetry export (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"Create an export that sends one kind of telemetry to an OTLP endpoint over HTTPS. Fails when " +
				"the organization already has an export of that kind; run 'baseten org telemetry-export update' " +
				"to change it. Requires an organization admin. Enter the full authentication header value " +
				"at the hidden prompt or pipe it to stdin. The value is stored as a secret and never returned.",
			Flags: OrgTelemetryExportCreateFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfig]{
				TextDescription: "Prints the new export's ID on stdout, and \"Created <type> telemetry export\" on stderr.",
				Examples: []CommandExample{
					{
						Description: "Export GenAI traces to Langfuse. Include the Basic prefix at the prompt.",
						CommandLines: []string{
							"baseten org telemetry-export create --type genai-traces",
							"--endpoint https://cloud.langfuse.com/api/public/otel/v1/traces",
							"--auth-header-name Authorization",
						},
					},
					{
						Description: "Export metrics to Datadog, which takes delta temporality.",
						CommandLines: []string{
							"printf '%s' \"$DD_API_KEY\" | baseten org telemetry-export create --type metrics",
							"--endpoint https://otlp.us5.datadoghq.com/v1/metrics --metrics-temporality delta",
							"--auth-header-name DD-API-KEY",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new export's ID.",
					CommandLines: []string{
						"baseten org telemetry-export create --type logs --endpoint <endpoint>",
						"--auth-header-name <name> --jq '.id'",
					},
				},
			},
		},
		{
			Name:    "list",
			Summary: "List telemetry exports (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"List the organization's telemetry exports, including paused exports. Use an ID to describe or update an export.",
			Flags: OrgTelemetryExportListFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfigs]{
				TextDescription: "Table with columns: ID, TYPE, ENABLED. When no exports exist, prints \"No telemetry exports found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List telemetry exports.",
						Command:     "baseten org telemetry-export list",
					},
				},
				JQExample: CommandExample{
					Description: "Print the ID of the GenAI traces export.",
					Command:     `baseten org telemetry-export list --jq '.configs[] | select(.export_type == "genai_traces") | .id'`,
				},
			},
		},
		{
			Name:    "describe",
			Summary: "Describe a telemetry export (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"Describe a telemetry export by ID. The authentication header value is never returned.",
			Flags: OrgTelemetryExportDescribeFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfig]{
				TextDescription: "Field-per-line summary of the export.",
				Examples: []CommandExample{
					{
						Description: "Describe a telemetry export.",
						Command:     "baseten org telemetry-export describe --id <id>",
					},
				},
				JQExample: CommandExample{
					Description: "Print the export's endpoint.",
					Command:     "baseten org telemetry-export describe --id <id> --jq '.endpoint'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a telemetry export (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"Change an export's endpoint, credentials, headers or settings, or pause it with --enabled false. " +
				"Only the flags you pass change. Run 'baseten org telemetry-export list' to find the ID. " +
				"Requires an organization admin.",
			Flags: OrgTelemetryExportUpdateFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfig]{
				TextDescription: "Prints \"Updated telemetry export <id>\" to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Pause an export.",
						Command:     "baseten org telemetry-export update --id <id> --enabled false",
					},
					{
						Description: "Rotate an export's credential.",
						Command:     "baseten org telemetry-export update --id <id> --rotate-auth-header",
					},
				},
				JQExample: CommandExample{
					Description: "Print whether the export is enabled.",
					Command:     "baseten org telemetry-export update --id <id> --enabled true --jq '.enabled'",
				},
			},
		},
	},
}

type OrgTelemetryExportCreateFlags struct {
	CommandFlags

	Type                      string             `flag:"type" desc:"Kind of telemetry: logs, metrics or genai-traces. Each kind needs its export enabled for the organization; contact support to enable it." enum:"logs,metrics,genai-traces" required:"true"`
	Endpoint                  string             `flag:"endpoint" desc:"URL of the OTLP endpoint. Must use HTTPS." required:"true"`
	AuthHeaderName            string             `flag:"auth-header-name" desc:"Name of the header that authenticates to the endpoint, such as Authorization." required:"true"`
	AdditionalHeaders         []string           `flag:"additional-header" desc:"Another header to send with each export request, as KEY=VALUE. Repeatable, up to 3."`
	Enabled                   OptionalFlag[bool] `flag:"enabled" desc:"Whether to start exporting. Defaults to true."`
	MetricsTemporality        string             `flag:"metrics-temporality" desc:"For --type metrics: send counters and histograms as cumulative totals, or as deltas since the previous point (required by Datadog). Defaults to cumulative." enum:"cumulative,delta"`
	EnrollExistingDeployments bool               `flag:"enroll-existing-deployments" desc:"For an enabled --type metrics export: also export metrics from the organization's existing deployments. Deployments created while metrics export is enabled are automatically enrolled."`
}

type OrgTelemetryExportListFlags struct {
	CommandFlags
}

type OrgTelemetryExportDescribeFlags struct {
	CommandFlags

	ID string `flag:"id" desc:"ID of the export. Run 'baseten org telemetry-export list' to find it." required:"true"`
}

type OrgTelemetryExportUpdateFlags struct {
	CommandFlags

	ID                     string             `flag:"id" desc:"ID of the export. Run 'baseten org telemetry-export list' to find it." required:"true"`
	Endpoint               string             `flag:"endpoint" desc:"New URL of the OTLP endpoint. Must use HTTPS."`
	AuthHeaderName         string             `flag:"auth-header-name" desc:"New name of the authentication header."`
	RotateAuthHeader       bool               `flag:"rotate-auth-header" desc:"Replace the authentication header value. Enter the new value at the hidden prompt or pipe it to stdin."`
	AdditionalHeaders      []string           `flag:"additional-header" desc:"Header to send with each export request, as KEY=VALUE, replacing all of the export's additional headers. Repeatable, up to 3."`
	ClearAdditionalHeaders bool               `flag:"clear-additional-headers" desc:"Remove all additional headers. Keeps the authentication header. Cannot be used with --additional-header."`
	Enabled                OptionalFlag[bool] `flag:"enabled" desc:"Whether to export. Pass false to pause the export."`
	MetricsTemporality     string             `flag:"metrics-temporality" desc:"For a metrics export: send counters and histograms as cumulative totals, or as deltas since the previous point (required by Datadog)." enum:"cumulative,delta"`
}
