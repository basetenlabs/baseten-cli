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
				"to change it. Requires an organization admin.",
			Flags: OrgTelemetryExportCreateFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfig]{
				TextDescription: "Prints the new export's ID on stdout, and \"Created <type> telemetry export\" on stderr.",
				Examples: []CommandExample{
					{
						Description: "Export GenAI traces to Langfuse.",
						CommandLines: []string{
							"baseten org telemetry-export create --type genai-traces",
							"--endpoint https://cloud.langfuse.com/api/public/otel/v1/traces",
							"--auth-header-name Authorization --auth-header-value \"Basic $LANGFUSE_AUTH\"",
						},
					},
					{
						Description: "Export metrics to Datadog, which takes delta temporality.",
						CommandLines: []string{
							"baseten org telemetry-export create --type metrics",
							"--endpoint https://otlp.us5.datadoghq.com/v1/metrics --metrics-temporality delta",
							"--auth-header-name DD-API-KEY --auth-header-value \"$DD_API_KEY\"",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new export's ID.",
					CommandLines: []string{
						"baseten org telemetry-export create --type logs --endpoint <endpoint>",
						"--auth-header-name <name> --auth-header-value <value> --jq '.id'",
					},
				},
			},
		},
		{
			Name:    "describe",
			Summary: "Describe a telemetry export (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"Describe the organization's export of one kind of telemetry. The authentication header value " +
				"is never returned.",
			Flags: OrgTelemetryExportDescribeFlags{},
			Output: &CommandOutput[managementapi.TelemetryExportConfig]{
				TextDescription: "Field-per-line summary of the export. When the organization has no export of " +
					"that kind, prints \"No <type> telemetry export found.\" to stderr.",
				JSONDescription: "The export, or null when the organization has no export of that kind.",
				Examples: []CommandExample{
					{
						Description: "Describe the GenAI traces export.",
						Command:     "baseten org telemetry-export describe --type genai-traces",
					},
				},
				JQExample: CommandExample{
					Description: "Print the export's ID.",
					Command:     "baseten org telemetry-export describe --type genai-traces --jq '.id'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a telemetry export (PRE-RELEASE)",
			Description: orgTelemetryExportPrereleaseNotice +
				"Change an export's endpoint, credentials, headers or settings, or pause it with --enabled false. " +
				"Only the flags you pass change. Run 'baseten org telemetry-export describe' to find the ID. " +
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
						Command:     "baseten org telemetry-export update --id <id> --auth-header-value \"Basic $NEW_AUTH\"",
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
	AuthHeaderValue           string             `flag:"auth-header-value" desc:"Value of the authentication header. Stored as a secret and never returned." required:"true"`
	AdditionalHeaders         []string           `flag:"additional-header" desc:"Another header to send with each export request, as KEY=VALUE. Repeatable, up to 3."`
	Enabled                   OptionalFlag[bool] `flag:"enabled" desc:"Whether to start exporting. Defaults to true."`
	MetricsTemporality        string             `flag:"metrics-temporality" desc:"For --type metrics: send counters and histograms as cumulative totals, or as deltas since the previous point (required by Datadog). Defaults to cumulative." enum:"cumulative,delta"`
	EnrollExistingDeployments bool               `flag:"enroll-existing-deployments" desc:"For an enabled --type metrics export: also export metrics from the organization's existing deployments. Deployments created while metrics export is enabled are automatically enrolled."`
}

type OrgTelemetryExportDescribeFlags struct {
	CommandFlags

	Type string `flag:"type" desc:"Kind of telemetry: logs, metrics or genai-traces." enum:"logs,metrics,genai-traces" required:"true"`
}

type OrgTelemetryExportUpdateFlags struct {
	CommandFlags

	ID                     string             `flag:"id" desc:"ID of the export. Run 'baseten org telemetry-export describe' to find it." required:"true"`
	Endpoint               string             `flag:"endpoint" desc:"New URL of the OTLP endpoint. Must use HTTPS."`
	AuthHeaderName         string             `flag:"auth-header-name" desc:"New name of the authentication header."`
	AuthHeaderValue        string             `flag:"auth-header-value" desc:"New value of the authentication header. Stored as a secret and never returned."`
	AdditionalHeaders      []string           `flag:"additional-header" desc:"Header to send with each export request, as KEY=VALUE, replacing all of the export's additional headers. Repeatable, up to 3."`
	ClearAdditionalHeaders bool               `flag:"clear-additional-headers" desc:"Remove all additional headers. Keeps the authentication header. Cannot be used with --additional-header."`
	Enabled                OptionalFlag[bool] `flag:"enabled" desc:"Whether to export. Pass false to pause the export."`
	MetricsTemporality     string             `flag:"metrics-temporality" desc:"For a metrics export: send counters and histograms as cumulative totals, or as deltas since the previous point (required by Datadog)." enum:"cumulative,delta"`
}
