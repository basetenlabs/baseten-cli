package cmd

import (
	"time"

	"github.com/basetenlabs/baseten-go/client/managementapi"
)

var commandModel = Command{
	Name:    "model",
	Summary: "Manage Baseten models",
	Description: "Create, list, and push Baseten models.\n\n" +
		"Authentication is via 'baseten auth login' or the BASETEN_API_KEY environment variable.",
	Children: []Command{
		{
			Name:      "push",
			ArgsUsage: "[--dir DIR | --file FILE]",
			Summary:   "Push a model directory or config file as a new model or deployment",
			Description: "Build a model archive, upload it to Baseten, and create either a new " +
				"model or a new deployment of an existing model.\n\n" +
				"The current directory is used by default; pass --dir to push a model " +
				"directory at another path. For a model defined entirely by its config, " +
				"pass --file to push only that config file, or --file - to read it from stdin.\n\n" +
				"The model is identified by the `model_name` field in config.yaml. " +
				"Use --override-name to override that for this push only.\n\n" +
				"--instance-type, the autoscaling flags and --request-backpressure-policy configure the new " +
				"deployment. With --environment, the environment also keeps them once the " +
				"promotion completes. --autoscaling-schedule-update-json and the --override-* " +
				"promotion flags apply only to the promotion into --environment, so they require it.",
			Flags: ModelPushFlags{},
			Output: &CommandOutput[ModelPushResult]{
				TextDescription: "Narrative summary on stdout: success banner, deployment status, " +
					"log/predict URLs and example next-step commands. Under --output json the " +
					"narrative is redirected to stderr so stdout stays a clean JSON document.",
				JSONDescription: "Under --dry-run no upload or deployment happens; the push is " +
					"validated, upload credentials are requested, and stdout is the empty JSON " +
					"object `{}`. Otherwise stdout is the full model+deployment result.",
				Examples: []CommandExample{
					{
						Description: "Push the current directory as a new deployment.",
						Command:     "baseten model push",
					},
					{
						Description: "Push and stream build/runtime logs until the deployment is active.",
						Command:     "baseten model push --tail --wait",
					},
					{
						Description: "Push a config-only model from a single file.",
						Command:     "baseten model push --file llama.yaml",
					},
					{
						Description: "Push to staging with new replica bounds for the deployment and the environment.",
						Command:     "baseten model push --environment staging --min-replica 2 --max-replica 8",
					},
					{
						Description: "Push a deployment with its own replica bounds, without promoting it.",
						Command:     "baseten model push --min-replica 1 --max-replica 2",
					},
					{
						Description: "Push to production, rolling this promotion out gradually.",
						CommandLines: []string{
							"baseten model push --environment production",
							"--override-rolling-deploy true --override-max-surge-percent 10",
						},
					},
				},
				JQExample: CommandExample{
					Description: "Print the new deployment's predict URL.",
					Command:     "baseten model push --jq '.predict_url'",
				},
			},
		},
		{
			Name:      "watch",
			ArgsUsage: "[--dir DIR]",
			Summary:   "Watch a model directory and live-patch its development deployment",
			Description: "Watch a model directory and patch the model's development deployment " +
				"in place on every change, skipping a full rebuild.\n\n" +
				"The current directory is used by default; pass --dir to watch a model " +
				"directory at another path. The model is identified by the `model_name` " +
				"field in that directory's config.yaml, like 'baseten model push'.\n\n" +
				"The model must already have a development deployment; if it does not, " +
				"run 'baseten model push --develop' (or 'baseten model push --watch') first.\n\n" +
				"Runs until interrupted. Some changes cannot be expressed as a patch " +
				"(removing config.yaml, or any change under the data directory); the " +
				"watcher reports these and you must re-push.",
			Flags: ModelWatchFlags{},
			Output: &CommandOutput[JSONUndefined]{
				JSONOutputUnimportant: true,
				TextDescription: "Streams patch and sync status to stderr as changes are applied. " +
					"Runs until interrupted and produces no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Watch the current directory against its model's development deployment.",
						Command:     "baseten model watch",
					},
					{
						Description: "Watch another directory and hot-reload on model-code changes.",
						Command:     "baseten model watch --dir ./my-model --hot-reload",
					},
				},
			},
		},
		{
			Name:        "list",
			Summary:     "List models",
			Description: "List Baseten models.",
			Flags:       ModelListFlags{},
			Output: &CommandOutput[managementapi.Models]{
				TextDescription: "Table with columns: ID, NAME, TEAM, DEPLOYMENTS, CREATED. " +
					"When no models exist, prints \"No models found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List all models accessible to the caller.",
						Command:     "baseten model list",
					},
					{
						Description: "List only models in a specific team.",
						Command:     "baseten model list --team my-team",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the model IDs.",
					Command:     "baseten model list --jq '.models[].id'",
				},
			},
		},
		{
			Name:        "describe",
			Summary:     "Describe a model",
			Description: "Describe a Baseten model.",
			Flags:       ModelDescribeFlags{},
			Output: &CommandOutput[managementapi.Model]{
				TextDescription: "Field-per-line summary: ID, Name, Team, Deployments, " +
					"Instance, Production, Development, Created. Optional fields are omitted " +
					"when unset.",
				Examples: []CommandExample{
					{
						Description: "Describe a model by ID.",
						Command:     "baseten model describe --model-id <model-id>",
					},
					{
						Description: "Describe a model by name.",
						Command:     "baseten model describe --model-name <name>",
					},
				},
				JQExample: CommandExample{
					Description: "Print the production deployment ID.",
					Command:     "baseten model describe --model-id <model-id> --jq '.production_deployment_id'",
				},
			},
		},
		{
			Name:    "predict",
			Summary: "Run a prediction against a model",
			Description: "POST a JSON request to a model and write the response to stdout.\n\n" +
				"Targets the production environment by default. Use --environment, " +
				"--deployment-id, or --regional to target something else.\n\n" +
				"Streaming responses (Transfer-Encoding: chunked) are passed through " +
				"as they arrive. For machine-readable streaming JSON from OpenAI-compatible " +
				"models, use --output jsonl.\n\n" +
				"Use --verbose to write the request URL and response headers to stderr.",
			Flags: ModelPredictFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "The model's response body, passed through verbatim. May be JSON, " +
					"plain text, or binary, and may stream when the model uses chunked " +
					"transfer encoding or SSE.",
				JSONDescription: "Under --output json, binary frames are base64-encoded under a " +
					"'body' key. Under --output jsonl, each SSE or binary chunk is emitted as " +
					"its own record, one per line.",
				Examples: []CommandExample{
					{
						Description: "Send an inline JSON body.",
						Command:     `baseten model predict --model-id <model-id> --data '{"prompt":"hello"}'`,
					},
					{
						Description: "Send a request body from a file.",
						Command:     "baseten model predict --model-id <model-id> --file request.json",
					},
				},
				JQExample: CommandExample{
					Description: "Extract a field when the model returns JSON.",
					Command:     `baseten model predict --model-id <model-id> --data '{"x":1}' --jq '.result'`,
				},
			},
		},
		{
			Name:    "delete",
			Summary: "Delete a model",
			Description: "Delete a Baseten model and all of its deployments.\n\n" +
				"Prompts for the model name to confirm the deletion. Pass --yes to " +
				"skip the prompt. When stdin is not a terminal, --yes is required.",
			Flags: ModelDeleteFlags{},
			Output: &CommandOutput[managementapi.ModelTombstone]{
				TextDescription: "On success, prints \"Deleted model <name> (<id>)\" to stderr; no " +
					"stdout output.",
				Examples: []CommandExample{
					{
						Description: "Delete by ID without confirmation.",
						Command:     "baseten model delete --model-id <model-id> --yes",
					},
					{
						Description: "Delete by name with interactive confirmation.",
						Command:     "baseten model delete --model-name <name>",
					},
				},
				JQExample: CommandExample{
					Description: "Print the deleted model's ID.",
					Command:     "baseten model delete --model-id <model-id> --yes --jq '.id'",
				},
			},
		},
		{
			Name:    "rename",
			Summary: "Rename a model",
			Description: "Change a model's name. The new name must be unique within the model's team.\n\n" +
				"Renaming does not change the model ID, endpoints, or deployments. Pushes that " +
				"still use the old `model_name` create another model or target a model that now " +
				"uses that name, so update config.yaml after renaming.\n\n" +
				"Run 'baseten model describe' to see the current values.",
			Flags: ModelRenameFlags{},
			Output: &CommandOutput[managementapi.Model]{
				TextDescription: "On success, prints \"Renamed model <id> to <name>\" and a reminder to " +
					"update `model_name` in config.yaml to stderr (also under --output json); no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Rename by ID.",
						Command:     "baseten model rename --model-id <model-id> --new-name my-model-v2",
					},
					{
						Description: "Rename by name, scoped to a team.",
						Command:     "baseten model rename --model-name <name> --team <team> --new-name my-model-v2",
					},
				},
				JQExample: CommandExample{
					Description: "Print the model's new name.",
					Command:     "baseten model rename --model-id <model-id> --new-name my-model-v2 --jq '.name'",
				},
			},
		},
		{
			Name:    "audit-logs",
			Summary: "List audit-log entries for a model",
			Description: "List audit-log entries scoped to a single model, newest first.\n\n" +
				"Returns up to --limit entries (default 20) across the full history by default. " +
				"Use --start/--end or --since to scope the time window, and the filter flags " +
				"(--event-type-group, --source, --user-id, --deployment-id, --environment, --search) " +
				"to narrow results within the model.\n\n" +
				"For machine-readable streaming, prefer --output jsonl over --output json.",
			Flags: ModelAuditLogsFlags{},
			Output: &CommandOutput[managementapi.AuditLogEntry]{
				JSONArrayStreamed: true,
				TextDescription: "Table with columns: TIME, ACTOR, EVENT, SOURCE. When no entries " +
					"match, prints \"No audit-log entries found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List the 20 most recent audit-log entries for a model.",
						Command:     "baseten model audit-logs --model-id <model-id>",
					},
					{
						Description: "List promote events for a model over the last 30 days.",
						Command:     "baseten model audit-logs --model-name <name> --since 30d --event-type-group promoted",
					},
				},
				JQExample: CommandExample{
					Description: "Stream each entry's event type as a JSONL stream.",
					Command:     "baseten model audit-logs --model-id <model-id> --output jsonl --jq '.event_type'",
				},
			},
		},
		{
			Name:    "instance-types",
			Summary: "List available instance types and prices",
			Description: "List the instance types the organization can deploy models on, with the " +
				"price the organization pays for each, sorted by price.\n\n" +
				"Pass an instance type's ID to 'baseten model push --instance-type' or use it as " +
				"`resources.instance_type` in config.yaml.",
			Flags: ModelInstanceTypesFlags{},
			Output: &CommandOutput[managementapi.InstanceTypePrices]{
				TextDescription: "Table with columns: ID, $/MIN, VCPU, RAM, GPU, VRAM. When no instance " +
					"types are available, prints \"No instance types found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List instance types and prices.",
						Command:     "baseten model instance-types",
					},
				},
				JQExample: CommandExample{
					Description: "Print the IDs of H100 instance types.",
					Command: "baseten model instance-types " +
						"--jq '.instance_types[].instance_type | select(.gpu_type == \"H100\") | .id'",
				},
			},
		},
		commandModelDeployment,
		commandModelEnvironment,
		commandModelImage,
	},
}

// ModelPushResult is the JSON output of `baseten model push` on a successful
// non-dry-run push.
type ModelPushResult struct {
	Model      managementapi.Model      `json:"model"`
	Deployment managementapi.Deployment `json:"deployment"`
	PredictURL string                   `json:"predict_url"`
	LogsURL    string                   `json:"logs_url"`
}

// ModelRefFlags identifies a model by ID or by name (with optional --team for
// disambiguation across teams in the same org). Embedded by commands that act
// on a specific model.
type ModelRefFlags struct {
	ModelID   string `flag:"model-id" desc:"ID of the model." oneof:"model-ref"`
	ModelName string `flag:"model-name" desc:"Name of the model. Use --team to disambiguate when the same name exists in multiple teams." oneof:"model-ref"`
	Team      string `flag:"team" desc:"Team name or ID. Only valid with --model-name."`
}

// ModelRenameFlags configures `baseten model rename`. The new name is --new-name
// rather than --name, which would read as identifying the model being renamed.
type ModelRenameFlags struct {
	CommandFlags
	ModelRefFlags

	NewName string `flag:"new-name" desc:"New name for the model, unique within its team." required:"true"`
}

// AutoscalingSettingsFlags is the shared autoscaling flag set for
// `baseten model deployment update-autoscaling` and its environment twin. Each
// field is a pointer because the settings endpoints patch only what the request
// body carries: a nil field means the flag was never passed, so that setting is
// left unchanged rather than reset.
type AutoscalingSettingsFlags struct {
	MinReplica                  OptionalFlag[int] `flag:"min-replica" desc:"Minimum number of replicas." group:"autoscaling" group-pri:"200"`
	MaxReplica                  OptionalFlag[int] `flag:"max-replica" desc:"Maximum number of replicas." group:"autoscaling"`
	AutoscalingWindow           OptionalFlag[int] `flag:"autoscaling-window" desc:"Timeframe of traffic considered for autoscaling decisions, in seconds." group:"autoscaling"`
	ScaleDownDelay              OptionalFlag[int] `flag:"scale-down-delay" desc:"Waiting period before scaling down any active replica, in seconds." group:"autoscaling"`
	ConcurrencyTarget           OptionalFlag[int] `flag:"concurrency-target" desc:"Number of requests per replica before scaling up." group:"autoscaling"`
	TargetUtilizationPercentage OptionalFlag[int] `flag:"target-utilization-percentage" desc:"Target utilization percentage for scaling up and down." group:"autoscaling"`
	TargetInFlightTokens        OptionalFlag[int] `flag:"target-in-flight-tokens" desc:"Target number of in-flight tokens for autoscaling decisions. Early access only." group:"autoscaling"`
	MaxScaleDownRate            OptionalFlag[int] `flag:"max-scale-down-rate" desc:"Maximum percentage of replicas that can be removed per autoscaling window (1-50). For example, 20 means at most 20% of replicas are removed per window." group:"autoscaling"`
}

// RequestBackpressureFlags is the shared policy flag for
// `baseten model deployment update-request-backpressure` and its environment
// twin. Passing null clears an existing policy, which the API treats as
// distinct from omitting the field.
type RequestBackpressureFlags struct {
	Policy OptionalFlag[string] `flag:"policy" desc:"Backpressure policy to apply. Pass null to clear an existing policy." enum:"queue-on-full,reject-on-full" nullable:"true" required:"true"`
}

// PromotionSettingsOverrideFlags is the --override-* flag set for
// `baseten model deployment promote` and `baseten model push`: promotion
// settings for one promotion only.
type PromotionSettingsOverrideFlags struct {
	OverrideRedeployOnPromotion      OptionalFlag[bool]   `flag:"override-redeploy-on-promotion" desc:"For this promotion only, whether to create a new deployment with a copy of the image." group:"promotion override" group-pri:"300"`
	OverrideRollingDeploy            OptionalFlag[bool]   `flag:"override-rolling-deploy" desc:"For this promotion only, whether to use rolling deploy orchestration." group:"promotion override"`
	OverridePromotionCleanupStrategy OptionalFlag[string] `flag:"override-promotion-cleanup-strategy" desc:"For this promotion only, the cleanup strategy to use after it completes." enum:"keep,scale-to-zero,deactivate" group:"promotion override"`

	OverrideRollingDeployStrategy    OptionalFlag[string] `flag:"override-rolling-deploy-strategy" desc:"For this promotion only, the rolling deploy strategy." enum:"replica" group:"promotion override"`
	OverrideMaxSurgePercent          OptionalFlag[int]    `flag:"override-max-surge-percent" desc:"For this promotion only, the maximum surge percentage for rolling deploys." group:"promotion override"`
	OverrideMaxUnavailablePercent    OptionalFlag[int]    `flag:"override-max-unavailable-percent" desc:"For this promotion only, the maximum unavailable percentage for rolling deploys." group:"promotion override"`
	OverrideStabilizationTimeSeconds OptionalFlag[int]    `flag:"override-stabilization-time-seconds" desc:"For this promotion only, the stabilization time for rolling deploys, in seconds." group:"promotion override"`
	OverrideReplicaOverheadPercent   OptionalFlag[int]    `flag:"override-replica-overhead-percent" desc:"For this promotion only, the replica overhead percentage for rolling deploys." group:"promotion override"`
}

// LogFlags is the shared log-query flag set for `baseten model deployment logs`
// and `baseten model environment logs`. Both commands accept the same window,
// filter, and tail flags; only the log source differs.
type LogFlags struct {
	Tail bool `flag:"tail" desc:"Stream new logs as they arrive until the deployment leaves a runnable state or you interrupt with Ctrl-C. Cannot be combined with the time-range or filter flags. For machine-readable streaming, prefer --output jsonl over --output json."`

	Start time.Time     `flag:"start" desc:"Start of the log time range. Accepts ISO 8601 (e.g. '2026-05-14', '2026-05-14T12:00:00', '2026-05-14T12:00:00Z'). Values without a timezone designator are interpreted in the local timezone. Default is 30 minutes before the end. Window must be at most 7 days."`
	End   time.Time     `flag:"end" desc:"End of the log time range. Accepts ISO 8601; values without a timezone designator are interpreted in the local timezone. Default is now. Window must be at most 7 days."`
	Since time.Duration `flag:"since" desc:"Shortcut for fetching logs from a relative time ago until now. Accepts a duration (e.g. '30m', '1h30m') or '<N>d' (e.g. '3d'). Maximum '7d'. Mutually exclusive with --start and --end."`

	Limit int `flag:"limit" desc:"Maximum number of log lines to return, paging backward from the end of the window. Use 0 for no limit (every log line in the window). Not applicable with --tail." default:"5000"`

	// PageSize is the per-request fetch size while paging. Hidden; exists so
	// tests can force multiple pages without generating a full page of logs.
	PageSize int `flag:"page-size" hidden:"true" desc:"Log lines fetched per backend request while paging." default:"1000"`

	MinLevel      string   `flag:"min-level" desc:"Only return logs at or above this severity level." enum:"debug,info,warning,error"`
	Includes      []string `flag:"includes" desc:"Case-sensitive substring that must appear in the log message. May be repeated; all must match."`
	Excludes      []string `flag:"excludes" desc:"Case-sensitive substring; lines containing it are dropped. May be repeated."`
	SearchPattern string   `flag:"search-pattern" desc:"RE2 regular expression matched against the log message. Prefer --includes and --excludes for plain substring matches."`
	Replica       string   `flag:"replica" desc:"Only return logs emitted by this replica (5-char short ID)."`
	RequestID     string   `flag:"request-id" desc:"Only return logs tagged with this inference request ID."`
}

// MetricsFlags is the shared metric-query flag set for `baseten model deployment
// metrics`, `baseten model environment metrics`, and `baseten model-api metrics`.
// All accept the same mode, window, and metric-selection flags; only the metric
// source differs.
type MetricsFlags struct {
	Mode string `flag:"mode" desc:"Aggregation mode. 'current' returns an instantaneous snapshot at now; 'summary' aggregates the whole window into one value per metric; 'series' returns evenly-spaced points across the window. --start/--end/--since are only meaningful for summary and series." enum:"current,summary,series" default:"current"`

	Start time.Time     `flag:"start" desc:"Start of the metrics time range. Accepts ISO 8601 (e.g. '2026-05-14', '2026-05-14T12:00:00', '2026-05-14T12:00:00Z'). Values without a timezone designator are interpreted in the local timezone. If omitted, the server defaults the start to one hour before the end. Window must be at most 7 days."`
	End   time.Time     `flag:"end" desc:"End of the metrics time range. Accepts ISO 8601; values without a timezone designator are interpreted in the local timezone. If omitted, the server defaults the end to now. Window must be at most 7 days."`
	Since time.Duration `flag:"since" desc:"Shortcut for a window from a relative time ago until now. Accepts a duration (e.g. '30m', '1h30m') or '<N>d' (e.g. '3d'). Maximum '7d'. Mutually exclusive with --start and --end."`

	Metric []string `flag:"metric" desc:"Name of a metric to return; see https://docs.baseten.co/observability/export-metrics/supported-metrics for the available names. May be repeated. When omitted, a default set is returned."`

	NoChart bool `flag:"no-chart" desc:"For --mode series, emit a per-step table instead of sparklines."`
}

// ModelPushFlags configures `baseten model push`.
type ModelPushFlags struct {
	CommandFlags

	Dir  string `flag:"dir" desc:"Model directory to push. Defaults to the current directory when --file is not set."`
	File string `flag:"file" desc:"Config file to push on its own, for models defined entirely by their config. Use - for stdin. Only this file is uploaded, as the model's config.yaml. Mutually exclusive with --dir."`

	Team string `flag:"team" desc:"Team the model belongs to. Only valid for new models."`

	DryRun bool `flag:"dry-run" desc:"Validate the push and request upload credentials without uploading or creating anything."`

	Environment                string `flag:"environment" desc:"Stable environment to push to. Run 'baseten model environment list' to see a model's environments."`
	CreateEnvironmentIfMissing bool   `flag:"create-environment-if-missing" desc:"Create the environment named by --environment when the model does not have it yet. Without this, pushing to an environment that does not exist fails. Only meaningful for an environment other than production, which every model has."`
	DeploymentName             string `flag:"deployment-name" desc:"Human-readable name for the new deployment."`
	Region                     string `flag:"region" desc:"Slug of the region to deploy the model in. Defaults to a region Baseten selects. Run 'baseten org regions' to see the slugs available."`

	NoBuildCache bool   `flag:"no-build-cache" desc:"Force a full rebuild without using cached layers."`
	Labels       string `flag:"labels" desc:"User-provided labels for the deployment as a JSON object, e.g. '{\"team\":\"ml\",\"priority\":1}'."`

	IncludeGitInfo bool `flag:"include-git-info" desc:"Attach the git commit, latest tag, commits since that tag, and whether there are uncommitted changes, when the model directory is in a git repository."`

	Tail bool `flag:"tail" desc:"Stream build and runtime logs to stderr after pushing. Logs are always text-formatted; use 'baseten model deployment logs --tail' for structured log streaming."`
	Wait bool `flag:"wait" desc:"Block until the deployment is active. Exits non-zero on a terminal-failure status."`

	Develop     bool `flag:"develop" desc:"Push as a development deployment: the model's single mutable dev slot, created if absent and overwritten in place otherwise. Incompatible with --environment and --deployment-name."`
	Deactivated bool `flag:"deactivated" desc:"Create the deployment deactivated: return its model and deployment IDs without building or starting any replicas until activated. Cannot be combined with --develop, --watch, --environment, --wait, or --tail."`

	Watch            bool `flag:"watch" desc:"After pushing, watch the model directory and live-patch the development deployment on change. Implies --develop."`
	WatchHotReload   bool `flag:"watch-hot-reload" desc:"With --watch, hot-reload the running container when every change is to model code; mixed changes fall back to a cold patch."`
	WatchNoKeepalive bool `flag:"watch-no-keepalive" desc:"With --watch, let the development deployment scale to zero while watching. By default it is kept warm by periodic pings."`

	DeployTimeout string `flag:"deploy-timeout" desc:"Deployment timeout as a duration (e.g. 30m, 1h); allowed range 10m to 24h."`

	OverrideName            string `flag:"override-name" desc:"Override the model_name from config.yaml for this push only. The on-disk config.yaml is not modified."`
	PreserveEnvInstanceType bool   `flag:"preserve-env-instance-type" desc:"Keep the target environment's current instance type instead of applying the one from config.yaml. Only meaningful when an environment is targeted."`
	InstanceType            string `flag:"instance-type" desc:"Instance type for the new deployment, for example A10Gx4x16, instead of the one in config.yaml. With --environment, the environment keeps it once the promotion completes. See https://docs.baseten.co/deployment/resources for the available types. Cannot be combined with --preserve-env-instance-type."`

	RequestBackpressurePolicy     OptionalFlag[string] `flag:"request-backpressure-policy" desc:"Backpressure policy for the new deployment. With --environment, the environment keeps it once the promotion completes. Pass null to clear the policy." enum:"queue-on-full,reject-on-full" nullable:"true"`
	AutoscalingScheduleUpdateJSON OptionalFlag[string] `flag:"autoscaling-schedule-update-json" desc:"Autoscaling schedule changes for the environment, applied when the promotion completes, as a JSON object with schedules, delete_schedules, and timezone. Same shape and values as autoscaling_schedule_settings on the environment update API, for example cadence DAILY. Requires --environment."`
	AutoscalingSettingsFlags
	PromotionSettingsOverrideFlags

	DisableArchiveDownload bool `flag:"disable-archive-download" desc:"Disable archive download for the new model. Only valid for new models."`
}

// ModelWatchFlags configures `baseten model watch`.
type ModelWatchFlags struct {
	CommandFlags

	Dir string `flag:"dir" desc:"Model directory to watch. Defaults to the current directory." default:"."`

	Team string `flag:"team" desc:"Team the model belongs to. Use to disambiguate when the same model_name exists in multiple teams."`

	HotReload   bool `flag:"hot-reload" desc:"Hot-reload the running container when every change is to model code; mixed changes fall back to a cold patch."`
	NoKeepalive bool `flag:"no-keepalive" desc:"Let the development deployment scale to zero while watching. By default it is kept warm by periodic pings."`
}

// ModelListFlags configures `baseten model list`.
type ModelListFlags struct {
	CommandFlags

	Team string `flag:"team" desc:"Team name or ID to scope the listing to. Defaults to all teams the caller can see."`
}

// ModelDescribeFlags configures `baseten model describe`.
type ModelDescribeFlags struct {
	CommandFlags
	ModelRefFlags
}

// ModelDeleteFlags configures `baseten model delete`.
type ModelDeleteFlags struct {
	CommandFlags
	ModelRefFlags

	Yes bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}

// ModelPredictFlags configures `baseten model predict`.
type ModelPredictFlags struct {
	CommandFlags
	ModelRefFlags

	Environment    string `flag:"environment" desc:"Environment to target (e.g. production, development). Defaults to production. Mutually exclusive with --deployment-id, --deployment-name, and --regional. Run 'baseten model environment list' to see a model's environments."`
	DeploymentID   string `flag:"deployment-id" desc:"Specific deployment to target. Mutually exclusive with --environment, --deployment-name, and --regional."`
	DeploymentName string `flag:"deployment-name" desc:"Name of the deployment to target. Mutually exclusive with --environment, --deployment-id, and --regional."`
	Regional       string `flag:"regional" desc:"Regional environment name; routes via the regional hostname. Mutually exclusive with --environment, --deployment-id, and --deployment-name."`

	Data string `flag:"data" desc:"Inline JSON request body. The shape is the deployed model's own input schema; see https://docs.baseten.co/inference/calling-your-model." oneof:"predict-input"`
	File string `flag:"file" desc:"Path to a JSON file containing the request body. Use '-' for stdin." oneof:"predict-input"`

	Websocket bool `flag:"websocket" desc:"Use the WebSocket predict endpoint. Sends the body as one frame, reads one frame back, then closes. Not for multi-message or back-and-forth sessions."`
}

// ModelAuditLogsFlags configures `baseten model audit-logs`. It reuses the
// shared AuditLogFlags, scoped to a single model via ModelRefFlags.
type ModelAuditLogsFlags struct {
	CommandFlags
	ModelRefFlags
	AuditLogFlags
}

type ModelInstanceTypesFlags struct {
	CommandFlags
}
