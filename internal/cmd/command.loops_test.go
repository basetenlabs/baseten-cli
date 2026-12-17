package cmd_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/basetenlabs/baseten-go/client"
)

const loopsExecJSON = `{"job_id":"job-123","project":{"id":"proj-1","name":"client"},"ssh_hostname":"training-job-job-123-0.ssh.baseten.co","start_command":"python client.py","environment_variables":["BASETEN_API_KEY"],"compute":{"cpu_count":16,"memory":"64Gi","accelerator":null,"gpu_count":null},"job":{"id":"job-123"}}`

func Test_Loops_Exec_StructuredOutput(t *testing.T) {
	for _, format := range []string{"json", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.stdout = loopsExecJSON
			h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--output", format, "--", "python", "client.py"))
			h.Require.JSONEq(loopsExecJSON, h.Stdout.String())
			h.Require.Contains(strings.Join(fake.only(t).Args, " "), "--output-format json")
		})
	}
}

func Test_Loops_Exec_ExplicitDirectory(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON
	dir := t.TempDir()
	external, err := filepath.Abs("../shared")
	h.Require.NoError(err)
	h.Require.NoError(h.Execute("loops", "exec", "--dir", dir, "--external-dir", "../shared", "--jq", ".job_id", "--", "python", "client.py"))
	h.Require.Equal(dir, fake.only(t).Dir)
	h.Require.Contains(fake.only(t).Args, external)
	h.Require.Equal("\"job-123\"\n", h.Stdout.String())
}

func Test_Loops_Exec_RejectsInvalidDirectory(t *testing.T) {
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "missing"), "command.loops.go"} {
		t.Run(dir, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			h.Require.Error(h.Execute("loops", "exec", "--dir", dir, "--", "python", "client.py"))
			h.Require.Contains(h.Stderr.String(), "--dir")
			h.Require.Empty(fake.calls)
		})
	}
}

func Test_Loops_Exec_RelativeDirectory(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON
	want, err := os.Getwd()
	h.Require.NoError(err)
	h.Require.NoError(h.Execute("loops", "exec", "--dir", ".", "--", "python", "client.py"))
	h.Require.Equal(want, fake.only(t).Dir)
}

func Test_Loops_Exec_RequiresDirectory(t *testing.T) {
	h, fake := newTrussHarness(t)
	h.Require.Error(h.Execute("loops", "exec", "--", "python", "client.py"))
	h.Require.Contains(h.Stderr.String(), "dir")
	h.Require.Empty(fake.calls)
}

func Test_Loops_Exec_RejectsMalformedResult(t *testing.T) {
	for _, output := range []string{"not JSON", "{}", "null", loopsExecJSON + "{}"} {
		t.Run(output, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.stdout = output
			h.Require.ErrorContains(h.Execute("loops", "exec", "--dir", t.TempDir(), "--", "python", "client.py"), "Truss")
			h.Require.NotContains(h.Stdout.String(), "Created")
		})
	}
}

const (
	loopsRunPath         = "/v1/loops/runs/r-1"
	loopsTrainerLogsPath = "/v1/loops/deployments/dep-1/logs"
	loopsTrainerPath     = "/v1/loops/deployments/dep-1"
	loopsSamplerLogsPath = "/v1/models/model-1/deployments/sdep-1/logs"
	loopsSamplerDepPath  = "/v1/models/model-1/deployments/sdep-1"
)

func Test_Loops_Exec_ForwardsFlagsCommandAndAuthToTruss(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{map[string]any{"id": "team-abc", "name": "research"}},
	})
	dir := t.TempDir()
	external, err := filepath.Abs("../shared")
	h.Require.NoError(err)

	h.Require.NoError(h.Execute(
		"loops", "exec",
		"--accelerator", "H100",
		"--gpu-count", "2",
		"--cpu-count", "32",
		"--memory", "128Gi",
		"--project-name", "orchestrator",
		"--image", "example.com/loops:latest",
		"--dir", dir,
		"--exclude-dir", ".git",
		"--exclude-dir", "artifacts",
		"--external-dir", "../shared",
		"--env", "MODE=train",
		"--env", "EMPTY=",
		"--env", "LIST=a,b",
		"--secret", "HF_TOKEN=hf-token",
		"--no-api-key",
		"--runtime-oidc",
		"--with-uv",
		"--team", "research",
		"--", "uv", "run", "python", "train.py", "--truss-version", "inside-command",
	))

	c := fake.only(t)
	h.Require.Equal([]string{
		"uv", "tool", "run", "truss@latest", "loops", "exec", "--output-format", "json",
		"--accelerator", "H100",
		"--gpu-count", "2",
		"--cpu-count", "32",
		"--memory", "128Gi",
		"--project-name", "orchestrator",
		"--image", "example.com/loops:latest",
		"--exclude-dir", ".git",
		"--exclude-dir", "artifacts",
		"--external-dir", external,
		"--env", "MODE=train",
		"--env", "EMPTY=",
		"--env", "LIST=a,b",
		"--secret", "HF_TOKEN=hf-token",
		"--no-api-key",
		"--runtime-oidc",
		"--with-uv",
		"--team", "research",
		"--non-interactive",
		"--", "uv", "run", "python", "train.py", "--truss-version", "inside-command",
	}, c.Args)
	h.Require.Contains(c.Env, "BASETEN_TRUSS_AUTH_API_KEY=test-key")
	h.Require.Contains(c.Env, "BASETEN_TRUSS_AUTH_REMOTE_URL=http://127.0.0.1:1")
}

func Test_Loops_Exec_DefaultsAndCommandFlagsAfterDelimiter(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON

	h.Require.NoError(h.Execute(
		"loops", "exec", "--dir", t.TempDir(), "--truss-version", "0.18.31", "--", "python", "client.py", "--tail", "--truss-executable", "client-value",
	))

	h.Require.Equal([]string{
		"uv", "tool", "run", "truss@0.18.31", "loops", "exec", "--output-format", "json",
		"--cpu-count", "16", "--memory", "64Gi", "--non-interactive",
		"--", "python", "client.py", "--tail", "--truss-executable", "client-value",
	}, fake.only(t).Args)
}

func Test_Loops_Exec_ProfileSelectsForwardedAuth(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "research", "https://research.example.com", "research-key", true, nil))

	h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--profile", "research", "--", "python", "client.py"))

	c := fake.only(t)
	h.Require.Contains(c.Env, "BASETEN_TRUSS_AUTH_API_KEY=research-key")
	h.Require.Contains(c.Env, "BASETEN_TRUSS_AUTH_REMOTE_URL=https://research.example.com")
}

func Test_Loops_Exec_NoForwardAuth(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON

	h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--truss-no-forward-auth", "--team", "team-abc", "--", "python", "client.py"))

	c := fake.only(t)
	h.Require.NotContains(strings.Join(c.Env, " "), "BASETEN_TRUSS_AUTH_")
	// Truss uses its own remote, so the team is forwarded as given, unresolved.
	h.Require.Subset(c.Args, []string{"--team", "team-abc"})
}

func Test_Loops_Exec_JSONReservesStdout(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON

	h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--output", "json", "--", "python", "client.py"))

	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	h.Require.Equal("job-123", result["job_id"])
	h.Require.NotContains(h.Stderr.String(), "job-123")
}

func Test_Loops_Exec_TextFormatsTrussResult(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = loopsExecJSON

	h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--", "python", "client.py"))

	h.Require.Equal("Created job job-123\nSSH: training-job-job-123-0.ssh.baseten.co\nFollow logs: baseten train job logs --job-id job-123 --tail\n", h.Stdout.String())
}

func Test_Loops_Exec_NoSSH(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.stdout = strings.Replace(loopsExecJSON, `"ssh_hostname":"training-job-job-123-0.ssh.baseten.co"`, `"ssh_hostname":null`, 1)
			h.Require.NoError(h.Execute("loops", "exec", "--dir", t.TempDir(), "--no-ssh", "--output", format, "--", "python", "client.py"))
			h.Require.Contains(fake.only(t).Args, "--no-ssh")
			if format == "json" {
				h.Require.JSONEq(fake.stdout, h.Stdout.String())
			} else {
				h.Require.Equal("Created job job-123\nFollow logs: baseten train job logs --job-id job-123 --tail\n", h.Stdout.String())
			}
		})
	}
}

func Test_Loops_Exec_PropagatesTrussFailure(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.exitCode = 7

	h.Require.Error(h.Execute("loops", "exec", "--dir", t.TempDir(), "--", "python", "client.py"))
	h.Require.Equal(7, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "truss: bad arguments")
}

func Test_Loops_Exec_PreservesTrussJSONError(t *testing.T) {
	for _, format := range []string{"json", "jsonl", "jq"} {
		t.Run(format, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.exitCode = 7
			fake.stdout = `{"error":{"message":"checkpoint unavailable","status_code":403}}`
			args := []string{"loops", "exec", "--dir", t.TempDir()}
			if format == "jq" {
				args = append(args, "--jq", ".job_id")
			} else {
				args = append(args, "--output", format)
			}
			h.Require.Error(h.Execute(append(args, "--", "python", "client.py")...))
			h.Require.Equal(7, h.ExitCode)
			h.Require.JSONEq(`{"error":{"message":"checkpoint unavailable","status_code":403}}`, h.Stdout.String())
			h.Require.Contains(h.Stderr.String(), "truss: bad arguments")
		})
	}
}

func Test_Loops_Exec_SubprocessFailureWithoutJSON(t *testing.T) {
	for _, output := range []string{"", "not JSON"} {
		t.Run(output, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.exitCode = 7
			fake.stdout = output
			h.Require.Error(h.Execute("loops", "exec", "--dir", t.TempDir(), "--output", "json", "--", "python", "client.py"))
			h.Require.Equal(7, h.ExitCode)
			var body struct {
				Error struct {
					Message  string `json:"message"`
					ExitCode int    `json:"exit_code"`
				} `json:"error"`
			}
			h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &body))
			h.Require.Equal(7, body.Error.ExitCode)
			h.Require.Contains(body.Error.Message, "truss: bad arguments")
		})
	}
}

func Test_Loops_Exec_SubprocessFailurePreservesMixedOutput(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.exitCode = 1
	fake.stdout = "Client error: SSH sessions are not enabled\n" +
		`{"error":{"status_code":400,"response_body":{"message":"SSH sessions are not enabled"}}}`

	h.Require.Error(h.Execute("loops", "exec", "--dir", t.TempDir(), "--output", "json", "--", "python", "client.py"))
	h.Require.Equal(1, h.ExitCode)
	h.Require.Contains(h.Stderr.String(), fake.stdout)
	h.Require.NotContains(h.Stdout.String(), "SSH sessions")
	var body struct {
		Error struct {
			Type     string `json:"type"`
			ExitCode int    `json:"exit_code"`
		} `json:"error"`
	}
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &body), "stdout must contain a single JSON error")
	h.Require.Equal("ErrSubprocess", body.Error.Type)
	h.Require.Equal(1, body.Error.ExitCode)
}

type cancelingTrussExecer struct {
	*trussFakeExecer
	cancel context.CancelFunc
}

func (e *cancelingTrussExecer) Exec(c *exec.Cmd) error {
	err := e.trussFakeExecer.Exec(c)
	e.cancel()
	return err
}

func Test_Loops_Exec_SubmissionInterruptedJSON(t *testing.T) {
	for _, output := range []string{"", "partial JSON", `{"error":{"message":"child interrupted"}}`} {
		for _, format := range []string{"json", "jsonl", "jq"} {
			t.Run(output+"/"+format, func(t *testing.T) {
				h, fake := newTrussHarness(t)
				fake.stdout, fake.exitCode = output, -1
				ctx, cancel := context.WithCancel(h.Context)
				defer cancel()
				h.Context = cmd.WithExecer(ctx, &cancelingTrussExecer{fake, cancel})
				args := []string{"loops", "exec", "--dir", t.TempDir()}
				if format == "jq" {
					args = append(args, "--jq", ".job_id")
				} else {
					args = append(args, "--output", format)
				}
				h.Require.Error(h.Execute(append(args, "--", "python", "client.py")...))
				h.Require.Equal(130, h.ExitCode)
				var body struct {
					Error struct {
						Type     string `json:"type"`
						ExitCode int    `json:"exit_code"`
					} `json:"error"`
				}
				h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &body))
				h.Require.Equal("ErrInterrupted", body.Error.Type)
				h.Require.Equal(h.ExitCode, body.Error.ExitCode)
			})
		}
	}
}

func Test_Loops_Exec_HelpDocumentsContract(t *testing.T) {
	h, fake := newTrussHarness(t)

	h.Require.NoError(h.Execute("loops", "exec", "--help"))

	h.Require.Empty(fake.calls)
	out := h.Stdout.String()
	h.Require.Contains(out, "-- START_COMMAND...")
	h.Require.Contains(out, "--accelerator")
	h.Require.Contains(out, "--dir")
	h.Require.Contains(out, "--no-api-key")
	h.Require.Contains(out, "--runtime-oidc")
	h.Require.Contains(out, "per-team workspace secret")
	h.Require.Contains(strings.Join(strings.Fields(out), " "), "baseten train job logs --job-id <id> --tail")
}

func Test_Loops_Exec_RequiresDelimitedCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing delimiter", args: []string{"python", "client.py"}, want: "start command must follow '--'"},
		{name: "empty command", args: []string{"--"}, want: "no start command given after '--'"},
		{name: "positional before delimiter", args: []string{"python", "--", "client.py"}, want: "unexpected arguments [python] before '--'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			err := h.Execute(append([]string{"loops", "exec", "--dir", t.TempDir()}, tt.args...)...)
			h.Require.ErrorContains(err, tt.want)
			h.Require.Empty(fake.calls)
		})
	}
}

func Test_Loops_Exec_TailRejectsUnforwardedAuth(t *testing.T) {
	h, fake := newTrussHarness(t)

	err := h.Execute("loops", "exec", "--dir", t.TempDir(), "--tail", "--truss-no-forward-auth", "--", "python", "client.py")

	h.Require.ErrorContains(err, "--tail cannot be combined with --truss-no-forward-auth")
	h.Require.Empty(fake.calls)
}

func Test_Loops_Exec_TailStreamsNatively(t *testing.T) {
	for _, format := range []string{"text", "json", "jsonl", "none", "jq"} {
		t.Run(format, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			now := time.Now()
			h.Context = cmd.WithNow(h.Context, func() time.Time { return now })
			h.Context = cmd.WithSleep(h.Context, func(_ context.Context, d time.Duration) error {
				now = now.Add(d)
				return nil
			})
			fake.stdout = strings.ReplaceAll(loopsExecJSON, "job-123", "job-1")
			m := h.MockManagementAPI()
			mockTrainJobSearch(m, trainJobFixture("job-1", "TRAINING_JOB_RUNNING"))
			m.SetRoute("GET", trainJobPath+"/logs", 200, logsResponse(
				map[string]any{"timestamp": "1", "message": "training step", "replica": nil},
			))
			m.SetRoute("GET", trainJobPath, 200, map[string]any{
				"training_job": trainJobFixture("job-1", "TRAINING_JOB_COMPLETED"),
			})
			args := []string{"loops", "exec", "--dir", t.TempDir(), "--tail"}
			if format == "jq" {
				args = append(args, "--jq", ".job_id")
			} else {
				args = append(args, "--output", format)
			}
			h.Require.NoError(h.Execute(append(args, "--", "python", "client.py")...))
			h.Require.NotContains(fake.only(t).Args, "--tail")
			h.Require.Contains(h.Stderr.String(), "training step")
			h.Require.Contains(h.Stderr.String(), "completed")
			h.Require.NotContains(h.Stdout.String(), "training step")
			switch format {
			case "json", "jsonl":
				h.Require.JSONEq(fake.stdout, h.Stdout.String())
			case "none":
				h.Require.Empty(h.Stdout.String())
			case "jq":
				h.Require.Equal("\"job-1\"\n", h.Stdout.String())
			default:
				h.Require.Contains(h.Stdout.String(), "Created job job-1")
			}
		})
	}
}

func Test_Loops_Exec_TailReportsJobFailure(t *testing.T) {
	for _, tc := range []struct {
		status   string
		exitCode int
	}{
		{"TRAINING_JOB_FAILED", 1},
		{"TRAINING_JOB_DEPLOY_FAILED", 1},
		{"TRAINING_JOB_STOPPED", 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			now := time.Now()
			h.Context = cmd.WithNow(h.Context, func() time.Time { return now })
			h.Context = cmd.WithSleep(h.Context, func(_ context.Context, d time.Duration) error {
				now = now.Add(d)
				return nil
			})
			fake.stdout = strings.ReplaceAll(loopsExecJSON, "job-123", "job-1")
			m := h.MockManagementAPI()
			mockTrainJobSearch(m, trainJobFixture("job-1", "TRAINING_JOB_RUNNING"))
			m.SetRoute("GET", trainJobPath+"/logs", 200, logsResponse(
				map[string]any{"timestamp": "1", "message": "client output", "replica": nil},
			))
			m.SetRoute("GET", trainJobPath, 200, map[string]any{
				"training_job": trainJobFixture("job-1", tc.status),
			})

			err := h.Execute("loops", "exec", "--dir", t.TempDir(), "--tail", "--output", "json", "--", "python", "client.py")
			if tc.exitCode != 0 {
				h.Require.ErrorContains(err, "job-1")
				h.Require.ErrorContains(err, "failed")
			} else {
				h.Require.NoError(err)
			}
			h.Require.Equal(tc.exitCode, h.ExitCode)
			h.Require.JSONEq(fake.stdout, h.Stdout.String())
			h.Require.Contains(h.Stderr.String(), "client output")
			h.Require.NotContains(h.Stderr.String(), "Resume logs")
			statusCalls := 0
			for _, call := range m.Calls() {
				if call.Method == "GET" && call.Path == trainJobPath {
					statusCalls++
				}
			}
			h.Require.Equal(1, statusCalls)
		})
	}
}

func Test_Loops_Exec_TailDrainsAfterTerminalStatus(t *testing.T) {
	for _, status := range []string{"TRAINING_JOB_COMPLETED", "TRAINING_JOB_FAILED"} {
		t.Run(status, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.stdout = strings.ReplaceAll(loopsExecJSON, "job-123", "job-1")
			m := h.MockManagementAPI()
			mockTrainJobSearch(m, trainJobFixture("job-1", "TRAINING_JOB_RUNNING"))
			start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
			now := start
			logCalls, statusCalls := 0, 0
			m.SetRouteFunc("GET", trainJobPath+"/logs", func(w http.ResponseWriter, _ *http.Request) {
				logCalls++
				logs := []map[string]any{{"timestamp": strconv.FormatInt(start.UnixNano(), 10), "message": "client started"}}
				if now.Sub(start) >= 12*time.Second {
					// The final line arrives at the end of the grace period. New
					// lines must not extend the deadline or be emitted twice.
					logs = append([]map[string]any{{"timestamp": strconv.FormatInt(start.Add(time.Second).UnixNano(), 10), "message": "final client details"}}, logs...)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(logsResponse(logs...))
			})
			m.SetRouteFunc("GET", trainJobPath, func(w http.ResponseWriter, _ *http.Request) {
				statusCalls++
				current := "TRAINING_JOB_RUNNING"
				if now.After(start) {
					current = status
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"training_job": trainJobFixture("job-1", current)})
			})
			h.Context = cmd.WithNow(h.Context, func() time.Time { return now })
			h.Context = cmd.WithSleep(h.Context, func(_ context.Context, d time.Duration) error {
				now = now.Add(d)
				if now.Sub(start) > 12*time.Second {
					return context.DeadlineExceeded
				}
				return nil
			})
			err := h.Execute("loops", "exec", "--dir", t.TempDir(), "--tail", "--output", "json", "--", "python", "client.py")
			if status == "TRAINING_JOB_FAILED" {
				h.Require.ErrorContains(err, "job-1 failed")
				h.Require.Equal(1, h.ExitCode)
			} else {
				h.Require.NoError(err)
			}
			h.Require.JSONEq(fake.stdout, h.Stdout.String())
			h.Require.Equal(1, strings.Count(h.Stderr.String(), "client started"))
			h.Require.Equal(1, strings.Count(h.Stderr.String(), "final client details"))
			h.Require.Equal(12*time.Second, now.Sub(start))
			h.Require.Equal(7, logCalls)
			h.Require.Equal(2, statusCalls, "the first terminal status is sufficient")
		})
	}
}

func Test_Loops_Exec_TailStopsWithoutLogs(t *testing.T) {
	h, fake := newTrussHarness(t)
	fake.stdout = strings.ReplaceAll(loopsExecJSON, "job-123", "job-1")
	m := h.MockManagementAPI()
	mockTrainJobSearch(m, trainJobFixture("job-1", "TRAINING_JOB_RUNNING"))
	m.SetRoute("GET", trainJobPath+"/logs", 200, logsResponse())
	start := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	now := start
	m.SetRouteFunc("GET", trainJobPath, func(w http.ResponseWriter, _ *http.Request) {
		status := "TRAINING_JOB_RUNNING"
		if now.After(start) {
			status = "TRAINING_JOB_DEPLOY_FAILED"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"training_job": trainJobFixture("job-1", status)})
	})
	h.Context = cmd.WithNow(h.Context, func() time.Time { return now })
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, d time.Duration) error {
		now = now.Add(d)
		if now.Sub(start) > 12*time.Second {
			return context.DeadlineExceeded
		}
		return nil
	})
	h.Require.ErrorContains(h.Execute("loops", "exec", "--dir", t.TempDir(), "--tail", "--output", "json", "--", "python", "client.py"), "job-1 deploy-failed")
	h.Require.Equal(1, h.ExitCode)
	h.Require.JSONEq(fake.stdout, h.Stdout.String())
	h.Require.Equal(12*time.Second, now.Sub(start))
	h.Require.NotContains(h.Stderr.String(), "Resume logs")
}

func Test_Loops_Exec_TailFailurePreservesCreatedJob(t *testing.T) {
	for _, failure := range []string{"forbidden", "interrupted", "interrupted during terminal drain"} {
		t.Run(failure, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			fake.stdout = strings.ReplaceAll(loopsExecJSON, "job-123", "job-1")
			m := h.MockManagementAPI()
			mockTrainJobSearch(m, trainJobFixture("job-1", "TRAINING_JOB_RUNNING"))
			if strings.HasPrefix(failure, "interrupted") {
				status := "TRAINING_JOB_RUNNING"
				if failure == "interrupted during terminal drain" {
					status = "TRAINING_JOB_FAILED"
				}
				m.SetRoute("GET", trainJobPath+"/logs", 200, logsResponse())
				m.SetRoute("GET", trainJobPath, 200, map[string]any{
					"training_job": trainJobFixture("job-1", status),
				})
				watchContext, cancel := context.WithCancel(h.Context)
				defer cancel()
				h.Context = cmd.WithSleep(watchContext, func(_ context.Context, _ time.Duration) error {
					cancel()
					return watchContext.Err()
				})
			} else {
				m.SetRoute("GET", trainJobPath+"/logs", 403, map[string]any{"error": "forbidden"})
			}
			err := h.Execute("loops", "exec", "--dir", t.TempDir(), "--tail", "--output", "json", "--", "python", "client.py")
			h.Require.Error(err)
			if strings.HasPrefix(failure, "interrupted") {
				h.Require.Equal(130, h.ExitCode)
			}
			h.Require.JSONEq(fake.stdout, h.Stdout.String())
			h.Require.Contains(h.Stderr.String(), "job-1 was created")
			h.Require.Contains(h.Stderr.String(), "baseten train job logs --job-id job-1 --tail")
			for _, call := range m.Calls() {
				h.Require.NotContains(call.Path, "stop")
			}
		})
	}
}

func Test_Loops_Exec_RejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "gpu count without accelerator", args: []string{"--gpu-count", "2"}, want: "--gpu-count requires --accelerator"},
		{name: "gpu count zero", args: []string{"--accelerator", "H100", "--gpu-count", "0"}, want: "--gpu-count must be between 1 and 8"},
		{name: "gpu count too high", args: []string{"--accelerator", "H100", "--gpu-count", "9"}, want: "--gpu-count must be between 1 and 8"},
		{name: "cpu count too low", args: []string{"--cpu-count=0"}, want: "--cpu-count must be at least 1"},
		{name: "empty memory", args: []string{"--memory="}, want: "--memory cannot be empty"},
		{name: "invalid env", args: []string{"--env", "BROKEN"}, want: "expected KEY=VALUE"},
		{name: "invalid secret", args: []string{"--secret", "TOKEN="}, want: "expected KEY=SECRET_NAME"},
		{name: "duplicate environment", args: []string{"--env", "TOKEN=value", "--secret", "TOKEN=token-secret"}, want: "environment variable \"TOKEN\" is set more than once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, fake := newTrussHarness(t)
			args := append([]string{"loops", "exec", "--dir", t.TempDir()}, tt.args...)
			args = append(args, "--", "python", "client.py")
			err := h.Execute(args...)
			h.Require.ErrorContains(err, tt.want)
			h.Require.Empty(fake.calls)
		})
	}
}

func Test_Loops_Exec_InvalidEnvironmentDoesNotEchoValue(t *testing.T) {
	h, fake := newTrussHarness(t)

	err := h.Execute("loops", "exec", "--dir", t.TempDir(), "--env", "=top-secret-value", "--", "python", "client.py")

	h.Require.ErrorContains(err, "invalid --env value; expected KEY=VALUE")
	h.Require.NotContains(h.Stderr.String(), "top-secret-value")
	h.Require.Empty(fake.calls)
}

// loopsSamplerFixture is a sampler payload. instanceType "" omits the instance
// type entirely, which is how the backend reports a sampler that never ran.
func loopsSamplerFixture(id, status, instanceType string, gpuCount, nodeCount int, createdAt string) map[string]any {
	s := map[string]any{
		"id":            id,
		"base_model":    "Qwen/Qwen3-8B",
		"base_url":      "https://sampler.example.com",
		"created_at":    createdAt,
		"deployment_id": "sdep-1",
		"model_id":      "model-1",
		"node_count":    nodeCount,
		"status":        map[string]any{"name": status},
		"user":          map[string]any{"email": "owner@example.com"},
	}
	if instanceType != "" {
		s["instance_type"] = loopsInstanceTypeFixture(instanceType, gpuCount)
	}
	return s
}

func loopsInstanceTypeFixture(name string, gpuCount int) map[string]any {
	return map[string]any{
		"id":                   name,
		"name":                 name,
		"gpu_count":            gpuCount,
		"gpu_type":             "H100",
		"gpu_memory_limit_mib": 81920,
		"memory_limit_mib":     262144,
		"millicpu_limit":       26000,
	}
}

func loopsRunFixture(id, status string, sampler map[string]any) map[string]any {
	r := map[string]any{
		"id":            id,
		"name":          "run-" + id,
		"base_model":    "Qwen/Qwen3-8B",
		"base_url":      "https://trainer.example.com",
		"created_at":    "2026-05-14T12:00:00Z",
		"deployment_id": "dep-1",
		"session_id":    "sess-1",
		"status":        map[string]any{"name": status},
		"user":          map[string]any{"email": "owner@example.com"},
	}
	if sampler != nil {
		r["sampler"] = sampler
	}
	return r
}

// loopsDeploymentFixture is a trainer deployment payload for `loops usage`.
func loopsDeploymentFixture(id, status, instanceType string, gpuCount, nodeCount int, createdAt string, sampler map[string]any) map[string]any {
	d := map[string]any{
		"id":            id,
		"base_model":    "Qwen/Qwen3-8B",
		"base_url":      "https://trainer.example.com",
		"created_at":    createdAt,
		"instance_type": loopsInstanceTypeFixture(instanceType, gpuCount),
		"node_count":    nodeCount,
		"active_run_id": "r-" + id,
		"status":        map[string]any{"name": status},
		"user":          map[string]any{"email": "owner@example.com"},
	}
	if sampler != nil {
		d["sampler"] = sampler
	}
	return d
}

func loopsCheckpointFixture(id, runID, target, createdAt string) map[string]any {
	return map[string]any{
		"id":                  id,
		"checkpoint_id":       "checkpoint-" + id,
		"checkpoint_type":     "full",
		"created_at":          createdAt,
		"base_model":          "Qwen/Qwen3-8B",
		"lora_adapter_config": nil,
		"run_id":              runID,
		"size_bytes":          1024,
		"target":              target,
	}
}

func Test_Loops_Run_Create(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/loops/sessions", 200, map[string]any{"session": map[string]any{"id": "sess-1"}})
	m.SetRoute("POST", "/v1/loops/runs", 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	h.Require.NoError(h.Execute("loops", "run", "create", "--base-model", "Qwen/Qwen3-8B"))
	call := m.FindCall("POST", "/v1/loops/runs")
	h.Require.NotNil(call)
	body := call.BodyJSON(t)
	h.Require.Equal("sess-1", body["session_id"])
	h.Require.Equal("Qwen/Qwen3-8B", body["base_model"])
	// Unset optional fields are omitted rather than sent as zero values.
	h.Require.NotContains(body, "name")
	h.Require.NotContains(body, "replicas")
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Created Loops run r-1")
}

func Test_Loops_Run_Create_NameAndReplicas(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/loops/sessions", 200, map[string]any{"session": map[string]any{"id": "sess-1"}})
	m.SetRoute("POST", "/v1/loops/runs", 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	h.Require.NoError(h.Execute("loops", "run", "create",
		"--base-model", "Qwen/Qwen3-8B", "--name", "experiment-1", "--replicas", "4"))
	body := m.FindCall("POST", "/v1/loops/runs").BodyJSON(t)
	h.Require.Equal("experiment-1", body["name"])
	h.Require.Equal(float64(4), body["replicas"])
}

func Test_Loops_Run_Create_ScopedByTeam(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{map[string]any{"id": "team-abc", "name": "ml"}},
	})
	m.SetRoute("POST", "/v1/teams/team-abc/loops/sessions", 200,
		map[string]any{"session": map[string]any{"id": "sess-1"}})
	m.SetRoute("POST", "/v1/teams/team-abc/loops/runs", 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	h.Require.NoError(h.Execute("loops", "run", "create",
		"--base-model", "Qwen/Qwen3-8B", "--team", "ml"))
	h.Require.NotNil(m.FindCall("POST", "/v1/teams/team-abc/loops/sessions"))
	h.Require.NotNil(m.FindCall("POST", "/v1/teams/team-abc/loops/runs"))
	h.Require.Nil(m.FindCall("POST", "/v1/loops/runs"))
}

func Test_Loops_Run_Create_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/loops/sessions", 200, map[string]any{"session": map[string]any{"id": "sess-1"}})
	m.SetRoute("POST", "/v1/loops/runs", 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", loopsSamplerFixture("s-1", "ACTIVE", "H100", 8, 1, "2026-05-14T12:00:00Z"))})

	h.Require.NoError(h.Execute("loops", "run", "create",
		"--base-model", "Qwen/Qwen3-8B", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"id": "r-1"`)
	h.Require.Contains(out, `"sampler"`)
}

func Test_Loops_Run_Create_ReplicasNotPositiveRejected(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("loops", "run", "create", "--base-model", "Qwen/Qwen3-8B", "--replicas", "0")
	h.Require.ErrorContains(err, "--replicas must be a positive number")
	h.Require.Empty(m.Calls())
}

func Test_Loops_Run_Create_MissingBaseModel(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("loops", "run", "create")
	h.Require.ErrorContains(err, "base-model")
}

func Test_Loops_Run_List_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{}})

	h.Require.NoError(h.Execute("loops", "run", "list"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No active Loops runs found. Pass --all to include inactive runs.")
}

func Test_Loops_Run_List_Empty_All(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{}})

	h.Require.NoError(h.Execute("loops", "run", "list", "--all"))
	h.Require.Contains(h.Stderr.String(), "No Loops runs found.")
	h.Require.NotContains(h.Stderr.String(), "--all")
}

func Test_Loops_Run_List_HidesInactiveByDefault(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{
		loopsRunFixture("r-1", "ACTIVE", nil),
		loopsRunFixture("r-2", "INACTIVE", nil),
	}})

	h.Require.NoError(h.Execute("loops", "run", "list"))
	out := h.Stdout.String()
	h.Require.Contains(out, "BASE MODEL")
	h.Require.NotContains(out, "OWNER")
	h.Require.Contains(out, "r-1")
	h.Require.NotContains(out, "r-2")
}

func Test_Loops_Run_List_All(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{
		loopsRunFixture("r-1", "ACTIVE", nil),
		loopsRunFixture("r-2", "INACTIVE", nil),
	}})

	h.Require.NoError(h.Execute("loops", "run", "list", "--all"))
	out := h.Stdout.String()
	h.Require.Contains(out, "r-1")
	h.Require.Contains(out, "r-2")
	h.Require.Contains(out, "INACTIVE")
}

func Test_Loops_Run_List_Org(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{
		loopsRunFixture("r-1", "ACTIVE", nil),
	}})

	h.Require.NoError(h.Execute("loops", "run", "list", "--org"))
	h.Require.Equal("org", m.FindCall("GET", "/v1/loops/runs").Query().Get("scope"))
	out := h.Stdout.String()
	h.Require.Contains(out, "OWNER")
	h.Require.Contains(out, "owner@example.com")
}

func Test_Loops_Run_List_BaseModelFilter(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{}})

	h.Require.NoError(h.Execute("loops", "run", "list", "--base-model", "Qwen/Qwen3-8B"))
	q := m.FindCall("GET", "/v1/loops/runs").Query()
	h.Require.Equal("Qwen/Qwen3-8B", q.Get("base_model"))
	_, hasScope := q["scope"]
	h.Require.False(hasScope)
}

func Test_Loops_Run_List_Direction(t *testing.T) {
	older := loopsRunFixture("r-old", "ACTIVE", nil)
	older["created_at"] = "2026-05-01T12:00:00Z"
	newer := loopsRunFixture("r-new", "ACTIVE", nil)
	newer["created_at"] = "2026-05-14T12:00:00Z"

	for _, tc := range []struct{ direction, first, second string }{
		{"desc", "r-new", "r-old"},
		{"asc", "r-old", "r-new"},
	} {
		h := NewCommandHarness(t)
		// Served oldest-first so the default desc ordering is a real re-sort.
		h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200,
			map[string]any{"runs": []any{older, newer}})

		h.Require.NoError(h.Execute("loops", "run", "list", "--direction", tc.direction))
		out := h.Stdout.String()
		h.Require.Less(strings.Index(out, tc.first), strings.Index(out, tc.second),
			"--direction %s should list %s before %s", tc.direction, tc.first, tc.second)
	}
}

func Test_Loops_Run_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/runs", 200, map[string]any{"runs": []any{
		loopsRunFixture("r-1", "ACTIVE", nil),
		loopsRunFixture("r-2", "INACTIVE", nil),
	}})

	h.Require.NoError(h.Execute("loops", "run", "list", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"runs"`)
	h.Require.Contains(out, `"id": "r-1"`)
	// The default filtering applies to the JSON output too.
	h.Require.NotContains(out, `"id": "r-2"`)
}

func Test_Loops_Run_Describe(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", loopsRunPath, 200, map[string]any{
		"run": loopsRunFixture("r-1", "ACTIVE",
			loopsSamplerFixture("s-1", "ACTIVE", "H100", 8, 1, "2026-05-14T12:00:00Z")),
	})

	h.Require.NoError(h.Execute("loops", "run", "describe", "--run-id", "r-1"))
	out := h.Stdout.String()
	h.Require.Contains(out, "r-1")
	h.Require.Contains(out, "Qwen/Qwen3-8B")
	h.Require.Contains(out, "owner@example.com")
	h.Require.Contains(out, "sess-1")
	h.Require.Contains(out, "dep-1")
	h.Require.Contains(out, "Sampler")
	h.Require.Contains(out, "s-1")
	h.Require.Contains(out, "sdep-1")
	h.Require.Contains(out, "model-1")
}

func Test_Loops_Run_Describe_NoSampler(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	h.Require.NoError(h.Execute("loops", "run", "describe", "--run-id", "r-1"))
	h.Require.NotContains(h.Stdout.String(), "Sampler")
}

func Test_Loops_Run_Describe_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	h.Require.NoError(h.Execute("loops", "run", "describe", "--run-id", "r-1", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"id": "r-1"`)
}

func Test_Loops_Run_Describe_MissingRunID(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("loops", "run", "describe")
	h.Require.ErrorContains(err, "run-id")
}

func Test_Loops_Run_Deactivate_Yes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/loops/runs/r-1/deactivate", 200, map[string]any{
		"id": "r-1", "base_model": "Qwen/Qwen3-8B",
		"user": map[string]any{"email": "owner@example.com"},
	})

	h.Require.NoError(h.Execute("loops", "run", "deactivate", "--run-id", "r-1", "--yes"))
	h.Require.NotNil(m.FindCall("POST", "/v1/loops/runs/r-1/deactivate"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "Deactivated Loops run r-1")
}

func Test_Loops_Run_Deactivate_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("POST", "/v1/loops/runs/r-1/deactivate", 200, map[string]any{
		"id": "r-1", "base_model": "Qwen/Qwen3-8B",
		"user": map[string]any{"email": "owner@example.com"},
	})

	h.Require.NoError(h.Execute("loops", "run", "deactivate",
		"--run-id", "r-1", "--yes", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"base_model": "Qwen/Qwen3-8B"`)
}

func Test_Loops_Run_Deactivate_NoTTY_RequiresYes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("loops", "run", "deactivate", "--run-id", "r-1")
	h.Require.ErrorContains(err, "stdin is not a terminal")
	h.Require.Nil(m.FindCall("POST", "/v1/loops/runs/r-1/deactivate"))
}

func Test_Loops_Run_Deactivate_DevNullStdinRequiresYes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	// `... < /dev/null`, as cron and CI run it. /dev/null is a character
	// device, so this has to reach the --yes guard rather than trying to
	// prompt and dying on /dev/tty.
	f, err := os.Open(os.DevNull)
	h.Require.NoError(err)
	t.Cleanup(func() { _ = f.Close() })
	h.StdinReader = f

	err = h.Execute("loops", "run", "deactivate", "--run-id", "r-1")
	h.Require.ErrorContains(err, "stdin is not a terminal")
	h.Require.Nil(m.FindCall("POST", "/v1/loops/runs/r-1/deactivate"))
}

func Test_Loops_Run_Logs_Trainer(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	logAt := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse(
		map[string]any{"timestamp": strconv.FormatInt(logAt.UnixNano(), 10), "message": "step 1", "replica": "g0"},
	))

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--min-level", "info"))
	h.Require.Contains(h.Stdout.String(), "(g0) step 1")
	// The trainer logs endpoint is always queried newest-first so paging works.
	q := m.FindCall("GET", loopsTrainerLogsPath).Query()
	h.Require.Equal("desc", q.Get("direction"))
	h.Require.Equal("INFO", q.Get("min_level"))
	h.Require.Nil(m.FindCall("GET", loopsSamplerLogsPath))
}

func Test_Loops_Run_Logs_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse())

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1"))
	h.Require.Empty(h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No logs found.")
}

func Test_Loops_Run_Logs_EmptyJSON(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse())

	// The empty array is already unambiguous, so the note is suppressed the same
	// way the list commands suppress theirs.
	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--output", "json"))
	h.Require.NotContains(h.Stderr.String(), "No logs found.")
}

func Test_Loops_Run_Logs_Sampler(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200, map[string]any{
		"run": loopsRunFixture("r-1", "ACTIVE",
			loopsSamplerFixture("s-1", "ACTIVE", "H100", 8, 1, "2026-05-14T12:00:00Z")),
	})
	m.SetRoute("GET", loopsSamplerLogsPath, 200, logsResponse(
		map[string]any{"timestamp": "1", "message": "serving", "replica": nil},
	))

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--sampler"))
	h.Require.Contains(h.Stdout.String(), "serving")
	h.Require.NotNil(m.FindCall("GET", loopsSamplerLogsPath))
	h.Require.Nil(m.FindCall("GET", loopsTrainerLogsPath))
}

func Test_Loops_Run_Logs_Sampler_MissingSampler(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})

	err := h.Execute("loops", "run", "logs", "--run-id", "r-1", "--sampler")
	h.Require.ErrorContains(err, "has no paired sampler")
	h.Require.Nil(m.FindCall("GET", loopsSamplerLogsPath))
}

func Test_Loops_Run_Logs_Tail_StopsOnTerminalTrainerStatus(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse(
		map[string]any{"timestamp": "1", "message": "step 1", "replica": nil},
	))
	m.SetRoute("GET", loopsTrainerPath, 200, map[string]any{
		"deployment": loopsDeploymentFixture("dep-1", "STOPPED", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
	})
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, _ time.Duration) error { return nil })

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--tail"))
	h.Require.Contains(h.Stdout.String(), "step 1")
	h.Require.Contains(h.Stderr.String(), "Tailing stopped: deployment status STOPPED")
}

func Test_Loops_Run_Logs_Tail_StopsOnTerminalTrainerStatusWithoutLogs(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	// A trainer that stopped before the log window opened returns nothing, so
	// there is no log line to trigger the status check that ends the tail.
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse())
	m.SetRoute("GET", loopsTrainerPath, 200, map[string]any{
		"deployment": loopsDeploymentFixture("dep-1", "STOPPED", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
	})
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, _ time.Duration) error { return nil })

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--tail"))
	h.Require.Contains(h.Stderr.String(), "Tailing stopped: deployment status STOPPED")
}

func Test_Loops_Run_Logs_Tail_StopsOnUnknownTrainerStatus(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	m.SetRoute("GET", loopsTrainerLogsPath, 200, logsResponse(
		map[string]any{"timestamp": "1", "message": "step 1", "replica": nil},
	))
	m.SetRoute("GET", loopsTrainerPath, 200, map[string]any{
		"deployment": loopsDeploymentFixture("dep-1", "SOME_NEW_STATE", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
	})
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, _ time.Duration) error { return nil })

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--tail"))
	h.Require.Contains(h.Stderr.String(), "SOME_NEW_STATE")
}

func Test_Loops_Run_Logs_Tail_KeepsGoingWhileTrainerRuns(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", loopsRunPath, 200,
		map[string]any{"run": loopsRunFixture("r-1", "ACTIVE", nil)})
	logsCalls := 0
	m.SetRouteFunc("GET", loopsTrainerLogsPath, func(w http.ResponseWriter, _ *http.Request) {
		logsCalls++
		payload := logsResponse(map[string]any{"timestamp": "1", "message": "step 1", "replica": nil})
		if logsCalls > 1 {
			payload = logsResponse(
				map[string]any{"timestamp": "1", "message": "step 1", "replica": nil},
				map[string]any{"timestamp": "2", "message": "step 2", "replica": nil},
			)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	statusCalls := 0
	m.SetRouteFunc("GET", loopsTrainerPath, func(w http.ResponseWriter, _ *http.Request) {
		statusCalls++
		status := "RUNNING"
		if statusCalls > 1 {
			status = "STOPPED"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"deployment": loopsDeploymentFixture("dep-1", status, "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
		})
	})
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, _ time.Duration) error { return nil })

	h.Require.NoError(h.Execute("loops", "run", "logs", "--run-id", "r-1", "--tail"))
	out := h.Stdout.String()
	// RUNNING keeps the tail alive for a second poll, and the repeated line is
	// not emitted twice.
	h.Require.Equal(1, strings.Count(out, "step 1"))
	h.Require.Contains(out, "step 2")
}

func Test_Loops_Run_Logs_TailWithFilterRejected(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("loops", "run", "logs", "--run-id", "r-1", "--tail", "--min-level", "info")
	h.Require.ErrorContains(err, "--tail cannot be combined")
	// The flags are rejected before the run is resolved, so a flag mistake is not
	// masked by a lookup failure.
	h.Require.Empty(m.Calls())
}

func Test_Loops_Run_Logs_SinceOver7DaysRejectedBeforeLookup(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("loops", "run", "logs", "--run-id", "r-1", "--since", "8d")
	h.Require.ErrorContains(err, "at most 7d")
	h.Require.Empty(m.Calls())
}

func Test_Loops_Usage_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage"))
	h.Require.Contains(h.Stdout.String(), "Trainer GPUs: 0 in use, 0 scaled to zero.")
	h.Require.Contains(h.Stderr.String(), "No Loops trainers or samplers found.")
}

func Test_Loops_Usage_PairedSamplerNotDoubleCounted(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	sampler := loopsSamplerFixture("s-1", "ACTIVE", "H100", 2, 1, "2026-05-14T12:00:00Z")
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-1", "RUNNING", "H100", 8, 1, "2026-05-14T12:00:00Z", sampler),
	}})
	// The same sampler also comes back from the samplers listing.
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{sampler}})

	h.Require.NoError(h.Execute("loops", "usage", "--output", "json"))
	var result struct {
		Summary struct {
			TrainerInUse int `json:"trainer_in_use"`
			SamplerInUse int `json:"sampler_in_use"`
		} `json:"summary"`
		Rows []map[string]any `json:"rows"`
	}
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	h.Require.Len(result.Rows, 1)
	h.Require.Equal(8, result.Summary.TrainerInUse)
	h.Require.Equal(2, result.Summary.SamplerInUse)
	h.Require.Equal("r-dep-1", result.Rows[0]["run_id"])
}

func Test_Loops_Usage_StandaloneSampler(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{
		loopsSamplerFixture("s-1", "ACTIVE", "H100", 2, 1, "2026-05-14T12:00:00Z"),
	}})

	h.Require.NoError(h.Execute("loops", "usage"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Sampler GPUs: 2 in use, 0 scaled to zero.")
	h.Require.Contains(out, "H100 (2 GPUs)")
}

func Test_Loops_Usage_MultiNodeGPUCell(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-1", "RUNNING", "H100", 8, 2, "2026-05-14T12:00:00Z", nil),
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage"))
	out := h.Stdout.String()
	h.Require.Contains(out, "H100 (16 GPUs across 2 nodes)")
	h.Require.Contains(out, "Trainer GPUs: 16 in use")
}

func Test_Loops_Usage_HidesIdleRowsButCountsThem(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-live", "RUNNING", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
		loopsDeploymentFixture("dep-idle", "SCALED_TO_ZERO", "H100", 8, 1, "2026-05-13T12:00:00Z", nil),
		loopsDeploymentFixture("dep-dead", "FAILED", "H100", 8, 1, "2026-05-12T12:00:00Z", nil),
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage"))
	out := h.Stdout.String()
	// The summary counts live and idle GPUs; the terminal row counts in neither.
	h.Require.Contains(out, "Trainer GPUs: 8 in use, 8 scaled to zero.")
	h.Require.Contains(out, "r-dep-live")
	h.Require.NotContains(out, "r-dep-idle")
	h.Require.NotContains(out, "r-dep-dead")
	h.Require.Contains(h.Stderr.String(), "2 allocation(s) holding no live GPUs hidden")
}

func Test_Loops_Usage_All(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-live", "RUNNING", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
		loopsDeploymentFixture("dep-idle", "SCALED_TO_ZERO", "H100", 8, 1, "2026-05-13T12:00:00Z", nil),
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage", "--all"))
	out := h.Stdout.String()
	h.Require.Contains(out, "r-dep-live")
	h.Require.Contains(out, "r-dep-idle")
	// Rows are newest-first.
	h.Require.Less(strings.Index(out, "r-dep-live"), strings.Index(out, "r-dep-idle"))
	h.Require.NotContains(h.Stderr.String(), "hidden")
}

func Test_Loops_Usage_ScaledToZeroSampler(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	sampler := loopsSamplerFixture("s-1", "SCALED_TO_ZERO", "H100", 2, 1, "2026-05-14T12:00:00Z")
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-1", "SCALED_TO_ZERO", "H100", 8, 1, "2026-05-14T12:00:00Z", sampler),
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{sampler}})

	h.Require.NoError(h.Execute("loops", "usage"))
	h.Require.Contains(h.Stdout.String(),
		"Trainer GPUs: 0 in use, 8 scaled to zero. Sampler GPUs: 0 in use, 2 scaled to zero.")
	// Neither half holds live GPUs, so the row is hidden by default.
	h.Require.Contains(h.Stderr.String(), "1 allocation(s) holding no live GPUs hidden")
}

func Test_Loops_Usage_IdleTrainerFallsBackToLatestRun(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	idle := loopsDeploymentFixture("dep-1", "SCALED_TO_ZERO", "H100", 8, 1, "2026-05-14T12:00:00Z", nil)
	idle["active_run_id"] = nil
	idle["latest_run_id"] = "r-latest"
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{idle}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage", "--all"))
	h.Require.Contains(h.Stdout.String(), "r-latest")
}

func Test_Loops_Usage_Org(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-1", "RUNNING", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage", "--org"))
	h.Require.Equal("org", m.FindCall("GET", "/v1/loops/deployments").Query().Get("scope"))
	h.Require.Equal("org", m.FindCall("GET", "/v1/loops/samplers").Query().Get("scope"))
	out := h.Stdout.String()
	h.Require.Contains(out, "OWNER")
	h.Require.Contains(out, "owner@example.com")
}

func Test_Loops_Usage_UserImpliesOrg(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	other := loopsDeploymentFixture("dep-2", "RUNNING", "H100", 8, 1, "2026-05-13T12:00:00Z", nil)
	other["user"] = map[string]any{"email": "someone@example.com"}
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{
		loopsDeploymentFixture("dep-1", "RUNNING", "H100", 8, 1, "2026-05-14T12:00:00Z", nil),
		other,
	}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{}})

	h.Require.NoError(h.Execute("loops", "usage", "--user", "someone@example.com"))
	h.Require.Equal("org", m.FindCall("GET", "/v1/loops/deployments").Query().Get("scope"))
	out := h.Stdout.String()
	h.Require.Contains(out, "OWNER")
	h.Require.Contains(out, "r-dep-2")
	h.Require.NotContains(out, "r-dep-1")
	// Only the matching owner's GPUs are summarized.
	h.Require.Contains(out, "Trainer GPUs: 8 in use")
}

func Test_Loops_Usage_FilteredTrainersSamplerNotStandalone(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	sampler := loopsSamplerFixture("s-1", "ACTIVE", "H100", 2, 1, "2026-05-14T12:00:00Z")
	other := loopsDeploymentFixture("dep-2", "RUNNING", "H100", 8, 1, "2026-05-13T12:00:00Z", sampler)
	other["user"] = map[string]any{"email": "someone@example.com"}
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{other}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{sampler}})

	h.Require.NoError(h.Execute("loops", "usage", "--user", "nobody@example.com"))
	// The owner filter drops the trainer row; its sampler must not resurface as a
	// standalone row.
	h.Require.Contains(h.Stdout.String(), "Sampler GPUs: 0 in use")
	h.Require.Contains(h.Stderr.String(), "No Loops trainers or samplers found.")
}

func Test_Loops_Usage_SamplerWithoutInstanceType(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/deployments", 200, map[string]any{"deployments": []any{}})
	m.SetRoute("GET", "/v1/loops/samplers", 200, map[string]any{"samplers": []any{
		loopsSamplerFixture("s-1", "BUILDING", "", 0, 1, "2026-05-14T12:00:00Z"),
	}})

	h.Require.NoError(h.Execute("loops", "usage"))
	out := h.Stdout.String()
	// A sampler still coming up reports no instance type, so it contributes no
	// GPUs but is still a live row.
	h.Require.Contains(out, "Sampler GPUs: 0 in use, 0 scaled to zero.")
	h.Require.Contains(out, "BUILDING")
}

func Test_Loops_Checkpoint_List_ByRun(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/checkpoints", 200, map[string]any{"checkpoints": []any{
		loopsCheckpointFixture("cp-1", "r-1", "sampler", "2026-05-14T12:00:00Z"),
	}})

	h.Require.NoError(h.Execute("loops", "checkpoint", "list", "--run-id", "r-1"))
	q := m.FindCall("GET", "/v1/loops/checkpoints").Query()
	h.Require.Equal("r-1", q.Get("run_id"))
	_, hasBaseModel := q["base_model"]
	h.Require.False(hasBaseModel)
	out := h.Stdout.String()
	h.Require.Contains(out, "cp-1")
	h.Require.Contains(out, "checkpoint-cp-1")
	h.Require.Contains(out, "sampler")
}

func Test_Loops_Checkpoint_List_ByBaseModel(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/checkpoints", 200, map[string]any{"checkpoints": []any{}})

	h.Require.NoError(h.Execute("loops", "checkpoint", "list", "--base-model", "Qwen/Qwen3-8B"))
	q := m.FindCall("GET", "/v1/loops/checkpoints").Query()
	h.Require.Equal("Qwen/Qwen3-8B", q.Get("base_model"))
	_, hasRunID := q["run_id"]
	h.Require.False(hasRunID)
	h.Require.Contains(h.Stderr.String(), "No Loops checkpoints found.")
}

func Test_Loops_Checkpoint_List_RunAndBaseModelRejected(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("loops", "checkpoint", "list",
		"--run-id", "r-1", "--base-model", "Qwen/Qwen3-8B")
	h.Require.Error(err)
}

func Test_Loops_Checkpoint_List_ScopeRequired(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("loops", "checkpoint", "list")
	h.Require.Error(err)
}

func Test_Loops_Checkpoint_List_Direction(t *testing.T) {
	// The server returns newest-first, so only asc re-sorts.
	for _, tc := range []struct{ direction, first, second string }{
		{"desc", "cp-new", "cp-old"},
		{"asc", "cp-old", "cp-new"},
	} {
		h := NewCommandHarness(t)
		h.MockManagementAPI().SetRoute("GET", "/v1/loops/checkpoints", 200, map[string]any{
			"checkpoints": []any{
				loopsCheckpointFixture("cp-new", "r-1", "sampler", "2026-05-14T12:00:00Z"),
				loopsCheckpointFixture("cp-old", "r-1", "sampler", "2026-05-01T12:00:00Z"),
			},
		})

		h.Require.NoError(h.Execute("loops", "checkpoint", "list",
			"--run-id", "r-1", "--direction", tc.direction))
		out := h.Stdout.String()
		h.Require.Less(strings.Index(out, tc.first), strings.Index(out, tc.second),
			"--direction %s should list %s before %s", tc.direction, tc.first, tc.second)
	}
}

func Test_Loops_Checkpoint_List_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/loops/checkpoints", 200, map[string]any{
		"checkpoints": []any{loopsCheckpointFixture("cp-1", "r-1", "trainer", "2026-05-14T12:00:00Z")},
	})

	h.Require.NoError(h.Execute("loops", "checkpoint", "list", "--run-id", "r-1", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"checkpoints"`)
	h.Require.Contains(out, `"id": "cp-1"`)
}

// loopsCheckpointFile is a presigned file payload for `loops checkpoint files`.
func loopsCheckpointFile(name string) map[string]any {
	return map[string]any{
		"last_modified":      "2026-05-14T12:00:00Z",
		"node_rank":          0,
		"relative_file_name": name,
		"size_bytes":         1024,
		"url":                "https://files.example.com/" + name,
	}
}

// serveCheckpointFilePages serves one page per entry in pages, keyed off the
// page_token offset, handing out a next_page_token for every page but the last.
func serveCheckpointFilePages(m *MockManagementAPI, pages [][]map[string]any, tokens *[]string) {
	m.SetRouteFunc("GET", "/v1/loops/checkpoints/cp-1/files", func(w http.ResponseWriter, r *http.Request) {
		token := r.URL.Query().Get("page_token")
		*tokens = append(*tokens, token)
		index := 0
		if token != "" {
			index, _ = strconv.Atoi(token)
		}
		payload := map[string]any{"presigned_urls": []map[string]any{}, "total_count": 0}
		if index < len(pages) {
			payload["presigned_urls"] = pages[index]
			payload["total_count"] = len(pages[index])
		}
		if index+1 < len(pages) {
			payload["next_page_token"] = index + 1
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
}

func Test_Loops_Checkpoint_Files_SinglePage(t *testing.T) {
	h := NewCommandHarness(t)
	var tokens []string
	serveCheckpointFilePages(h.MockManagementAPI(),
		[][]map[string]any{{loopsCheckpointFile("model.safetensors")}}, &tokens)

	h.Require.NoError(h.Execute("loops", "checkpoint", "files", "--checkpoint-id", "cp-1"))
	out := h.Stdout.String()
	h.Require.Contains(out, "NAME")
	h.Require.Contains(out, "model.safetensors")
	h.Require.Contains(out, "https://files.example.com/model.safetensors")
	h.Require.Equal([]string{""}, tokens)
}

func Test_Loops_Checkpoint_Files_PagesThroughEveryPage(t *testing.T) {
	h := NewCommandHarness(t)
	var tokens []string
	serveCheckpointFilePages(h.MockManagementAPI(), [][]map[string]any{
		{loopsCheckpointFile("a.bin")},
		{loopsCheckpointFile("b.bin")},
		{loopsCheckpointFile("c.bin")},
	}, &tokens)

	h.Require.NoError(h.Execute("loops", "checkpoint", "files", "--checkpoint-id", "cp-1"))
	out := h.Stdout.String()
	for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
		h.Require.Contains(out, name)
	}
	// The first request sends no token; each later one sends the previous page's.
	h.Require.Equal([]string{"", "1", "2"}, tokens)
}

func Test_Loops_Checkpoint_Files_EmptyPageEndsWalk(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	// A server that hands back a token forever must not spin: an empty page ends
	// the walk.
	calls := 0
	m.SetRouteFunc("GET", "/v1/loops/checkpoints/cp-1/files", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"presigned_urls":  []map[string]any{},
			"next_page_token": 1,
			"total_count":     0,
		})
	})

	h.Require.NoError(h.Execute("loops", "checkpoint", "files", "--checkpoint-id", "cp-1"))
	h.Require.Equal(1, calls)
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No files found for this Loops checkpoint.")
}

func Test_Loops_Checkpoint_Files_JSONStreamsAcrossPages(t *testing.T) {
	h := NewCommandHarness(t)
	var tokens []string
	serveCheckpointFilePages(h.MockManagementAPI(), [][]map[string]any{
		{loopsCheckpointFile("a.bin")},
		{loopsCheckpointFile("b.bin")},
	}, &tokens)

	h.Require.NoError(h.Execute("loops", "checkpoint", "files",
		"--checkpoint-id", "cp-1", "--output", "json"))
	out := strings.TrimSpace(h.Stdout.String())
	// One flat JSON array of files across both pages, with no response envelope.
	h.Require.True(strings.HasPrefix(out, "["))
	h.Require.True(strings.HasSuffix(out, "]"))
	h.Require.NotContains(out, "presigned_urls")
	h.Require.NotContains(out, "total_count")
	var files []map[string]any
	h.Require.NoError(json.Unmarshal([]byte(out), &files))
	h.Require.Len(files, 2)
	h.Require.Equal("a.bin", files[0]["relative_file_name"])
	h.Require.Equal("b.bin", files[1]["relative_file_name"])
}

func Test_Loops_Checkpoint_Files_JSONL(t *testing.T) {
	h := NewCommandHarness(t)
	var tokens []string
	serveCheckpointFilePages(h.MockManagementAPI(), [][]map[string]any{
		{loopsCheckpointFile("a.bin")},
		{loopsCheckpointFile("b.bin")},
	}, &tokens)

	h.Require.NoError(h.Execute("loops", "checkpoint", "files",
		"--checkpoint-id", "cp-1", "--output", "jsonl"))
	lines := strings.Split(strings.TrimRight(h.Stdout.String(), "\n"), "\n")
	h.Require.Len(lines, 2)
	for _, line := range lines {
		var v map[string]any
		h.Require.NoError(json.Unmarshal([]byte(line), &v))
	}
}

func Test_Loops_Checkpoint_Files_MissingCheckpointID(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("loops", "checkpoint", "files")
	h.Require.ErrorContains(err, "checkpoint-id")
}

func Test_Loops_Checkpoint_Deploy_ForwardsFlags(t *testing.T) {
	h, fake := newTrussHarness(t)

	h.Require.NoError(h.Execute("loops", "checkpoint", "deploy",
		"--run-id", "run-1", "--checkpoint", "step-50", "--checkpoint", "step-100", "--dry-run"))

	c := fake.only(t)
	h.Require.Equal([]string{
		"uv", "tool", "run", "truss@latest", "loops", "checkpoints", "deploy",
		"--run-id", "run-1",
		"--checkpoints", "step-50,step-100",
		"--dry-run",
	}, c.Args)
	h.Require.Contains(c.Env, "BASETEN_TRUSS_AUTH_API_KEY=test-key")
}

func Test_Loops_Checkpoint_Deploy_CheckpointIDs(t *testing.T) {
	h, fake := newTrussHarness(t)

	h.Require.NoError(h.Execute("loops", "checkpoint", "deploy",
		"--checkpoint-id", "cp-1", "--checkpoint-id", "cp-2"))

	h.Require.Equal([]string{
		"uv", "tool", "run", "truss@latest", "loops", "checkpoints", "deploy",
		"--checkpoint-ids", "cp-1,cp-2",
	}, fake.only(t).Args)
}

// serveCheckpointSource answers the source endpoint for cp-1 with source.
func serveCheckpointSource(m *MockManagementAPI, source map[string]any) {
	m.SetRoute("GET", "/v1/loops/checkpoints/cp-1/source", 200, map[string]any{"source": source})
}

func Test_Loops_Checkpoint_Files_VolumeBackedNamesTheCommands(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/loops/checkpoints/cp-1/files", 400, map[string]any{
		"code":    "VALIDATION_ERROR",
		"message": "Checkpoint cp-1 has no presigned URLs. Use GET /v1/loops/checkpoints/cp-1/source to fetch it.",
		"details": map[string]any{"reason": "NOT_PRESIGNABLE"},
	})
	serveCheckpointSource(m, map[string]any{
		"kind": "volume", "volume_ref": "bdn:loops/sampler-r1:step-79", "path": "step-79",
	})

	err := h.Execute("loops", "checkpoint", "files", "--checkpoint-id", "cp-1")
	h.Require.ErrorContains(err, "baseten loops checkpoint download --checkpoint-id cp-1 --out-dir <dir>")
	h.Require.ErrorContains(err, "baseten volume pull bdn:loops/sampler-r1:step-79/step-79 <dir>")
	h.Require.NotContains(err.Error(), "GET /v1/loops")

	// Machine-readable output keeps the API's own error fields.
	h.Stdout.Reset()
	h.Require.Error(h.Execute("loops", "checkpoint", "files", "--checkpoint-id", "cp-1", "--output", "jsonl"))
	h.Require.Contains(h.Stdout.String(), "NOT_PRESIGNABLE")
	h.Require.Contains(h.Stdout.String(), `"api_status_code":400`)
}

func Test_Loops_Checkpoint_Download_VolumeBacked(t *testing.T) {
	h := NewCommandHarness(t)
	serveCheckpointSource(h.MockManagementAPI(), map[string]any{
		"kind": "volume", "volume_ref": "bdn:loops/sampler-r1:step-79", "path": "step%2079",
	})
	fake := withVolumeTransfer(t, h)
	fake.PullResult = &client.PullVolumeResult{Files: 2, Bytes: 2048, Warnings: []client.VolumeWarning{{
		Path: "/step%2079/current", Kind: client.VolumeWarningKindDanglingLink, Detail: "points outside",
	}}}
	dir := t.TempDir()

	h.Require.NoError(h.Execute("loops", "checkpoint", "download",
		"--checkpoint-id", "cp-1", "--out-dir", dir, "--output", "json"))

	opts := fake.PullOptions
	h.Require.Equal("sampler-r1", opts.Ref.Volume)
	h.Require.Equal("step-79", opts.Ref.Tag)
	// The source path is literal: nothing percent-decodes it.
	h.Require.Equal("/step%2079", opts.Ref.Path)
	h.Require.True(opts.StripRefPath)
	h.Require.Equal(dir, opts.DestDir)
	h.Require.Contains(h.Stdout.String(), `"files": 2`)
	h.Require.Contains(h.Stdout.String(), "/step%2079/current")
}

func Test_Loops_Checkpoint_Download_UnknownSourceKind(t *testing.T) {
	h := NewCommandHarness(t)
	serveCheckpointSource(h.MockManagementAPI(), map[string]any{"kind": "tape"})

	err := h.Execute("loops", "checkpoint", "download", "--checkpoint-id", "cp-1", "--out-dir", t.TempDir())
	h.Require.ErrorContains(err, `stored in "tape"`)
}

func Test_Loops_Checkpoint_Download_WholeVersionKeepsNoPath(t *testing.T) {
	h := NewCommandHarness(t)
	serveCheckpointSource(h.MockManagementAPI(), map[string]any{
		"kind": "volume", "volume_ref": "bdn:loops/sampler-r1:step-79", "path": "",
	})
	fake := withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("loops", "checkpoint", "download",
		"--checkpoint-id", "cp-1", "--out-dir", t.TempDir()))
	h.Require.False(fake.PullOptions.StripRefPath)
}

func Test_Loops_Checkpoint_Download_Presigned(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	serveCheckpointSource(m, map[string]any{"kind": "s3"})
	file := loopsCheckpointFile("adapter/model.safetensors")
	file["url"] = m.URL + "/blob"
	var tokens []string
	serveCheckpointFilePages(m, [][]map[string]any{{file}}, &tokens)
	m.SetRouteFunc("GET", "/blob", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("weights"))
	})
	dir := filepath.Join(t.TempDir(), "out")

	h.Require.NoError(h.Execute("loops", "checkpoint", "download", "--checkpoint-id", "cp-1", "--out-dir", dir))
	got, err := os.ReadFile(filepath.Join(dir, "adapter", "model.safetensors"))
	h.Require.NoError(err)
	h.Require.Equal("weights", string(got))
	h.Require.Contains(h.Stdout.String(), "1 files, 7 B")
}

func Test_Loops_Checkpoint_Download_PresignedRefusesEscapingName(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	serveCheckpointSource(m, map[string]any{"kind": "s3"})
	file := loopsCheckpointFile("../escaped.bin")
	file["url"] = m.URL + "/blob"
	var tokens []string
	serveCheckpointFilePages(m, [][]map[string]any{{file}}, &tokens)
	m.SetRouteFunc("GET", "/blob", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("weights"))
	})
	parent := t.TempDir()

	err := h.Execute("loops", "checkpoint", "download",
		"--checkpoint-id", "cp-1", "--out-dir", filepath.Join(parent, "out"))
	h.Require.Error(err)
	h.Require.NoFileExists(filepath.Join(parent, "escaped.bin"))
}
