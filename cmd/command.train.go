package cmd

import (
	"time"

	"github.com/basetenlabs/baseten-go/client/managementapi"
)

// commandTrain groups the `baseten train` subcommands.
var commandTrain = Command{
	Name:    "train",
	Summary: "Manage training projects and jobs",
	Children: []Command{
		commandTrainCapacity,
		commandTrainCheckpoint,
		commandTrainInit,
		commandTrainJob,
		commandTrainProject,
		commandTrainPush,
		commandTrainWorkstation,
	},
}

// commandTrainInit scaffolds a training project. Delegated to truss, which owns
// the project template and the example downloads.
var commandTrainInit = Command{
	Name:    "init",
	Summary: "Scaffold a training project",
	Description: "Create a training project directory, either empty from the built-in template " +
		"or from one of the published training examples.\n\n" +
		"This command needs no credentials: it only writes files, and the examples are " +
		"downloaded from a public repository.",
	Flags: TrainInitFlags{},
	Output: &CommandOutput[TrussDelegatedResult]{
		JSONOutputUnimportant: true,
		TextDescription: "A line per directory created, naming where it was written. With " +
			"--list-examples, the available example names, one per line.",
		JSONDescription: "Under --output json the text output goes to stderr and stdout is an empty " +
			"object: this command reports nothing structured yet.",
		Examples: []CommandExample{
			{
				Description: "Scaffold an empty training project.",
				Command:     "baseten train init --dir ./my-training",
			},
			{
				Description: "List the available examples.",
				Command:     "baseten train init --list-examples",
			},
			{
				Description: "Download two examples into the current directory.",
				Command:     "baseten train init --example sft-lora --example grpo",
			},
		},
	},
}

// commandTrainPush runs a training job from a local config. Delegated to truss,
// which evaluates the Python config and uploads the code archive.
var commandTrainPush = Command{
	Name:    "push",
	Summary: "Run a training job from a local config",
	Description: "Create and start a training job, uploading the config file's directory as the " +
		"job's code.\n\n" +
		"The config is a Python file that defines the training project and its job, so it " +
		"is executed rather than read. The flags below override what it declares.\n\n" +
		"Returns once the job is created. Follow it with " +
		"'baseten train job logs --job-id <id> --tail'.",
	Flags: TrainPushFlags{},
	Output: &CommandOutput[TrussDelegatedResult]{
		JSONOutputUnimportant: true,
		TextDescription: "A confirmation that the job was created, with its ID, the commands to " +
			"follow it, and a link to it in the Baseten UI.",
		JSONDescription: "Under --output json the text output goes to stderr and stdout is an empty " +
			"object: this command reports nothing structured yet.",
		Examples: []CommandExample{
			{
				Description: "Run a training job from a config file.",
				Command:     "baseten train push --config config.py",
			},
			{
				Description: "Run a named job on eight H200s over spot capacity.",
				Command:     "baseten train push --config config.py --job-name sweep-3 --accelerator H200:8 --spot",
			},
			{
				Description: "Run a job that opens an interactive session if it fails.",
				Command:     "baseten train push --config config.py --interactive on-failure --interactive-timeout 2h",
			},
		},
	},
}

// commandTrainWorkstation groups the `baseten train workstation` subcommands.
var commandTrainWorkstation = Command{
	Name:    "workstation",
	Summary: "Manage SSH workstations on training infrastructure",
	Children: []Command{
		{
			Name:    "create",
			Summary: "Create an SSH workstation",
			Description: "Create an SSH workstation: a training job that holds GPUs for an " +
				"interactive session instead of running a training script.\n\n" +
				"Pass --node-count for a multi-node workstation, where SLURM is set up across the " +
				"nodes and each node gets all its GPUs unless --gpu-count says otherwise. Connect once " +
				"the job is running.",
			Flags: TrainWorkstationCreateFlags{},
			Output: &CommandOutput[TrussDelegatedResult]{
				JSONOutputUnimportant: true,
				TextDescription: "A confirmation that the workstation was created, with the ssh host of " +
					"each node and the commands to view its logs or stop it.",
				JSONDescription: "Under --output json the text output goes to stderr and stdout is an empty " +
					"object: this command reports nothing structured yet.",
				Examples: []CommandExample{
					{
						Description: "Create a single-GPU workstation.",
						Command:     "baseten train workstation create",
					},
					{
						Description: "Create a four-node workstation with checkpoint storage.",
						Command:     "baseten train workstation create --node-count 4 --enable-checkpointing --checkpoint-volume-size 512",
					},
				},
			},
		},
	},
}

// commandTrainCapacity groups the `baseten train capacity` subcommands.
var commandTrainCapacity = Command{
	Name:    "capacity",
	Summary: "Manage training GPU capacity",
	Children: []Command{
		{
			Name:    "describe",
			Summary: "Describe training GPU capacity",
			Description: "Describe the organization's training GPU limits and current usage, per GPU type.\n\n" +
				"Per-team limits are listed below the organization totals when any are set.",
			Flags: TrainCapacityDescribeFlags{},
			Output: &CommandOutput[managementapi.GetTrainingGpuCapacityResponse]{
				TextDescription: "An organization table with columns: GPU TYPE, IN USE, LIMIT, BASELINE, then a " +
					"per-team table with a leading TEAM column when teams have limits set.",
				Examples: []CommandExample{
					{
						Description: "Describe training GPU capacity.",
						Command:     "baseten train capacity describe",
					},
				},
				JQExample: CommandExample{
					Description: "Print the organization's H100 limit.",
					Command:     "baseten train capacity describe --jq '.gpu_capacities[] | select(.gpu_type == \"H100\") | .limit'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a team's training GPU limit",
			Description: "Update the maximum concurrent GPUs of one type that a team may use.\n\n" +
				"The limit is per GPU type, so raising H100 leaves other types alone.",
			Flags: TrainCapacityUpdateFlags{},
			Output: &CommandOutput[managementapi.PatchTeamTrainingGpuCapacityResponse]{
				TextDescription: "On success, prints the team, GPU type, and new limit to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Raise a team's H100 limit.",
						Command:     "baseten train capacity update --team research --gpu-type H100 --max-gpus 32",
					},
				},
				JQExample: CommandExample{
					Description: "Print the applied limit.",
					Command:     "baseten train capacity update --team research --gpu-type H100 --max-gpus 32 --jq '.team_gpu_capacity.limit'",
				},
			},
		},
	},
}

// commandTrainCheckpoint groups the `baseten train checkpoint` subcommands.
var commandTrainCheckpoint = Command{
	Name:    "checkpoint",
	Summary: "Inspect training job checkpoints",
	Children: []Command{
		{
			Name:    "list",
			Summary: "List a training job's checkpoints",
			Description: "List the checkpoints a training job has synced, newest first.\n\n" +
				"Checkpoints only appear for jobs that enabled checkpointing.",
			Flags: TrainCheckpointListFlags{},
			Output: &CommandOutput[managementapi.GetTrainingJobCheckpointsResponse]{
				TextDescription: "Table with columns: ID, TYPE, BASE MODEL, SIZE, SYNC, CREATED. " +
					"When the job has no checkpoints, prints \"No checkpoints found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List a job's checkpoints.",
						Command:     "baseten train checkpoint list --job-id p7qr9qv",
					},
					{
						Description: "List a job's checkpoints oldest first.",
						Command:     "baseten train checkpoint list --job-id p7qr9qv --direction asc",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the checkpoint IDs.",
					Command:     "baseten train checkpoint list --job-id p7qr9qv --jq '.checkpoints[].checkpoint_id'",
				},
			},
		},
		{
			Name:    "files",
			Summary: "List presigned URLs for a job's checkpoint files",
			Description: "List presigned download URLs for the files of a training job's checkpoints.\n\n" +
				"The URLs are short-lived.\n\n" +
				"For machine-readable streaming, prefer --output jsonl over --output json.",
			Flags: TrainCheckpointFilesFlags{},
			Output: &CommandOutput[managementapi.CheckpointFile]{
				JSONArrayStreamed: true,
				TextDescription: "Table with columns: NODE, NAME, SIZE, MODIFIED, URL. " +
					"When there are no files, prints \"No checkpoint files found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List every checkpoint file of a job.",
						Command:     "baseten train checkpoint files --job-id p7qr9qv",
					},
					{
						Description: "Save the URLs to a file for a download script.",
						Command:     "baseten train checkpoint files --job-id p7qr9qv --output json > checkpoint-urls.json",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the download URLs.",
					Command:     "baseten train checkpoint files --job-id p7qr9qv --output jsonl --jq '.url'",
				},
			},
		},
		{
			Name:    "deploy",
			Summary: "Deploy a training job's checkpoints",
			Description: "Deploy a training job's LoRA checkpoints as a model served by vLLM.\n\n" +
				"Without --config, the checkpoints and the model that serves them are chosen " +
				"interactively. Pass --config for a repeatable deploy: it is a Python file " +
				"defining a DeployCheckpointsConfig, so it is executed rather than read.\n\n" +
				"The generated model config is written to disk either way, so a deploy can be " +
				"re-run or edited by hand afterward.",
			Flags: TrainCheckpointDeployFlags{},
			Output: &CommandOutput[TrussDelegatedResult]{
				JSONOutputUnimportant: true,
				TextDescription: "The new model and deployment IDs with links to the deployment's logs, " +
					"the path the model config was written to, and an example request naming the " +
					"deployed checkpoints. With --dry-run, only the config path.",
				JSONDescription: "Under --output json the text output goes to stderr and stdout is an empty " +
					"object: this command reports nothing structured yet.",
				Examples: []CommandExample{
					{
						Description: "Deploy a job's checkpoints, choosing them interactively.",
						Command:     "baseten train checkpoint deploy --job-id p7qr9qv",
					},
					{
						Description: "Deploy the checkpoints a config file names.",
						Command:     "baseten train checkpoint deploy --config ./deploy_checkpoints.py",
					},
					{
						Description: "Generate the model config without deploying.",
						Command:     "baseten train checkpoint deploy --job-id p7qr9qv --dry-run --config-out-dir ./generated",
					},
				},
			},
		},
	},
}

// commandTrainJob groups the `baseten train job` subcommands.
var commandTrainJob = Command{
	Name:    "job",
	Summary: "Manage training jobs",
	Children: []Command{
		{
			Name:    "list",
			Summary: "List training jobs",
			Description: "List training jobs, newest first.\n\n" +
				"Lists every job in projects your teams can access. Pass --project to narrow to " +
				"one project, or --status to narrow to particular job states.",
			Flags: TrainJobListFlags{},
			Output: &CommandOutput[managementapi.SearchTrainingJobsResponse]{
				TextDescription: "Table with columns: ID, PROJECT, NAME, STATUS, INSTANCE TYPE, NODES, CREATED. " +
					"When no jobs match, prints \"No training jobs found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List every training job you can see.",
						Command:     "baseten train job list",
					},
					{
						Description: "List the running jobs of one project.",
						Command:     "baseten train job list --project my-project --status running",
					},
					{
						Description: "List jobs oldest first.",
						Command:     "baseten train job list --direction asc",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the job IDs.",
					Command:     "baseten train job list --jq '.training_jobs[].id'",
				},
			},
		},
		{
			Name:        "describe",
			Summary:     "Describe a training job",
			Description: "Describe a training job by ID, including its project, compute, and checkpoint sync state.",
			Flags:       TrainJobDescribeFlags{},
			Output: &CommandOutput[managementapi.GetTrainingJobResponse]{
				TextDescription: "A field-per-line summary of the job and its project.",
				Examples: []CommandExample{
					{
						Description: "Describe a job.",
						Command:     "baseten train job describe --job-id p7qr9qv",
					},
				},
				JQExample: CommandExample{
					Description: "Print the job's current status.",
					Command:     "baseten train job describe --job-id p7qr9qv --jq '.training_job.current_status'",
				},
			},
		},
		{
			Name:    "logs",
			Summary: "Fetch logs for a training job",
			Description: "Fetch logs for a training job.\n\n" +
				"Without --tail, returns the logs in a time window; with --tail, streams new logs " +
				"until the job stops producing them or you interrupt with Ctrl-C.",
			Flags: TrainJobLogsFlags{},
			Output: &CommandOutput[managementapi.GetLogsResponse]{
				TextDescription: "One log line per row, timestamped. With --output jsonl, one JSON log record per line.",
				Examples: []CommandExample{
					{
						Description: "Fetch the last 30 minutes of logs.",
						Command:     "baseten train job logs --job-id p7qr9qv",
					},
					{
						Description: "Stream logs as they arrive.",
						Command:     "baseten train job logs --job-id p7qr9qv --tail",
					},
					{
						Description: "Fetch a day of error logs.",
						Command:     "baseten train job logs --job-id p7qr9qv --since 1d --min-level error",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the log messages.",
					Command:     "baseten train job logs --job-id p7qr9qv --jq '.message'",
				},
			},
		},
		{
			Name:    "metrics",
			Summary: "Report resource metrics for a training job",
			Description: "Report CPU, memory, GPU, and storage metrics for a training job.\n\n" +
				"Each series is reported as its most recent sample. Pass --start and --end, or " +
				"--since, to select the window the samples come from.",
			Flags: TrainJobMetricsFlags{},
			Output: &CommandOutput[managementapi.GetTrainingJobMetricsResponse]{
				TextDescription: "Table with columns: METRIC, NODE, VALUE, MEASURED.",
				Examples: []CommandExample{
					{
						Description: "Report a job's latest metrics.",
						Command:     "baseten train job metrics --job-id p7qr9qv",
					},
					{
						Description: "Report metrics sampled over the last hour.",
						Command:     "baseten train job metrics --job-id p7qr9qv --since 1h",
					},
				},
				JQExample: CommandExample{
					Description: "Print the GPU utilization series.",
					Command:     "baseten train job metrics --job-id p7qr9qv --jq '.gpu_utilization'",
				},
			},
		},
		{
			Name:    "stop",
			Summary: "Stop a training job",
			Description: "Stop a running or queued training job.\n\n" +
				"Stopping is not reversible: use 'baseten train job recreate' to run the same " +
				"configuration again. Checkpoints already synced remain accessible.",
			Flags: TrainJobStopFlags{},
			Output: &CommandOutput[managementapi.StopTrainingJobResponse]{
				TextDescription: "On success, prints the stopped job's ID to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Stop a job, confirming interactively.",
						Command:     "baseten train job stop --job-id p7qr9qv",
					},
					{
						Description: "Stop a job without confirmation, for scripts.",
						Command:     "baseten train job stop --job-id p7qr9qv --yes",
					},
				},
				JQExample: CommandExample{
					Description: "Print the stopped job's status.",
					Command:     "baseten train job stop --job-id p7qr9qv --yes --jq '.training_job.current_status'",
				},
			},
		},
		{
			Name:    "recreate",
			Summary: "Recreate a training job",
			Description: "Create a new training job from an existing job's configuration.\n\n" +
				"The original job is left as it is. The new job gets a new ID and starts from the " +
				"beginning.",
			Flags: TrainJobRecreateFlags{},
			Output: &CommandOutput[managementapi.RecreateTrainingJobResponse]{
				TextDescription: "On success, prints the new job's ID to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Rerun a job's configuration.",
						Command:     "baseten train job recreate --job-id p7qr9qv",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the new job's ID.",
					Command:     "baseten train job recreate --job-id p7qr9qv --jq '.training_job.id'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a queued training job's priority or capacity",
			Description: "Update a queued training job's queue priority, its availability model, or both. " +
				"Higher priorities are dequeued first, and the availability model selects the capacity " +
				"the job is admitted under, so a job waiting on full standard capacity can be moved to " +
				"spot without resubmitting.\n\n" +
				"Only jobs in the PENDING state can be updated. Pass at least one of --priority or " +
				"--availability-model.",
			Flags: TrainJobUpdateFlags{},
			Output: &CommandOutput[managementapi.UpdateTrainingJobResponse]{
				TextDescription: "On success, prints the job's ID and what changed to stderr; no stdout output.",
				Examples: []CommandExample{
					{
						Description: "Raise a queued job's priority.",
						Command:     "baseten train job update --job-id p7qr9qv --priority 10",
					},
					{
						Description: "Move a queued job onto spot capacity so it can dequeue sooner.",
						Command:     "baseten train job update --job-id p7qr9qv --availability-model spot",
					},
				},
				JQExample: CommandExample{
					Description: "Print the job's new priority.",
					Command:     "baseten train job update --job-id p7qr9qv --priority 10 --jq '.training_job.priority'",
				},
			},
		},
		{
			Name:    "download",
			Summary: "Download a training job's artifacts",
			Description: "Download the code archive that was uploaded with a training job as an " +
				"uncompressed tar.\n\n" +
				"Exactly one of --out-file or --out-dir is required. --out-file writes the " +
				"raw tar bytes; --out-dir extracts the tar into the directory. Use " +
				"--overwrite to replace an existing file or write into a non-empty directory.\n\n" +
				"This is the job's input code, not its checkpoints; use " +
				"'baseten train checkpoint files' for those.",
			Flags: TrainJobDownloadFlags{},
			Output: &CommandOutput[TrainJobDownloadResult]{
				TextDescription: "Writes the artifact to disk; prints progress and the final destination " +
					"path to stderr; no stdout output.",
				JSONDescription: "On success, stdout is a JSON object naming the job, with either " +
					"out_file or out_dir set to the path written.",
				Examples: []CommandExample{
					{
						Description: "Extract a job's code into a directory.",
						Command:     "baseten train job download --job-id p7qr9qv --out-dir ./job-code",
					},
					{
						Description: "Save the archive as a tar file instead of extracting it.",
						Command:     "baseten train job download --job-id p7qr9qv --out-file job.tar",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the destination path.",
					Command:     "baseten train job download --job-id p7qr9qv --out-file job.tar --jq '.out_file'",
				},
			},
		},
		commandTrainJobSession,
	},
}

// commandTrainJobSession groups the `baseten train job session` subcommands.
var commandTrainJobSession = Command{
	Name:    "session",
	Summary: "Manage a training job's interactive sessions",
	Children: []Command{
		{
			Name:    "describe",
			Summary: "Describe a training job's interactive sessions",
			Description: "Describe the interactive sessions of a training job, one per replica.\n\n" +
				"Only replicas with a live session are listed, so a job whose session has not " +
				"started yet reports none.",
			Flags: TrainJobSessionDescribeFlags{},
			Output: &CommandOutput[managementapi.GetAuthCodesResponse]{
				TextDescription: "Table with columns: REPLICA, SESSION, AUTH URL, EXPIRES. " +
					"When no session is live, prints \"No interactive sessions found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "Show a job's interactive sessions.",
						Command:     "baseten train job session describe --job-id p7qr9qv",
					},
				},
				JQExample: CommandExample{
					Description: "Print the first replica's auth URL.",
					Command:     "baseten train job session describe --job-id p7qr9qv --jq '.auth_codes[0].auth_url'",
				},
			},
		},
		{
			Name:    "update",
			Summary: "Update a training job's interactive sessions",
			Description: "Update the timeout or trigger of every live interactive session of a training job.\n\n" +
				"Only replicas with a live session are updated, as listed by " +
				"'baseten train job session describe'. Pass at least one of --timeout, --no-timeout, " +
				"or --trigger. Every session is attempted; the command fails if any update fails.",
			Flags: TrainJobSessionUpdateFlags{},
			Output: &CommandOutput[TrainJobSessionUpdateResult]{
				TextDescription: "On success, prints each replica's update to stderr; no stdout output.",
				JSONDescription: "On success, stdout is a JSON object naming the job, with one entry per " +
					"session holding its replica, the updated session, and a summary of what changed.",
				Examples: []CommandExample{
					{
						Description: "Push back the expiry of a job's on-startup sessions by two hours.",
						Command:     "baseten train job session update --job-id p7qr9qv --timeout 2h",
					},
					{
						Description: "Keep a job's sessions up until the job ends.",
						Command:     "baseten train job session update --job-id p7qr9qv --no-timeout",
					},
				},
				JQExample: CommandExample{
					Description: "Print each session's new expiry.",
					Command:     "baseten train job session update --job-id p7qr9qv --timeout 2h --jq '.sessions[].interactive_session.expires_at'",
				},
			},
		},
	},
}

// commandTrainProject groups the `baseten train project` subcommands.
var commandTrainProject = Command{
	Name:    "project",
	Summary: "Manage training projects",
	Children: []Command{
		{
			Name:        "list",
			Summary:     "List training projects",
			Description: "List the training projects your teams can access, newest first.",
			Flags:       TrainProjectListFlags{},
			Output: &CommandOutput[managementapi.ListTrainingProjectsResponse]{
				TextDescription: "Table with columns: ID, NAME, TEAM, LATEST JOB, LATEST STATUS, CREATED. " +
					"When there are no projects, prints \"No training projects found.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "List your training projects.",
						Command:     "baseten train project list",
					},
				},
				JQExample: CommandExample{
					Description: "Print just the project names.",
					Command:     "baseten train project list --jq '.training_projects[].name'",
				},
			},
		},
		commandTrainProjectCache,
	},
}

// commandTrainProjectCache groups the `baseten train project cache` subcommands.
var commandTrainProjectCache = Command{
	Name:    "cache",
	Summary: "Inspect a training project's cache",
	Children: []Command{
		{
			Name:    "describe",
			Summary: "Describe a training project's cache contents",
			Description: "Describe the files in a training project's shared cache, largest first.\n\n" +
				"The cache is shared by every job in the project and persists between runs.",
			Flags: TrainProjectCacheDescribeFlags{},
			Output: &CommandOutput[managementapi.GetCacheSummaryResponse]{
				TextDescription: "A total size line, then a table with columns: PATH, TYPE, SIZE, PERMISSIONS, MODIFIED. " +
					"When the cache is empty, prints \"Cache is empty.\" to stderr.",
				Examples: []CommandExample{
					{
						Description: "Describe a project's cache.",
						Command:     "baseten train project cache describe --project my-project",
					},
					{
						Description: "Sort the cache listing by path.",
						Command:     "baseten train project cache describe --project my-project --sort path",
					},
				},
				JQExample: CommandExample{
					Description: "Print the cached file paths.",
					Command:     "baseten train project cache describe --project my-project --jq '.file_summaries[].path'",
				},
			},
		},
	},
}

// TrainJobRefFlags identifies a training job. The project is resolved from the
// job ID, so callers never pass one: every job endpoint is nested under a
// project, but the search endpoint returns the owning project with the job.
type TrainJobRefFlags struct {
	JobID string `flag:"job-id" desc:"ID of the training job." required:"true"`
}

// TrainCapacityDescribeFlags configures `baseten train capacity describe`.
type TrainCapacityDescribeFlags struct {
	CommandFlags
}

// TrainCapacityUpdateFlags configures `baseten train capacity update`.
type TrainCapacityUpdateFlags struct {
	CommandFlags

	Team    string `flag:"team" desc:"Team name or ID whose limit changes. Run 'baseten org team list' to see teams." required:"true"`
	GPUType string `flag:"gpu-type" desc:"GPU type the limit applies to (for example H100)." required:"true"`
	MaxGPUs int    `flag:"max-gpus" desc:"Maximum concurrent GPUs of this type the team may use." required:"true"`
}

// TrainCheckpointListFlags configures `baseten train checkpoint list`.
type TrainCheckpointListFlags struct {
	CommandFlags
	TrainJobRefFlags

	Direction string `flag:"direction" desc:"Sort order by creation time: 'desc' (newest first) or 'asc' (oldest first)." enum:"asc,desc" default:"desc"`
}

// TrainCheckpointFilesFlags configures `baseten train checkpoint files`.
type TrainCheckpointFilesFlags struct {
	CommandFlags
	TrainJobRefFlags
}

// TrainCheckpointDeployFlags configures `baseten train checkpoint deploy`.
// The job is optional here, unlike [TrainJobRefFlags], because a config file can
// name the checkpoints on its own.
type TrainCheckpointDeployFlags struct {
	CommandFlags
	TrussAuthFlags

	JobID        string `flag:"job-id" desc:"Training job whose checkpoints are deployed. Required unless --config names them."`
	Config       string `flag:"config" desc:"Python file defining a DeployCheckpointsConfig: which checkpoints deploy and the model that serves them. The type is documented at https://docs.baseten.co/reference/sdk/training#deploycheckpointsconfig."`
	ConfigOutDir string `flag:"config-out-dir" desc:"Directory the generated model config is written to. Defaults to a directory under ./truss_configs."`
	DryRun       bool   `flag:"dry-run" desc:"Write the generated model config without deploying anything."`
}

// TrainInitFlags configures `baseten train init`.
type TrainInitFlags struct {
	CommandFlags
	// Scaffolding writes files and downloads public examples, so no credential
	// is forwarded and TrussFlags is embedded rather than TrussAuthFlags.
	TrussFlags

	Dir          string   `flag:"dir" desc:"Directory to create. Defaults to ./truss-train-init for an empty project, or the current directory when examples are named."`
	Example      []string `flag:"example" desc:"Name of a published training example to download instead of the empty template. Repeatable."`
	ListExamples bool     `flag:"list-examples" desc:"List the available example names and exit."`
}

// TrainPushFlags configures `baseten train push`.
type TrainPushFlags struct {
	CommandFlags
	TrussAuthFlags

	Config string `flag:"config" desc:"Python file defining the training project and its job." required:"true"`

	JobName string `flag:"job-name" desc:"Name for the training job. Defaults to a generated name."`
	Team    string `flag:"team" desc:"Team name or ID that owns the training project. Run 'baseten org team list' to see teams."`

	Accelerator string `flag:"accelerator" desc:"Accelerator type and count, for example 'H200:8'. Overrides the config. Supported hardware is documented at https://docs.baseten.co/training/concepts/basics."`
	NodeCount   int    `flag:"node-count" desc:"Number of compute nodes. Overrides the config."`
	Entrypoint  string `flag:"entrypoint" desc:"Command the job runs. Overrides the config."`
	Priority    int    `flag:"priority" desc:"Queue priority. Higher values are dequeued first."`
	Spot        bool   `flag:"spot" desc:"Run on interruptible spot capacity, overriding the config. Checkpointing your own progress is up to you."`
	RuntimeOIDC bool   `flag:"runtime-oidc" desc:"Mount a Baseten OIDC token at $B10_OIDC_TOKEN_PATH in the training container, overriding the config."`

	Interactive        string        `flag:"interactive" desc:"Start an interactive session on this trigger." enum:"on-startup,on-failure,on-demand"`
	InteractiveTimeout time.Duration `flag:"interactive-timeout" desc:"How long an interactive session stays up, as a duration in whole minutes (e.g. '90m', '2h')."`
}

// TrainWorkstationCreateFlags configures `baseten train workstation create`.
type TrainWorkstationCreateFlags struct {
	CommandFlags
	TrussAuthFlags

	Accelerator string `flag:"accelerator" desc:"GPU accelerator type." default:"H100"`
	GPUCount    int    `flag:"gpu-count" desc:"Number of GPUs per node, 1 to 8. Defaults to 1, or to a full node with --node-count."`
	NodeCount   int    `flag:"node-count" desc:"Number of nodes, for a multi-node workstation."`
	Image       string `flag:"image" desc:"Docker base image the workstation runs."`
	Spot        bool   `flag:"spot" desc:"Run on interruptible spot capacity."`
	RDMA        bool   `flag:"rdma" desc:"Give the workstation RDMA network devices (RoCE), on clusters that support it."`

	Project string `flag:"project" desc:"Training project that owns the workstation. Defaults to 'workstation-<accelerator>'."`
	Team    string `flag:"team" desc:"Team name or ID that owns the training project. Run 'baseten org team list' to see teams."`

	Orchestrator string `flag:"orchestrator" desc:"Multi-node orchestrator set up across the nodes." enum:"slurm" default:"slurm"`

	EnableCheckpointing  bool   `flag:"enable-checkpointing" desc:"Attach checkpoint storage to the workstation."`
	CheckpointPath       string `flag:"checkpoint-path" desc:"Path inside the container where checkpoints are written."`
	CheckpointVolumeSize int    `flag:"checkpoint-volume-size" desc:"Size of the checkpoint volume in GiB."`
	CheckpointFromJob    string `flag:"checkpoint-from-job" desc:"Training job whose latest checkpoint the workstation starts from."`
}

// TrainJobListFlags configures `baseten train job list`.
type TrainJobListFlags struct {
	CommandFlags

	Project   string   `flag:"project" desc:"Only list jobs in this training project, by name or ID."`
	Status    []string `flag:"status" desc:"Only list jobs in these states: pending, created, deploying, deploy-failed, running, completed, failed, stopped, preempted. Repeatable."`
	Direction string   `flag:"direction" desc:"Sort order by creation time: 'desc' (newest first) or 'asc' (oldest first)." enum:"asc,desc" default:"desc"`
}

// TrainJobDescribeFlags configures `baseten train job describe`.
type TrainJobDescribeFlags struct {
	CommandFlags
	TrainJobRefFlags
}

// TrainJobLogsFlags configures `baseten train job logs`.
type TrainJobLogsFlags struct {
	CommandFlags
	TrainJobRefFlags
	TrainLogFlags
}

// TrainLogFlags is the log-query flag set for `baseten train job logs`. Like
// Loops, the training logs endpoint supports only the window, limit, and
// severity filters, so the message and replica filters that model deployment
// logs accept are not offered here.
type TrainLogFlags struct {
	Tail bool `flag:"tail" desc:"Stream new logs as they arrive until the job stops producing them or you interrupt with Ctrl-C. Cannot be combined with the time-range or filter flags. For machine-readable streaming, prefer --output jsonl over --output json."`

	Start time.Time     `flag:"start" desc:"Start of the log time range. Accepts ISO 8601 (e.g. '2026-05-14', '2026-05-14T12:00:00', '2026-05-14T12:00:00Z'). Values without a timezone designator are interpreted in the local timezone. Default is 30 minutes before the end. Window must be at most 7 days."`
	End   time.Time     `flag:"end" desc:"End of the log time range. Accepts ISO 8601; values without a timezone designator are interpreted in the local timezone. Default is now. Window must be at most 7 days."`
	Since time.Duration `flag:"since" desc:"Shortcut for fetching logs from a relative time ago until now. Accepts a duration (e.g. '30m', '1h30m') or '<N>d' (e.g. '3d'). Maximum '7d'. Mutually exclusive with --start and --end."`

	Limit int `flag:"limit" desc:"Maximum number of log lines to return, paging backward from the end of the window. Use 0 for no limit (every log line in the window). Not applicable with --tail." default:"5000"`

	// PageSize is the per-request fetch size while paging. Hidden; exists so
	// tests can force multiple pages without generating a full page of logs.
	PageSize int `flag:"page-size" hidden:"true" desc:"Log lines fetched per backend request while paging." default:"1000"`

	MinLevel string `flag:"min-level" desc:"Only return logs at or above this severity level." enum:"debug,info,warning,error"`
}

// TrainJobMetricsFlags configures `baseten train job metrics`.
type TrainJobMetricsFlags struct {
	CommandFlags
	TrainJobRefFlags

	Start time.Time     `flag:"start" desc:"Start of the sample window. Accepts ISO 8601; values without a timezone designator are interpreted in the local timezone."`
	End   time.Time     `flag:"end" desc:"End of the sample window. Accepts ISO 8601; values without a timezone designator are interpreted in the local timezone. Default is now."`
	Since time.Duration `flag:"since" desc:"Shortcut for sampling from a relative time ago until now. Accepts a duration (e.g. '30m', '1h30m') or '<N>d' (e.g. '3d'). Mutually exclusive with --start and --end."`
}

// TrainJobStopFlags configures `baseten train job stop`.
type TrainJobStopFlags struct {
	CommandFlags
	TrainJobRefFlags

	Yes bool `flag:"yes" desc:"Skip the interactive confirmation prompt. Required when stdin is not a terminal."`
}

// TrainJobRecreateFlags configures `baseten train job recreate`.
type TrainJobRecreateFlags struct {
	CommandFlags
	TrainJobRefFlags
}

// TrainJobUpdateFlags configures `baseten train job update`.
type TrainJobUpdateFlags struct {
	CommandFlags
	TrainJobRefFlags

	Priority          int    `flag:"priority" desc:"New queue priority. Higher values are dequeued first."`
	AvailabilityModel string `flag:"availability-model" desc:"New capacity guarantee. 'standard' runs on capacity that is not preempted; 'spot' runs on interruptible capacity that may be preempted, and checkpointing your own progress is up to you." enum:"standard,spot"`
}

// TrainJobDownloadFlags configures `baseten train job download`.
type TrainJobDownloadFlags struct {
	CommandFlags
	TrainJobRefFlags

	OutFile   string `flag:"out-file" desc:"Save the artifact as an uncompressed tar file at this path." oneof:"download-out"`
	OutDir    string `flag:"out-dir" desc:"Extract the artifact tar into this directory." oneof:"download-out"`
	Overwrite bool   `flag:"overwrite" desc:"Allow overwriting an existing file or non-empty directory."`
}

// TrainJobDownloadResult is the JSON output of `baseten train job download`.
// The API returns presigned URLs rather than files, so the useful result is
// what landed on disk, which has no generated equivalent. Exactly one of
// OutFile or OutDir is set, matching whichever flag the caller passed.
type TrainJobDownloadResult struct {
	JobID   string `json:"job_id"`
	OutFile string `json:"out_file,omitempty"`
	OutDir  string `json:"out_dir,omitempty"`
}

// TrainJobSessionDescribeFlags configures `baseten train job session describe`.
type TrainJobSessionDescribeFlags struct {
	CommandFlags
	TrainJobRefFlags
}

// TrainJobSessionUpdateFlags configures `baseten train job session update`.
type TrainJobSessionUpdateFlags struct {
	CommandFlags
	TrainJobRefFlags

	Timeout   time.Duration `flag:"timeout" desc:"On on-startup sessions, extend the expiry by this duration; on others, set the timeout to it. A duration in whole minutes (e.g. '90m', '2h')."`
	NoTimeout bool          `flag:"no-timeout" desc:"Remove the session timeout so the session stays up until the job ends. Cannot be combined with --timeout."`
	Trigger   string        `flag:"trigger" desc:"New trigger for the session. Cannot be changed on on-startup sessions." enum:"on-startup,on-failure,on-demand"`
}

// TrainJobSessionUpdateResult is the JSON output of `baseten train job session
// update`: one entry per session updated.
type TrainJobSessionUpdateResult struct {
	JobID    string                      `json:"job_id"`
	Sessions []TrainJobSessionUpdateItem `json:"sessions"`
}

// TrainJobSessionUpdateItem is one session's update, keyed by the replica it
// runs on, which the update response itself does not carry.
type TrainJobSessionUpdateItem struct {
	ReplicaID string `json:"replica_id"`
	managementapi.PatchInteractiveSessionResponse
}

// TrainProjectListFlags configures `baseten train project list`.
type TrainProjectListFlags struct {
	CommandFlags
}

// TrainProjectCacheDescribeFlags configures `baseten train project cache describe`.
type TrainProjectCacheDescribeFlags struct {
	CommandFlags

	Project string `flag:"project" desc:"Training project to describe, by name or ID." required:"true"`
	Sort    string `flag:"sort" desc:"Sort the listing by 'size' (largest first) or 'path' (alphabetical)." enum:"size,path" default:"size"`
}
