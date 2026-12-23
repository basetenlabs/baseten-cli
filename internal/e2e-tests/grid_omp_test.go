package e2etests

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestE2EGridOMP covers Oh My Pi (omp) set up by `grid setup`.
//
// It runs alongside the other tests, but its own subtests run one at a time:
// omp needs far more memory than Pi, and running six at once slows every
// harness on the smaller CI runners.
func TestE2EGridOMP(t *testing.T) {
	e := newE2E(t)
	e.requireHarnessBinary("omp")
	e.run("SwitchBasetenToAnthropic", gridDirection{gridBaseten, gridAnthropic}.ompSwitch)
	e.run("SwitchBasetenToOpenAI", gridDirection{gridBaseten, gridOpenAI}.ompSwitch)
	e.run("SwitchAnthropicToBaseten", gridDirection{gridAnthropic, gridBaseten}.ompSwitch)
	e.run("SwitchOpenAIToBaseten", gridDirection{gridOpenAI, gridBaseten}.ompSwitch)
	e.run("Request", ompRequest)
	e.run("ProfileTeams", ompProfileTeams)
}

// ompSwitch switches routes within one omp session.
func (d gridDirection) ompSwitch(e *e2eEnv) {
	h := newGridHarness(e, "omp", gridSetup{binary: e.requireHarnessBinary("omp")})
	// omp gives its credential helper 10 seconds, which creating a token can
	// outlast on a busy runner. Cache one first.
	e.mustCLI("grid", "token", "--harness", "omp")

	// The models setup put in models.yml, with the efforts it offers for each.
	raw, err := os.ReadFile(filepath.Join(h.configDir, "models.yml"))
	e.NoError(err)
	var config struct {
		Providers map[string]struct {
			Models []struct {
				ID       string `yaml:"id"`
				Thinking struct {
					Efforts []string `yaml:"efforts"`
				} `yaml:"thinking"`
			} `yaml:"models"`
		} `yaml:"providers"`
	}
	e.NoError(yaml.Unmarshal(raw, &config))
	var models []gridModel
	for _, model := range config.Providers["baseten-harness"].Models {
		// omp matches a bare model name loosely, across every provider it knows.
		models = append(models, gridModel{id: "baseten-harness/" + model.ID, route: model.ID, levels: gridLevels(model.Thinking.Efforts...)})
	}
	h.classify(models)

	gridSwitch{h: h, need: gridReasoning, turn: h.piTurn}.run(d)
}

// ompRequest checks what omp sends a route.
func ompRequest(e *e2eEnv) {
	f := newFakeGrid(e, nil)
	h := newGridHarness(e, "omp", gridSetup{binary: e.requireHarnessBinary("omp"), fake: f})
	h.checkRequest(f, "omp", false, "--print", "--offline", "--no-session", "--thinking", "high", "Reply with OK.")
}

// ompProfileTeams checks that each omp profile calls routes as the team it was
// set up with. Both teams have the same routes, so only the token shows which
// team a request was made as.
func ompProfileTeams(e *e2eEnv) {
	f := newFakeGrid(e, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		fakeGridChatStream(w, "e2e/primary", map[string]any{"role": "assistant", "content": "OK."}, "stop")
	})
	f.addTeam("team-research", "Research")
	// This sets up the default profile, as the default team.
	h := newGridHarness(e, "omp", gridSetup{binary: e.requireHarnessBinary("omp"), fake: f})
	setUp := func(profile, team string) {
		e.setenv("OMP_PROFILE", profile)
		e.mustCLI("grid", "setup", "--harness", "omp", "--team", team, "--yes")
		e.FileExists(filepath.Join(h.home, ".omp", "profiles", profile, "agent", "models.yml"))
	}
	setUp("work", "Research")
	setUp("personal", "E2E")

	// Each run inherits another profile's environment, as one started from
	// inside omp does. The credential helper must see the profile omp selected.
	for _, run := range []struct{ profile, inherited, team string }{
		{"work", "personal", "team-research"},
		{"personal", "work", "team-e2e"},
		{"default", "work", "team-e2e"},
	} {
		e.setenv("OMP_PROFILE", run.inherited)
		before := len(f.received())
		stdout, _ := h.run(e.T.TempDir(), "--profile", run.profile, "--print", "--offline", "--no-session", "Reply with OK.")
		e.Equal("OK.", strings.TrimSpace(stdout))
		requests := f.received()[before:]
		e.NotEmpty(requests, "omp profile %s made no request", run.profile)
		for _, r := range requests {
			e.True(strings.HasPrefix(r.credential(), fakeGridTokenPrefix(run.team)), "omp profile %s called %s with %q, not a token for %s", run.profile, r.Path, r.credential(), run.team)
		}
	}
}
