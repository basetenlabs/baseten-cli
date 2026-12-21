package e2etests

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// e2eModelAPI is a Model API that is always available to the e2e workspace.
const e2eModelAPI = "labs/standard-testing"

// TestE2EModelAPI exercises the model-api commands against a real backend.
func TestE2EModelAPI(t *testing.T) {
	e := newE2E(t)

	e.run("Predict", func(e *e2eEnv) {
		out := e.mustCLI("model-api", "predict", "--model", e2eModelAPI, "--content", "hi")
		e.NotEmpty(strings.TrimSpace(out), "predict returned no reply")
	})

	// Intentionally asserts nothing about the Predict above; this is wholly
	// independent, just a sanity check that the command works and the shape is
	// right.
	e.run("Usage", func(e *e2eEnv) {
		out := e.mustCLI("model-api", "usage", "--since", "1h", "--bucket-width", "1m",
			"--group-by", "model", "--group-by", "team", "--output", "json")
		var buckets []struct {
			StartTime time.Time `json:"start_time"`
			EndTime   time.Time `json:"end_time"`
		}
		e.NoError(json.Unmarshal([]byte(out), &buckets))
		// Buckets are gapless, so a 1h window always returns buckets even with no usage.
		e.NotEmpty(buckets)
		for _, b := range buckets {
			e.True(b.StartTime.Before(b.EndTime), "bucket start %v not before end %v", b.StartTime, b.EndTime)
		}
	})

	// Intentionally asserts nothing about the Predict above; this is wholly
	// independent, just a sanity check that the command works and the shape is
	// right.
	e.run("Metrics", func(e *e2eEnv) {
		type metricsResp struct {
			Mode string `json:"mode"`
		}
		for _, mode := range []string{"current", "series"} {
			args := []string{"model-api", "metrics", "--model", e2eModelAPI, "--mode", mode, "--output", "json"}
			if mode != "current" {
				args = append(args, "--since", "1h")
			}
			var resp metricsResp
			e.NoError(json.Unmarshal([]byte(e.mustCLI(args...)), &resp))
			e.Equal(strings.ToUpper(mode), resp.Mode)
		}
	})
}
