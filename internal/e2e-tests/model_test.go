package e2etests

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// TestE2EModelLifecycle pushes a fresh model, drives the management and
// inference APIs against it, redeploys, and tears it down.
func TestE2EModelLifecycle(t *testing.T) {
	// TODO: Remove once model builds complete in the e2e organization again.
	t.Skip("model builds currently do not complete in the e2e organization")
	e := newE2E(t)
	l := newLifecycle(e)
	e.run("APIManagement", l.APIManagement)
	e.run("APIInference", l.APIInference)
	e.run("Model", l.Model)
	e.run("Deployment", l.Deployment)
	e.run("Activate", l.Activate)
	e.run("Logs", l.Logs)
	e.run("Environment", l.Environment)
	e.run("ModelPredict", l.ModelPredict)
	e.run("Metrics", l.Metrics)
	e.run("AuditLogs", l.AuditLogs)
	e.run("SSH", l.SSH)
	e.run("DeploymentSettings", l.DeploymentSettings)
	e.run("EnvironmentSettings", l.EnvironmentSettings)
	e.run("AutoscalingSchedule", l.AutoscalingSchedule)
	e.run("Redeploy", l.Redeploy)
	e.run("Delete", l.Delete)
}

// lifecycle holds the state shared across the lifecycle sub-tests. Created
// by [newLifecycle], which also performs the initial push and registers
// teardown.
type lifecycle struct {
	modelName           string
	modelDir            string
	modelID             string
	initialDeploymentID string
	// deploymentName is the initial deployment's server-assigned name, captured
	// in the Deployment phase and reused by the name-based lookups.
	deploymentName string
}

// newLifecycle materializes the truss source, performs the initial push to
// production, and registers cleanup. Fatals on setup failure so sub-tests can
// assume valid state.
func newLifecycle(e *e2eEnv) *lifecycle {
	l := &lifecycle{
		modelName: fmt.Sprintf("cli-e2e-%s", randomSuffix(e.T)),
	}
	l.modelDir = writeTruss(e.T, l.modelName)

	// Register cleanup before the push so even a partial create gets removed.
	e.T.Cleanup(func() {
		e.dumpModelLogsIfFailure(l.modelName)
		if os.Getenv("BASETEN_E2E_KEEP_MODEL") != "" {
			e.T.Logf("BASETEN_E2E_KEEP_MODEL set; leaving model %q in place", l.modelName)
			return
		}
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		if l.modelID == "" {
			l.modelID = e.lookupModelIDByName(ctx, l.modelName)
		}
		if l.modelID == "" {
			return
		}
		e.T.Logf("deleting model %s (%s)", l.modelName, l.modelID)
		if _, errOut, err := e.cliCtx(ctx, "model", "delete", "--model-id", l.modelID, "--yes"); err != nil {
			e.T.Logf("cleanup delete failed: %v\nstderr: %s", err, errOut)
		}
	})

	e.step("pushing model %s to production", l.modelName)
	ctx, cancel := e.timeout(pushCLITimeout)
	defer cancel()
	pushOut := e.mustCLICtx(ctx, "model", "push", "--dir", l.modelDir, "--environment", "production", "--wait", "--output", "json")
	e.step("pushed model %s", l.modelName)
	var initial pushedDeployment
	e.NoError(json.Unmarshal([]byte(pushOut), &initial))
	e.Equal(l.modelName, initial.Model.Name)
	l.modelID = initial.Model.ID
	l.initialDeploymentID = initial.Deployment.ID
	l.deploymentName = initial.Deployment.Name
	return l
}

func (l *lifecycle) APIManagement(e *e2eEnv) {
	e.run("ListIncludesModel", func(e *e2eEnv) {
		out := e.mustCLI("api", "management", "models")
		var resp struct {
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		found := false
		for _, m := range resp.Models {
			if m.ID == l.modelID {
				found = true
				break
			}
		}
		e.True(found, "model %s missing from list", l.modelID)
	})

	e.run("GetModel", func(e *e2eEnv) {
		out := e.mustCLI("api", "management", "models/"+l.modelID)
		var resp map[string]any
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(l.modelID, resp["id"])
		e.Equal(l.modelName, resp["name"])
	})

	e.run("GetModelJQ", func(e *e2eEnv) {
		out := e.mustCLI("api", "management", "--jq", ".id", "models/"+l.modelID)
		e.Equal(fmt.Sprintf("%q\n", l.modelID), out)
	})

	e.run("ListDeployments", func(e *e2eEnv) {
		out := e.mustCLI("api", "management", "models/"+l.modelID+"/deployments")
		var resp struct {
			Deployments []map[string]any `json:"deployments"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.NotEmpty(resp.Deployments)
	})

	e.run("NotFound", func(e *e2eEnv) {
		_, errOut, err := e.cli("api", "management", "models/does-not-exist")
		e.Error(err)
		e.Contains(errOut, "status 404")
	})
}

func (l *lifecycle) APIInference(e *e2eEnv) {
	out := e.mustCLI("api", "inference", "--model-id", l.modelID, "-F", "x=1", "production/predict")
	var resp map[string]any
	e.NoError(json.Unmarshal([]byte(out), &resp))
	e.Equal(map[string]any{"got request": map[string]any{"x": float64(1)}}, resp)
}

func (l *lifecycle) Model(e *e2eEnv) {
	e.run("List", func(e *e2eEnv) {
		out := e.mustCLI("model", "list", "--output", "json")
		var resp struct {
			Models []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"models"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		for _, m := range resp.Models {
			if m.ID == l.modelID {
				e.Equal(l.modelName, m.Name)
				return
			}
		}
		e.T.Fatalf("model %s missing from model list", l.modelID)
	})

	e.run("DescribeByID", func(e *e2eEnv) {
		out := e.mustCLI("model", "describe", "--model-id", l.modelID, "--output", "json")
		var resp struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(l.modelID, resp.ID)
		e.Equal(l.modelName, resp.Name)
	})

	e.run("DescribeByName", func(e *e2eEnv) {
		out := e.mustCLI("model", "describe", "--model-name", l.modelName, "--output", "json")
		var resp struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(l.modelID, resp.ID)
		e.Equal(l.modelName, resp.Name)
	})

	e.run("Rename", func(e *e2eEnv) {
		renamed := l.modelName + "-renamed"
		e.mustCLI("model", "rename", "--model-id", l.modelID, "--new-name", renamed)
		out := e.mustCLI("model", "describe", "--model-id", l.modelID, "--jq", ".name")
		e.JSONEq(fmt.Sprintf("%q", renamed), out)

		// Renamed back so the later name-based lookups still resolve.
		e.mustCLI("model", "rename", "--model-name", renamed, "--new-name", l.modelName)
		out = e.mustCLI("model", "describe", "--model-id", l.modelID, "--jq", ".name")
		e.JSONEq(fmt.Sprintf("%q", l.modelName), out)
	})
}

func (l *lifecycle) Deployment(e *e2eEnv) {
	e.run("List", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "list", "--model-id", l.modelID, "--output", "json")
		var resp struct {
			Deployments []struct {
				ID      string `json:"id"`
				ModelID string `json:"model_id"`
			} `json:"deployments"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		for _, d := range resp.Deployments {
			if d.ID == l.initialDeploymentID {
				e.Equal(l.modelID, d.ModelID)
				return
			}
		}
		e.T.Fatalf("deployment %s missing from deployment list", l.initialDeploymentID)
	})

	e.run("Describe", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "describe",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--output", "json")
		var resp struct {
			ID      string `json:"id"`
			ModelID string `json:"model_id"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(l.initialDeploymentID, resp.ID)
		e.Equal(l.modelID, resp.ModelID)
	})

	e.run("DescribeByName", func(e *e2eEnv) {
		// Resolving both the model and the deployment by name (server-side
		// ?name= filters) yields the same deployment as the IDs.
		e.NotEmpty(l.deploymentName, "deployment missing name")
		out := e.mustCLI("model", "deployment", "describe",
			"--model-name", l.modelName, "--deployment-name", l.deploymentName, "--output", "json")
		var resp struct {
			ID string `json:"id"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(l.initialDeploymentID, resp.ID)
	})

	e.run("Config_Text", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "config",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID)
		e.Equal(fmt.Sprintf(trussConfigTmpl, l.modelName), out)
	})

	e.run("Config_JSON", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "config",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--output", "json")
		var resp struct {
			Config    map[string]any `json:"config"`
			RawConfig *string        `json:"raw_config"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.NotNil(resp.RawConfig, "raw_config should be persisted from the original push")
		e.Equal(fmt.Sprintf(trussConfigTmpl, l.modelName), *resp.RawConfig)
	})

	e.run("Download_OutDir", func(e *e2eEnv) {
		outDir := filepath.Join(e.T.TempDir(), "truss")
		e.mustCLI("model", "deployment", "download",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--out-dir", outDir)

		// The downloaded archive is the gathered truss: external_package_dirs is
		// stripped and the external module is inlined under packages/. The config
		// is re-marshalled server-side, so assert on structure, not exact bytes.
		gotCfg, err := os.ReadFile(filepath.Join(outDir, "config.yaml"))
		e.NoError(err)
		var cfgMap map[string]any
		e.NoError(yaml.Unmarshal(gotCfg, &cfgMap))
		e.Equal(l.modelName, cfgMap["model_name"])
		e.NotContains(cfgMap, "external_package_dirs")
		gotModel, err := os.ReadFile(filepath.Join(outDir, "model", "model.py"))
		e.NoError(err)
		e.Equal(trussModelPy, string(gotModel))
		gotExt, err := os.ReadFile(filepath.Join(outDir, "packages", "e2e_ext.py"))
		e.NoError(err)
		e.Equal(e2eExternalModule, string(gotExt))
	})

	e.run("Download_OutFile", func(e *e2eEnv) {
		outFile := filepath.Join(e.T.TempDir(), "truss.tar")
		e.mustCLI("model", "deployment", "download",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--out-file", outFile)
		st, err := os.Stat(outFile)
		e.NoError(err)
		e.Greater(st.Size(), int64(0), "downloaded tar should be non-empty")
	})
}

// Activate checks that activating a deployment is idempotent. The push in
// newLifecycle left this deployment active, so every activate here is the
// already-active case: the server reports no_op and the CLI says so rather than
// claiming it activated anything.
func (l *lifecycle) Activate(e *e2eEnv) {
	e.run("JSON", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "activate",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--output", "json")
		var resp struct {
			Success bool `json:"success"`
			NoOp    bool `json:"no_op"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.True(resp.Success, "activating an active deployment should still succeed")
		e.True(resp.NoOp, "activating an active deployment should be a no-op")
	})

	e.run("Text", func(e *e2eEnv) {
		out, errOut, err := e.cli("model", "deployment", "activate",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID)
		e.NoError(err, "stderr: %s", errOut)
		e.Empty(out, "activate writes nothing to stdout in text mode")
		e.Contains(errOut, fmt.Sprintf("Deployment %s was already active", l.initialDeploymentID))
	})
}

// collectLogs runs `model deployment logs --output jsonl` over the last hour
// with the given extra filter args and parses each line. CLI errors are
// returned (not fatal) so callers can retry while logs propagate.
func (l *lifecycle) collectLogs(e *e2eEnv, extraArgs ...string) ([]logLine, error) {
	e.T.Helper()
	return l.collectLogsFrom(e, append([]string{"model", "deployment", "logs",
		"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID,
		"--since", "1h", "--output", "jsonl"}, extraArgs...)...)
}

// collectEnvLogs is collectLogs over the production environment path. The model
// is pushed to production, so its current deployment is initialDeploymentID.
func (l *lifecycle) collectEnvLogs(e *e2eEnv, extraArgs ...string) ([]logLine, error) {
	e.T.Helper()
	return l.collectLogsFrom(e, append([]string{"model", "environment", "logs",
		"--model-id", l.modelID, "--environment", "production",
		"--since", "1h", "--output", "jsonl"}, extraArgs...)...)
}

// collectLogsFrom runs a `... logs --output jsonl` command and parses each line.
// CLI errors are returned (not fatal) so callers can retry while logs propagate.
func (l *lifecycle) collectLogsFrom(e *e2eEnv, args ...string) ([]logLine, error) {
	e.T.Helper()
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

func (l *lifecycle) Logs(e *e2eEnv) {
	contains := func(lines []logLine, word string) bool {
		for _, ll := range lines {
			if strings.Contains(ll.Message, word) {
				return true
			}
		}
		return false
	}
	mustCollect := func(e *e2eEnv, extraArgs ...string) []logLine {
		lines, err := l.collectLogs(e, extraArgs...)
		e.NoError(err)
		return lines
	}

	// Loki can lag well past the deployment going ACTIVE before the load()
	// log lines are queryable; poll generously until the info marker lands.
	var lines []logLine
	e.Eventually(func() bool {
		got, err := l.collectLogs(e)
		if err != nil {
			return false
		}
		lines = got
		return contains(lines, e2eLogInfoWord)
	}, 90*time.Second, 3*time.Second, "info log line never appeared")

	e.run("AllLevels", func(e *e2eEnv) {
		e.True(contains(lines, e2eLogInfoWord), "info line missing")
		e.True(contains(lines, e2eLogWarningWord), "warning line missing")
		e.True(contains(lines, e2eLogErrorWord), "error line missing")
	})

	e.run("MinLevelWarning", func(e *e2eEnv) {
		lines := mustCollect(e, "--min-level", "warning")
		e.False(contains(lines, e2eLogInfoWord), "info should be filtered out")
		e.True(contains(lines, e2eLogWarningWord))
		e.True(contains(lines, e2eLogErrorWord))
	})

	e.run("MinLevelError", func(e *e2eEnv) {
		lines := mustCollect(e, "--min-level", "error")
		e.False(contains(lines, e2eLogInfoWord))
		e.False(contains(lines, e2eLogWarningWord))
		e.True(contains(lines, e2eLogErrorWord))
	})

	e.run("Includes", func(e *e2eEnv) {
		lines := mustCollect(e, "--includes", e2eLogWarningWord)
		e.NotEmpty(lines)
		for _, ll := range lines {
			e.Contains(ll.Message, e2eLogWarningWord)
		}
	})

	e.run("Excludes", func(e *e2eEnv) {
		lines := mustCollect(e, "--includes", e2eLogMarker, "--excludes", e2eLogWarningWord)
		e.True(contains(lines, e2eLogInfoWord))
		e.True(contains(lines, e2eLogErrorWord))
		e.False(contains(lines, e2eLogWarningWord))
	})

	// Backward pagination must return the same set as a single fetch. With a
	// tiny --page-size the CLI is forced to walk several pages over the burst of
	// uniquely-numbered lines; the result must match an unpaged fetch exactly,
	// proving no line is lost or duplicated at a page seam.
	e.run("Pagination", func(e *e2eEnv) {
		msgs := func(lines []logLine) []string {
			out := make([]string, len(lines))
			for i, ll := range lines {
				out[i] = ll.Message
			}
			return out
		}
		// Wait until every pagination line is queryable so the two fetches below
		// see a stable set rather than racing log propagation.
		var full []logLine
		e.Eventually(func() bool {
			got, err := l.collectLogs(e, "--includes", e2ePageMarker, "--limit", "0")
			if err != nil {
				return false
			}
			full = got
			return len(full) >= e2ePageTotalLineCount
		}, 90*time.Second, 3*time.Second, "pagination lines never appeared")

		paged, err := l.collectLogs(e, "--includes", e2ePageMarker, "--limit", "0", "--page-size", "7")
		e.NoError(err)
		// Same multiset as the single fetch, and enough lines that page-size 7
		// spanned multiple requests.
		e.Greater(len(full), 7)
		e.ElementsMatch(msgs(full), msgs(paged))
	})

	// The environment logs path spans the versions active on the environment;
	// production's current deployment is this model, so the same markers show
	// up and filters apply identically.
	e.run("Environment", func(e *e2eEnv) {
		lines, err := l.collectEnvLogs(e)
		e.NoError(err)
		e.True(contains(lines, e2eLogInfoWord), "info line missing")
		e.True(contains(lines, e2eLogWarningWord), "warning line missing")
		e.True(contains(lines, e2eLogErrorWord), "error line missing")

		filtered, err := l.collectEnvLogs(e, "--min-level", "error")
		e.NoError(err)
		e.False(contains(filtered, e2eLogInfoWord), "info should be filtered out")
		e.True(contains(filtered, e2eLogErrorWord))
	})
}

func (l *lifecycle) Environment(e *e2eEnv) {
	e.run("List", func(e *e2eEnv) {
		out := e.mustCLI("model", "environment", "list", "--model-id", l.modelID, "--output", "json")
		var resp struct {
			Environments []struct {
				Name              string `json:"name"`
				ModelID           string `json:"model_id"`
				CurrentDeployment struct {
					ID string `json:"id"`
				} `json:"current_deployment"`
			} `json:"environments"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		for _, env := range resp.Environments {
			if env.Name == "production" {
				e.Equal(l.modelID, env.ModelID)
				e.Equal(l.initialDeploymentID, env.CurrentDeployment.ID)
				return
			}
		}
		e.T.Fatalf("production environment missing from environment list")
	})

	e.run("Describe", func(e *e2eEnv) {
		out := e.mustCLI("model", "environment", "describe",
			"--model-id", l.modelID, "--environment", "production", "--output", "json")
		var resp struct {
			Name              string `json:"name"`
			ModelID           string `json:"model_id"`
			CurrentDeployment struct {
				ID string `json:"id"`
			} `json:"current_deployment"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal("production", resp.Name)
		e.Equal(l.modelID, resp.ModelID)
		e.Equal(l.initialDeploymentID, resp.CurrentDeployment.ID)
	})
}

func (l *lifecycle) ModelPredict(e *e2eEnv) {
	e.run("Default", func(e *e2eEnv) {
		out := e.mustCLI("model", "predict", "--model-id", l.modelID, "--data", `{"x":1}`, "--output", "json")
		var resp map[string]any
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(map[string]any{"got request": map[string]any{"x": float64(1)}}, resp)
	})

	e.run("ExternalPackage", func(e *e2eEnv) {
		out := e.mustCLI("model", "predict", "--model-id", l.modelID, "--data", `{"style":"external"}`, "--output", "json")
		var resp map[string]any
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(map[string]any{"external_const": e2eExternalConst}, resp)
	})

	e.run("ByDeploymentName", func(e *e2eEnv) {
		// Targets the deployment by resolving both the model and the deployment
		// by name (server-side ?name= filters).
		e.NotEmpty(l.deploymentName, "deployment missing name")
		out := e.mustCLI("model", "predict",
			"--model-name", l.modelName, "--deployment-name", l.deploymentName,
			"--data", `{"x":1}`, "--output", "json")
		var resp map[string]any
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(map[string]any{"got request": map[string]any{"x": float64(1)}}, resp)
	})

	e.run("Streaming_Text", func(e *e2eEnv) {
		out := e.mustCLI("model", "predict", "--model-id", l.modelID,
			"--data", `{"style":"streaming","chunks":["alpha","beta","gamma"]}`)
		e.Equal("alphabetagamma", out)
	})

	e.run("SSE_JSONL", func(e *e2eEnv) {
		out := e.mustCLI("model", "predict", "--model-id", l.modelID,
			"--data", `{"style":"sse","chunks":["alpha","beta","gamma"]}`,
			"--output", "jsonl")
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		e.Equal(3, len(lines), "SSE should yield one envelope per data: event")
		var concat []byte
		for _, line := range lines {
			var env struct {
				Body string `json:"body"`
			}
			e.NoError(json.Unmarshal([]byte(line), &env))
			b, err := base64.StdEncoding.DecodeString(env.Body)
			e.NoError(err)
			concat = append(concat, b...)
		}
		e.Equal([]byte("alphabetagamma"), concat)
	})
}

func (l *lifecycle) Metrics(e *e2eEnv) {
	type metricsResp struct {
		Mode              string `json:"mode"`
		MetricDescriptors []struct {
			Name string `json:"name"`
		} `json:"metric_descriptors"`
	}
	hasDescriptor := func(r metricsResp, name string) bool {
		for _, d := range r.MetricDescriptors {
			if d.Name == name {
				return true
			}
		}
		return false
	}

	// current is a point-in-time snapshot. baseten_replicas_active is always
	// registered for a deployment, so the descriptor must appear; its value may
	// be 0, so this asserts shape only, never a value.
	e.run("Current", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "metrics",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--output", "json")
		var resp metricsResp
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal("CURRENT", resp.Mode)
		e.True(hasDescriptor(resp, "baseten_replicas_active"),
			"baseten_replicas_active missing from current snapshot")
	})

	// series exercises the windowed path; assert only the envelope shape (mode +
	// descriptors present), not values, which may be empty this soon after deploy.
	e.run("Series", func(e *e2eEnv) {
		out := e.mustCLI("model", "deployment", "metrics",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID,
			"--mode", "series", "--since", "1h", "--output", "json")
		var resp metricsResp
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal("SERIES", resp.Mode)
		e.NotEmpty(resp.MetricDescriptors)
	})

	// The environment metrics path aggregates across the deployments active on
	// the environment; production's current deployment is this model, so the
	// same registered descriptor appears. Shape only, never a value.
	e.run("Environment", func(e *e2eEnv) {
		out := e.mustCLI("model", "environment", "metrics",
			"--model-id", l.modelID, "--environment", "production", "--output", "json")
		var resp metricsResp
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal("CURRENT", resp.Mode)
		e.True(hasDescriptor(resp, "baseten_replicas_active"),
			"baseten_replicas_active missing from current snapshot")
	})
}

// AuditLogs verifies the deploy performed in newLifecycle shows up in the audit
// log, at both model and org scope.
//
// Audit entries are written synchronously to Postgres in the request
// transaction and the REST endpoint reads from that same table, so the entry is
// committed before `model push --wait` returned. The short poll only absorbs
// trivial read jitter; do not stretch it to match the Logs phase, whose long
// wait is for Loki, a genuinely lagging store.
func (l *lifecycle) AuditLogs(e *e2eEnv) {
	// event_data is the discriminated deploy payload; these fields are populated
	// for a MODEL_DEPLOYED entry.
	type auditEntry struct {
		EventType string `json:"event_type"`
		EventData struct {
			ModelID      string `json:"model_id"`
			ModelName    string `json:"model_name"`
			DeploymentID string `json:"deployment_id"`
		} `json:"event_data"`
	}
	// fetch runs the CLI and parses the JSON array; returns an error (rather
	// than failing) so it is safe to call inside Eventually.
	fetch := func(e *e2eEnv, args ...string) ([]auditEntry, error) {
		out, _, err := e.cli(args...)
		if err != nil {
			return nil, err
		}
		var entries []auditEntry
		if err := json.Unmarshal([]byte(out), &entries); err != nil {
			return nil, err
		}
		return entries, nil
	}
	// findDeploy returns the first MODEL_DEPLOYED entry, or nil if none is
	// present, for asserting on its payload after the poll succeeds.
	findDeploy := func(entries []auditEntry) *auditEntry {
		for i := range entries {
			if entries[i].EventType == "MODEL_DEPLOYED" {
				return &entries[i]
			}
		}
		return nil
	}

	// Model scope: the endpoint filters by model server-side. Assert the deploy
	// payload references this model, not just that some deploy event exists.
	e.run("ModelScoped", func(e *e2eEnv) {
		var deploy *auditEntry
		e.Eventually(func() bool {
			entries, err := fetch(e, "model", "audit-logs", "--model-id", l.modelID, "--output", "json")
			if err != nil {
				return false
			}
			deploy = findDeploy(entries)
			return deploy != nil
		}, 10*time.Second, 1*time.Second, "MODEL_DEPLOYED audit entry never appeared for the model")
		e.Equal(l.modelID, deploy.EventData.ModelID, "deploy entry should reference this model")
		e.Equal(l.modelName, deploy.EventData.ModelName)
	})

	// Org scope with slice filters: --deployment-id (a []string query param) and
	// --event-type-group (a named-element enum slice) must both round-trip to the
	// backend as repeated query params. Asserting the entry's deployment_id
	// equals the one we filtered on proves the filter was honored, not dropped or
	// mis-encoded.
	e.run("OrgScopedFiltered", func(e *e2eEnv) {
		var deploy *auditEntry
		e.Eventually(func() bool {
			entries, err := fetch(e, "org", "audit-logs",
				"--deployment-id", l.initialDeploymentID,
				"--event-type-group", "deployed",
				"--output", "json")
			if err != nil {
				return false
			}
			deploy = findDeploy(entries)
			return deploy != nil
		}, 10*time.Second, 1*time.Second, "MODEL_DEPLOYED audit entry never appeared at org scope for the deployment")
		e.Equal(l.initialDeploymentID, deploy.EventData.DeploymentID, "filtered deploy entry should reference the requested deployment")
	})
}

// SSH exercises the full `baseten ssh` flow against the live deployment: it
// runs setup, then connects with the system ssh client (which invokes the CLI
// for the sign/proxy steps) and cats the remote model.py, asserting it matches
// what was pushed.
func (l *lifecycle) SSH(e *e2eEnv) {
	// The generated config invokes `baseten ssh sign|proxy` via the ssh client,
	// and BASETEN_SSH_BINARY_OVERRIDE points its baked command at the built CLI.
	// The keypair/cert/JWT cache and the ssh config live in temp locations.
	configPath := filepath.Join(e.T.TempDir(), "config")
	e.setenv("BASETEN_SSH_DIR", e.T.TempDir())
	e.setenv("BASETEN_SSH_CONFIG_PATH", configPath)
	e.setenv("BASETEN_SSH_BINARY_OVERRIDE", e2eBinary)

	e.mustCLI("ssh", "setup")

	// runSSH connects with the system ssh client, which runs the CLI with this
	// test's environment for the sign/proxy steps, and cats the remote model.py.
	runSSH := func(host string) (string, error) {
		ctx, cancel := e.timeout(45 * time.Second)
		defer cancel()
		var stdout, stderr bytes.Buffer
		c := exec.CommandContext(ctx, "ssh", "-F", configPath,
			"-o", "BatchMode=yes", "-o", "ConnectTimeout=30",
			host, "cat", "/app/model/model.py")
		c.Env = e.environ()
		c.Stdout, c.Stderr = &stdout, &stderr
		if err := c.Run(); err != nil {
			return "", fmt.Errorf("%w\nstderr: %s", err, stderr.String())
		}
		return stdout.String(), nil
	}

	// Deployment form. The workload's sshd can lag behind the deployment going
	// ACTIVE, so retry the first connection until it succeeds or the deadline
	// passes.
	deploymentHost := fmt.Sprintf("model-%s-%s.ssh.baseten.co", l.modelID, l.initialDeploymentID)
	var modelPy string
	e.Eventually(func() bool {
		out, err := runSSH(deploymentHost)
		if err != nil {
			e.T.Logf("ssh connect attempt to %s failed: %v", deploymentHost, err)
			return false
		}
		modelPy = out
		return true
	}, 3*time.Minute, 10*time.Second, "ssh connect to %s never succeeded", deploymentHost)
	e.Equal(trussModelPy, modelPy, "remote /app/model/model.py should match the pushed source")

	// Environment form: <env>.model-<id> resolves the environment's current
	// deployment (production points at initialDeploymentID) client-side in sign.
	// The workload is already warm from the connection above, so connect directly
	// without the retry loop.
	environmentHost := fmt.Sprintf("production.model-%s.ssh.baseten.co", l.modelID)
	envModelPy, err := runSSH(environmentHost)
	e.NoError(err, "ssh connect to environment host %s", environmentHost)
	e.Equal(trussModelPy, envModelPy,
		"remote /app/model/model.py via the environment host should match the pushed source")
}

func (l *lifecycle) Redeploy(e *e2eEnv) {
	// Creating the environment is opt-in, so a push naming one the model does
	// not have is rejected. This fails at prepare, before the archive uploads.
	missingEnv := "nope-" + randomSuffix(e.T)
	_, errOut, err := e.cli("model", "push", "--dir", l.modelDir, "--environment", missingEnv)
	e.Error(err, "push to a nonexistent environment should fail; stdout was %s", errOut)
	e.Contains(errOut, missingEnv)

	e.step("re-pushing model %s to production", l.modelName)
	ctx, cancel := e.timeout(pushCLITimeout)
	defer cancel()
	out := e.mustCLICtx(ctx, "model", "push", "--dir", l.modelDir, "--environment", "production", "--wait", "--output", "json")
	e.step("re-pushed model %s", l.modelName)
	var redeploy pushedDeployment
	e.NoError(json.Unmarshal([]byte(out), &redeploy))
	e.Equal(l.modelID, redeploy.Model.ID, "redeploy should reuse existing model")
	e.NotEqual(l.initialDeploymentID, redeploy.Deployment.ID, "redeploy should create a new deployment")
}

func (l *lifecycle) Delete(e *e2eEnv) {
	deletedID := l.modelID
	e.mustCLI("model", "delete", "--model-id", deletedID, "--yes")
	l.modelID = ""

	_, errOut, err := e.cli("model", "describe", "--model-id", deletedID)
	e.Error(err, "fetch should fail after delete; stderr: %s", errOut)
}
