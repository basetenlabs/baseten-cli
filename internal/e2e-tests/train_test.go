package e2etests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The training job is deliberately CPU-only: no accelerator means the backend
// resolves the CPU workload-plane row and the least expensive CPU instance
// type, so the whole lifecycle costs about what a CPU model deployment does.
// A GPU is needed to *train* something, and this test trains nothing: it
// checks that the CLI's train surface drives a real job end to end.
//
// The job writes a LoRA adapter config and then idles. Checkpoints are
// discovered by scanning the synced prefix for checkpoint-<N>/adapter_config.json
// and reading peft_type, base_model_name_or_path and r out of it, so that one
// file is a complete checkpoint as far as the platform is concerned, with no
// weights to produce or upload.
//
// The idle matters: the checkpoint sync sidecar loops until the job completes,
// sleeping 30s between passes, so a job that exits right after writing its
// checkpoint can finish before any pass picks the file up. Idling keeps the job
// RUNNING while the assertions run, and the Stop phase ends it.
const trainConfigTmpl = `from truss_train import definitions

CHECKPOINT_DIR = "%[1]s/%[2]s"
ADAPTER_CONFIG = "{\"peft_type\": \"LORA\", \"base_model_name_or_path\": \"%[3]s\", \"r\": %[4]d, \"lora_alpha\": 32}"

training_job = definitions.TrainingJob(
    image=definitions.Image(base_image="%[5]s"),
    # No accelerator, so this resolves to a CPU instance type. The memory
    # request has to cover the checkpoint sync sidecar as well as this
    # container, since both share the instance.
    compute=definitions.Compute(cpu_count=1, memory="%[6]s"),
    runtime=definitions.Runtime(
        start_commands=[
            "mkdir -p " + CHECKPOINT_DIR
            + " && echo '" + ADAPTER_CONFIG + "' > " + CHECKPOINT_DIR + "/adapter_config.json"
            + " && echo %[7]s"
            + " && sleep %[8]d"
        ],
        environment_variables={"%[9]s": "%[10]s"},
        checkpointing_config=definitions.CheckpointingConfig(
            enabled=True, checkpoint_path="%[1]s", volume_size_gib=%[11]d
        ),
    ),
)

training_project = definitions.TrainingProject(name="%[12]s", job=training_job)
`

// deployCheckpointsConfigTmpl is the --config for the delegated
// `train checkpoint deploy`. Everything the deploy needs is spelled out:
// truss prompts for any missing piece (checkpoints, model name, accelerator, HF
// secret) and those prompts fail rather than hang without a terminal.
//
// Paired with --dry-run, this renders a model config and stops: the backend
// returns before creating an oracle version, so nothing is deployed and no GPU
// is claimed.
const deployCheckpointsConfigTmpl = `from truss_train import definitions
from truss.base import truss_config

deploy_config = definitions.DeployCheckpointsConfig(
    checkpoint_details=definitions.CheckpointList(
        base_model_id="%[1]s",
        checkpoints=[
            definitions.LoRACheckpoint(
                training_job_id="%[2]s",
                checkpoint_name="%[3]s",
                lora_details=definitions.LoRADetails(rank=%[4]d),
            )
        ],
    ),
    model_name="%[5]s",
    runtime=definitions.DeployCheckpointsRuntime(
        environment_variables={"HF_TOKEN": definitions.SecretReference(name="%[6]s")}
    ),
    compute=definitions.Compute(
        accelerator=truss_config.AcceleratorSpec(
            accelerator=truss_config.Accelerator.H100, count=1
        )
    ),
)
`

const (
	// trainCheckpointPath is where the checkpoint volume is mounted, and
	// trainCheckpointName is the directory written under it. The name must match
	// checkpoint-<N> for the backend to recognize the directory as a checkpoint.
	trainCheckpointPath = "/mnt/ckpts"
	trainCheckpointName = "checkpoint-1"

	// trainCheckpointVolumeGiB is the checkpoint volume size. Only an upper
	// limit is enforced, and one adapter config needs none of it.
	trainCheckpointVolumeGiB = 10

	// trainBaseModel is recorded in the adapter config and read back as the
	// checkpoint's base model. Nothing downloads it.
	trainBaseModel = "Qwen/Qwen3-0.6B"
	trainLoRARank  = 16

	// trainBaseImage is small enough to pull in seconds. The job's start
	// commands run under sh, which is all the pod template requires.
	trainBaseImage = "alpine:3.21.3"

	// trainMemory covers this container plus the checkpoint sync sidecar, which
	// requests 4Gi of its own on the same instance.
	trainMemory = "8Gi"

	// trainLogMarker is echoed by the job and asserted by the Logs phase.
	trainLogMarker = "baseten-e2e-train-ready"

	// trainEnvVarName and trainEnvVarValue prove the environment reaches the
	// container: the marker line is echoed through the variable.
	trainEnvVarName  = "BASETEN_E2E_TRAIN"
	trainEnvVarValue = "ok"

	// trainIdleSeconds is how long the job idles after writing its checkpoint,
	// bounding how long the assertions have before it exits on its own. The
	// Stop phase normally ends it well before this elapses.
	trainIdleSeconds = 900
)

// TestE2ETrainLifecycle pushes a CPU-only training job with the delegated
// `train push`, drives the native train surface against it, deploys its
// checkpoint as a dry run through the delegated `train checkpoint deploy`, and
// stops it.
func TestE2ETrainLifecycle(t *testing.T) {
	// TODO: Investigate why the pushed job never leaves TRAINING_JOB_CREATED
	// in the e2e organization, then remove this.
	t.Skip("training jobs never start in the e2e organization")
	e := newE2E(t)
	tr := newTrainLifecycle(e)
	e.run("Init", tr.Init)
	e.run("Capacity", tr.Capacity)
	e.run("Project", tr.Project)
	e.run("Job", tr.Job)
	e.run("Logs", tr.Logs)
	e.run("Checkpoints", tr.Checkpoints)
	e.run("CheckpointDeployDryRun", tr.CheckpointDeployDryRun)
	e.run("Stop", tr.Stop)
}

// trainLifecycle holds the state shared across the lifecycle sub-tests.
// Created by [newTrainLifecycle], which performs the push and registers
// teardown.
type trainLifecycle struct {
	projectName string
	projectID   string
	jobName     string
	jobID       string
}

// trainJob is the subset of a training job the assertions read.
type trainJob struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	CurrentStatus string `json:"current_status"`
	InstanceType  struct {
		Name     string `json:"name"`
		GPUCount int    `json:"gpu_count"`
	} `json:"instance_type"`
	TrainingProject struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"training_project"`
}

// newTrainLifecycle writes the job config, pushes it, and registers cleanup.
// Fatals on setup failure so sub-tests can assume valid state.
func newTrainLifecycle(e *e2eEnv) *trainLifecycle {
	suffix := randomSuffix(e.T)
	tr := &trainLifecycle{
		projectName: fmt.Sprintf("cli-e2e-train-%s", suffix),
		jobName:     fmt.Sprintf("cli-e2e-job-%s", suffix),
	}

	// The pushed archive is the config's directory, so the config sits alone in
	// its own dir rather than beside the deploy config written later.
	configDir := filepath.Join(e.T.TempDir(), "job")
	e.NoError(os.MkdirAll(configDir, 0o755))
	configPath := filepath.Join(configDir, "config.py")
	e.NoError(os.WriteFile(configPath, []byte(fmt.Sprintf(trainConfigTmpl,
		trainCheckpointPath, trainCheckpointName, trainBaseModel, trainLoRARank,
		trainBaseImage, trainMemory, "$"+trainEnvVarName+" "+trainLogMarker, trainIdleSeconds,
		trainEnvVarName, trainEnvVarValue, trainCheckpointVolumeGiB, tr.projectName,
	)), 0o644))

	// Registered before the push so a job created by a push that then failed is
	// still stopped and its project removed.
	e.T.Cleanup(func() {
		if os.Getenv("BASETEN_E2E_KEEP_TRAIN_JOB") != "" {
			e.T.Logf("BASETEN_E2E_KEEP_TRAIN_JOB set; leaving project %q in place", tr.projectName)
			return
		}
		ctx, cancel := e.cleanupTimeout(60 * time.Second)
		defer cancel()
		if tr.jobID == "" {
			if job := tr.findJob(e, ctx); job != nil {
				tr.jobID, tr.projectID = job.ID, job.TrainingProject.ID
			}
		}
		if tr.jobID != "" {
			e.T.Logf("stopping training job %s", tr.jobID)
			if _, errOut, err := e.cliCtx(ctx, "train", "job", "stop", "--job-id", tr.jobID, "--yes"); err != nil {
				e.T.Logf("cleanup stop failed: %v\nstderr: %s", err, errOut)
			}
		}
		if tr.projectID == "" {
			return
		}
		// No native delete command for training projects, so go through the raw
		// API. Leaving the project behind would accumulate one per run.
		e.T.Logf("deleting training project %s (%s)", tr.projectName, tr.projectID)
		if _, errOut, err := e.cliCtx(ctx, "api", "management",
			"training_projects/"+tr.projectID, "-X", "DELETE"); err != nil {
			e.T.Logf("cleanup project delete failed: %v\nstderr: %s", err, errOut)
		}
	})

	// The delegated push reports nothing structured, so the job is found by
	// listing the project it created.
	// The push runs truss through `uv tool run`, so it can spend minutes
	// resolving that tool before it uploads anything.
	e.step("pushing training job %s to project %s", tr.jobName, tr.projectName)
	ctx, cancel := e.timeout(pushCLITimeout)
	defer cancel()
	e.mustCLICtx(ctx, "train", "push", "--config", configPath, "--job-name", tr.jobName)

	listCtx, listCancel := e.timeout(defaultCLITimeout)
	defer listCancel()
	job := tr.findJob(e, listCtx)
	e.NotNil(job, "pushed job %q not found in project %q", tr.jobName, tr.projectName)
	tr.jobID, tr.projectID = job.ID, job.TrainingProject.ID
	e.T.Logf("pushed training job %s in project %s", tr.jobID, tr.projectID)

	// The remaining phases need a container that has started: logs and
	// checkpoint sync both come from the running pod.
	var status string
	e.Eventually(func() bool {
		if current := tr.mustDescribeJob(e).CurrentStatus; current != status {
			status = current
			e.T.Logf("job status: %s", status)
		}
		return status == "TRAINING_JOB_RUNNING"
	}, 10*time.Minute, 5*time.Second, "job never reached running")
	return tr
}

// findJob returns the pushed job from the project's listing, or nil when it is
// not there yet. Errors are not fatal so this is safe to call from cleanup.
func (tr *trainLifecycle) findJob(e *e2eEnv, ctx context.Context) *trainJob {
	e.T.Helper()
	out, _, err := e.cliCtx(ctx, "train", "job", "list", "--project", tr.projectName, "--output", "json")
	if err != nil {
		return nil
	}
	var resp struct {
		TrainingJobs []trainJob `json:"training_jobs"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return nil
	}
	for _, job := range resp.TrainingJobs {
		if job.Name == tr.jobName {
			return &job
		}
	}
	return nil
}

// mustDescribeJob fetches the job by ID and fatals if the fetch fails.
func (tr *trainLifecycle) mustDescribeJob(e *e2eEnv) trainJob {
	e.T.Helper()
	out := e.mustCLI("train", "job", "describe", "--job-id", tr.jobID, "--output", "json")
	var resp struct {
		TrainingJob trainJob `json:"training_job"`
	}
	e.NoError(json.Unmarshal([]byte(out), &resp))
	return resp.TrainingJob
}

// Init covers the scaffolding command, which calls no API and so runs without a
// credential.
func (tr *trainLifecycle) Init(e *e2eEnv) {
	e.run("ListExamples", func(e *e2eEnv) {
		out := e.mustCLI("train", "init", "--list-examples")
		e.NotEmpty(strings.TrimSpace(out), "no examples listed")
	})

	e.run("EmptyProject", func(e *e2eEnv) {
		dir := filepath.Join(e.T.TempDir(), "scaffold")
		e.mustCLI("train", "init", "--dir", dir)
		// The template is a config the user edits plus the script it runs.
		for _, name := range []string{"config.py", "run.sh"} {
			_, err := os.Stat(filepath.Join(dir, name))
			e.NoError(err, "%s missing from scaffold", name)
		}
	})
}

func (tr *trainLifecycle) Capacity(e *e2eEnv) {
	out := e.mustCLI("train", "capacity", "describe", "--output", "json")
	var resp struct {
		GPUCapacities []struct {
			GPUType string `json:"gpu_type"`
		} `json:"gpu_capacities"`
	}
	e.NoError(json.Unmarshal([]byte(out), &resp))
}

// Project covers the project listing. `train project cache describe` is not
// covered: it 404s unless the project has a cache-enabled job, and enabling the
// cache would provision a cache volume and pin the project to one workload
// plane, which is more than this test should cost.
func (tr *trainLifecycle) Project(e *e2eEnv) {
	out := e.mustCLI("train", "project", "list", "--output", "json")
	var resp struct {
		TrainingProjects []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"training_projects"`
	}
	e.NoError(json.Unmarshal([]byte(out), &resp))
	for _, project := range resp.TrainingProjects {
		if project.ID == tr.projectID {
			e.Equal(tr.projectName, project.Name)
			return
		}
	}
	e.T.Fatalf("project %s (%s) missing from listing", tr.projectName, tr.projectID)
}

func (tr *trainLifecycle) Job(e *e2eEnv) {
	e.run("Describe", func(e *e2eEnv) {
		job := tr.mustDescribeJob(e)
		e.Equal(tr.jobID, job.ID)
		e.Equal(tr.jobName, job.Name)
		// The point of the whole test: no accelerator was requested, so the job
		// landed on a CPU instance.
		e.Zero(job.InstanceType.GPUCount, "expected a CPU instance, got %s", job.InstanceType.Name)
	})

	e.run("ListByStatus", func(e *e2eEnv) {
		out := e.mustCLI("train", "job", "list", "--project", tr.projectName,
			"--status", "running", "--output", "json")
		var resp struct {
			TrainingJobs []trainJob `json:"training_jobs"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Len(resp.TrainingJobs, 1)
		e.Equal(tr.jobID, resp.TrainingJobs[0].ID)
	})

	e.run("ListByUnmatchedStatus", func(e *e2eEnv) {
		out := e.mustCLI("train", "job", "list", "--project", tr.projectName,
			"--status", "completed", "--output", "json")
		var resp struct {
			TrainingJobs []trainJob `json:"training_jobs"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Empty(resp.TrainingJobs)
	})

	// `train job update` is not covered: the backend only allows a priority
	// change while a job is PENDING, waiting on capacity, which a CPU job never
	// is.

	e.run("Metrics", func(e *e2eEnv) {
		// A job this short may not have reported a sample yet, so this asserts
		// the query works rather than what it contains.
		out := e.mustCLI("train", "job", "metrics", "--job-id", tr.jobID, "--since", "30m", "--output", "json")
		e.NoError(json.Unmarshal([]byte(out), &struct{}{}))
	})

	e.run("SessionDescribe", func(e *e2eEnv) {
		// No interactive session was requested, so there is nothing to list.
		out := e.mustCLI("train", "job", "session", "describe", "--job-id", tr.jobID, "--output", "json")
		var resp struct {
			AuthCodes []struct {
				SessionID string `json:"session_id"`
			} `json:"auth_codes"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Empty(resp.AuthCodes)
	})
}

func (tr *trainLifecycle) Logs(e *e2eEnv) {
	collect := func(e *e2eEnv, extraArgs ...string) ([]logLine, error) {
		args := append([]string{"train", "job", "logs", "--job-id", tr.jobID,
			"--since", "1h", "--output", "jsonl"}, extraArgs...)
		out, _, err := e.cli(args...)
		if err != nil {
			return nil, err
		}
		var lines []logLine
		for _, raw := range strings.Split(strings.TrimSpace(out), "\n") {
			if raw == "" {
				continue
			}
			var ll logLine
			e.NoError(json.Unmarshal([]byte(raw), &ll))
			lines = append(lines, ll)
		}
		return lines, nil
	}

	// Log propagation lags the container starting, so poll until the marker the
	// job echoed is queryable.
	var lines []logLine
	e.Eventually(func() bool {
		got, err := collect(e)
		if err != nil {
			return false
		}
		lines = got
		for _, ll := range lines {
			if strings.Contains(ll.Message, trainLogMarker) {
				return true
			}
		}
		return false
	}, 3*time.Minute, 5*time.Second, "marker line never appeared in job logs")

	// The job echoes the marker through an environment variable it was
	// configured with, so the line proves the environment arrived too.
	var marker string
	for _, ll := range lines {
		if strings.Contains(ll.Message, trainLogMarker) {
			marker = ll.Message
		}
	}
	e.Contains(marker, trainEnvVarValue+" "+trainLogMarker)

	e.run("Limit", func(e *e2eEnv) {
		limited, err := collect(e, "--limit", "1")
		e.NoError(err)
		e.Len(limited, 1)
	})
}

func (tr *trainLifecycle) Checkpoints(e *e2eEnv) {
	type checkpoint struct {
		CheckpointID   string  `json:"checkpoint_id"`
		CheckpointType string  `json:"checkpoint_type"`
		BaseModel      *string `json:"base_model"`
		SizeBytes      int     `json:"size_bytes"`
	}

	// The sync sidecar walks the checkpoint directory every 30 seconds, and the
	// listing reads S3 directly, so the checkpoint shows up within a pass or two
	// of the job writing it.
	var found checkpoint
	e.Eventually(func() bool {
		out, _, err := e.cli("train", "checkpoint", "list", "--job-id", tr.jobID, "--output", "json")
		if err != nil {
			return false
		}
		var resp struct {
			Checkpoints []checkpoint `json:"checkpoints"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil {
			return false
		}
		for _, cp := range resp.Checkpoints {
			if cp.CheckpointID == trainCheckpointName {
				found = cp
				return true
			}
		}
		return false
	}, 4*time.Minute, 10*time.Second, "checkpoint %s never appeared", trainCheckpointName)

	// Type and base model are read out of the adapter config the job wrote.
	e.Equal("lora", strings.ToLower(found.CheckpointType))
	e.NotNil(found.BaseModel)
	e.Equal(trainBaseModel, *found.BaseModel)

	e.run("Files", func(e *e2eEnv) {
		out := e.mustCLI("train", "checkpoint", "files", "--job-id", tr.jobID, "--output", "json")
		var files []struct {
			RelativeFileName string `json:"relative_file_name"`
			SizeBytes        int    `json:"size_bytes"`
			URL              string `json:"url"`
		}
		e.NoError(json.Unmarshal([]byte(out), &files))
		e.NotEmpty(files)
		var names []string
		for _, f := range files {
			names = append(names, f.RelativeFileName)
			e.NotEmpty(f.URL, "%s has no presigned URL", f.RelativeFileName)
		}
		e.Contains(strings.Join(names, "\n"), trainCheckpointName+"/adapter_config.json")
	})
}

// CheckpointDeployDryRun exercises the delegated deploy: truss evaluates the
// Python config, the CLI's forwarded credential authenticates the GraphQL
// mutation behind it, and --dry-run means the backend renders the model config
// without creating a deployment.
func (tr *trainLifecycle) CheckpointDeployDryRun(e *e2eEnv) {
	hfSecret := os.Getenv("BASETEN_E2E_TEST_HF_SECRET_NAME")
	if hfSecret == "" {
		hfSecret = "hf_access_token"
	}
	configDir := e.T.TempDir()
	configPath := filepath.Join(configDir, "deploy_checkpoints.py")
	e.NoError(os.WriteFile(configPath, []byte(fmt.Sprintf(deployCheckpointsConfigTmpl,
		trainBaseModel, tr.jobID, trainCheckpointName, trainLoRARank,
		tr.projectName, hfSecret,
	)), 0o644))

	outDir := filepath.Join(configDir, "generated")
	e.mustCLI("train", "checkpoint", "deploy", "--job-id", tr.jobID,
		"--config", configPath, "--dry-run", "--config-out-dir", outDir)

	// The generated config is what a user edits and re-pushes, so the run is
	// only useful if it actually landed on disk.
	entries, err := os.ReadDir(outDir)
	e.NoError(err, "no config written to %s", outDir)
	e.NotEmpty(entries)
}

func (tr *trainLifecycle) Stop(e *e2eEnv) {
	e.mustCLI("train", "job", "stop", "--job-id", tr.jobID, "--yes")

	// Stopping is asynchronous, so the status settles a moment later.
	var status string
	e.Eventually(func() bool {
		if current := tr.mustDescribeJob(e).CurrentStatus; current != status {
			status = current
			e.T.Logf("job status: %s", status)
		}
		return status == "TRAINING_JOB_STOPPED"
	}, 3*time.Minute, 5*time.Second, "job never reported stopped")
}
