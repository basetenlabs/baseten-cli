package e2etests

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Minimal Truss source files baked into the test binary.
// trussConfigTmpl is the lifecycle model's config. external_package_dirs points
// at a sibling dir (see writeTruss) so the push exercises gather. Its contents
// are inlined into the archive's packages/ and the field is stripped from the
// config the server builds from.
const trussConfigTmpl = `model_name: %s
python_version: py313
resources:
  cpu: 50m
  memory: 50Mi
  use_gpu: false
runtime:
  remote_ssh:
    enabled: true
external_package_dirs:
  - ../extpkg
`

// e2eExternalConst is exported by the external package module and echoed back
// by the model's predict, proving the inlined packages/ dir is importable.
const e2eExternalConst = "baseten-e2e-external-ok"
const e2eExternalModule = "EXTERNAL_CONST = \"" + e2eExternalConst + "\"\n"

// Marker tokens emitted by the test model's load() and asserted by the Logs
// phase. The shared marker scopes queries to our lines, and the per-level words
// drive the min-level / includes / excludes assertions. A fixed marker is
// safe because we only ever query this deployment's logs.
const (
	e2eLogMarker      = "baseten-e2e-log"
	e2eLogInfoWord    = "apple"
	e2eLogWarningWord = "banana"
	e2eLogErrorWord   = "cherry"

	// e2ePageMarker tags the burst of lines the pagination sub-test filters to,
	// and e2ePageTotalLineCount must match the loop count in trussModelPy.
	e2ePageMarker         = "baseten-e2e-pagination"
	e2ePageTotalLineCount = 30
)

const trussModelPy = `import logging
import time

from fastapi.responses import StreamingResponse

# Imported from the external package dir, inlined into packages/ on push.
from e2e_ext import EXTERNAL_CONST

_logger = logging.getLogger(__name__)

class Model:
    def load(self):
        _logger.info("baseten-e2e-log info apple")
        _logger.warning("baseten-e2e-log warning banana")
        _logger.error("baseten-e2e-log error cherry")
        # Emit e2ePageTotalLineCount uniquely-numbered lines, spaced well past a
        # millisecond apart so each lands in its own timestamp regardless of the
        # logging pipeline's timestamp granularity; otherwise several lines could
        # share one millisecond and a small --page-size would trip the
        # single-millisecond-burst failure. The pagination sub-test filters to
        # these with --includes and pages them with a tiny --page-size.
        for i in range(30):
            time.sleep(0.02)
            _logger.info("baseten-e2e-pagination line %02d" % i)

    def predict(self, request):
        if request.get("style") == "external":
            return {"external_const": EXTERNAL_CONST}
        if request.get("style") == "streaming":
            chunks = request.get("chunks", ["alpha", "beta", "gamma"])
            def gen():
                for c in chunks:
                    yield c
            return gen()
        if request.get("style") == "sse":
            chunks = request.get("chunks", ["alpha", "beta", "gamma"])
            def gen():
                for c in chunks:
                    yield f"data: {c}\n\n"
            return StreamingResponse(gen(), media_type="text/event-stream")
        return {"got request": request}
`

// pushedDeployment is the JSON shape returned by `model push --output json`.
type pushedDeployment struct {
	Model struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"model"`
	Deployment struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"deployment"`
}

// logLine is the subset of a log record the Logs phases assert on.
type logLine struct {
	Message string `json:"message"`
	Level   string `json:"level"`
}

// writeTruss materializes the baked-in Truss source and returns the truss dir.
// The truss lives in a "truss" subdir alongside an "extpkg" sibling so
// config.yaml's `external_package_dirs: [../extpkg]` resolves, and the sibling
// holds the module imported by model.py.
func writeTruss(t *testing.T, modelName string) string {
	t.Helper()
	parent := t.TempDir()

	extDir := filepath.Join(parent, "extpkg")
	require.NoError(t, os.MkdirAll(extDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(extDir, "e2e_ext.py"), []byte(e2eExternalModule), 0o644))

	dir := filepath.Join(parent, "truss")
	cfg := fmt.Sprintf(trussConfigTmpl, modelName)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "model"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "model", "model.py"), []byte(trussModelPy), 0o644))
	return dir
}

// failureLogLineLimit caps how many log lines are pulled per deployment when
// dumping after a failure. Enough to cover a load() and a few requests without
// burying the failure itself.
const failureLogLineLimit = 300

// dumpModelLogsIfFailure writes every deployment's recent logs into the test
// output when the test has failed, and does nothing otherwise. Call it from the
// top of a test's cleanup, before the model is deleted. The platform drops the
// logs with the model, so this is the only durable copy of what the container
// printed. Every step is best-effort, including a recover, since this runs
// after the real failure and must not replace it with one of its own.
func (e *e2eEnv) dumpModelLogsIfFailure(modelName string) {
	if !e.T.Failed() {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.T.Logf("dumping logs for model %q panicked: %v", modelName, r)
		}
	}()
	// The log fetches should not eat into the deletion's budget, so this gets
	// its own context.
	ctx, cancel := e.cleanupTimeout(2 * time.Minute)
	defer cancel()

	out, errOut, err := e.cliCtx(ctx, "model", "deployment", "list",
		"--model-name", modelName, "--output", "json")
	if err != nil {
		e.T.Logf("could not list deployments of model %q for log dump: %v\nstderr: %s",
			modelName, err, errOut)
		return
	}
	var resp struct {
		Deployments []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		e.T.Logf("could not parse deployments of model %q for log dump: %v", modelName, err)
		return
	}
	for _, d := range resp.Deployments {
		logs, errOut, err := e.cliCtx(ctx, "model", "deployment", "logs",
			"--model-name", modelName, "--deployment-id", d.ID,
			"--since", "1h", "--limit", fmt.Sprint(failureLogLineLimit))
		if err != nil {
			e.T.Logf("could not fetch logs of deployment %s (%s) for log dump: %v\nstderr: %s",
				d.ID, d.Name, err, errOut)
			continue
		}
		e.T.Logf("logs for model %q deployment %s (%s, status %s):\n%s",
			modelName, d.ID, d.Name, d.Status, logs)
	}
}

// lookupModelIDByName is the fallback used at cleanup when we couldn't parse
// the push response (e.g. push failed mid-way). Takes an explicit context
// because its callers run in cleanup, after T.Context() is canceled. Returns ""
// if not found.
func (e *e2eEnv) lookupModelIDByName(ctx context.Context, name string) string {
	e.T.Helper()
	out, _, err := e.cliCtx(ctx, "api", "management", "models")
	if err != nil {
		return ""
	}
	var resp struct {
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		return ""
	}
	for _, m := range resp.Models {
		if m.Name == name {
			return m.ID
		}
	}
	return ""
}
