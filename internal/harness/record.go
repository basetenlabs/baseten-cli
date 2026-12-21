package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// recordFileName names the file of setup records, next to the CLI's auth.json.
const recordFileName = "harness.json"

// CredentialSourceSession marks a record whose setup installed the session's
// API key with --use-session-credential instead of creating a routes API key.
const CredentialSourceSession = "session"

// CredentialSourceHelper marks a setup that installed `baseten grid token`
// as the credential command instead of a key.
const CredentialSourceHelper = "helper"

// Record remembers the options of the last successful setup for one harness,
// so sync can replay them. Explicit route selections are stored as route names;
// an empty route follows the current default, never the default resolved at setup
// time. Profile and ManagementURL scope the record the same
// way saved routes API keys are scoped.
type Record struct {
	// Config is the settings file path setup wrote, which sync must match.
	Config           string    `json:"config"`
	Profile          string    `json:"profile"`
	ManagementURL    string    `json:"management_url"`
	TeamID           string    `json:"team_id"`
	KeyName          string    `json:"key_name,omitempty"`
	CredentialSource string    `json:"credential_source,omitempty"`
	Route            RouteName `json:"route,omitempty"`
	BackgroundRoute  RouteName `json:"background_route,omitempty"`
	SubagentRoute    RouteName `json:"subagent_route,omitempty"`
	FallbackRoute    RouteName `json:"fallback_route,omitempty"`
	// CodexRestartPending records that the codex app-server daemon still needs
	// a restart, because the last one was declined or failed. Retried on the
	// next sync.
	CodexRestartPending       bool `json:"codex_restart_pending,omitempty"`
	NoClaudeServedModel       bool `json:"no_claude_served_model,omitempty"`
	NoPiServedModel           bool `json:"no_pi_served_model,omitempty"`
	NoOpenCodeServedModel     bool `json:"no_opencode_served_model,omitempty"`
	GitContext                bool `json:"git_context,omitempty"`
	ClaudeExtendedPromptCache bool `json:"claude_extended_prompt_cache,omitempty"`
	// KeepChatGPTLogin leaves Codex signed in to ChatGPT and its ChatGPT login enabled.
	KeepChatGPTLogin bool `json:"keep_chatgpt_login,omitempty"`
}

// RecordFile is the on-disk harness.json structure. Unrecognized keys are
// ignored on read and dropped on the next write, like auth.json.
type RecordFile struct {
	Version   int               `json:"version"`
	Harnesses map[string]Record `json:"harnesses"`
}

// RecordKey scopes omp to its agent directory. The same profile can use
// models.yml or models.yaml, and --config-dir can select it without OMP_PROFILE.
func RecordKey(name, config string) string {
	if name != OMP {
		return name
	}
	dir := filepath.Dir(config)
	if runtime.GOOS == "windows" {
		dir = strings.ToLower(dir)
	}
	return OMP + ":" + dir
}

// SameConfig compares files except for omp, where either YAML extension
// identifies the same profile in a given agent directory.
func SameConfig(name, a, b string) bool {
	if name == OMP {
		return RecordKey(name, a) == RecordKey(name, b)
	}
	return SamePath(a, b)
}

// RecordsFor returns all configured profiles of a harness in a stable order.
func (f RecordFile) RecordsFor(name string) []Record {
	var records []Record
	for key, record := range f.Harnesses {
		if key == RecordKey(name, record.Config) {
			records = append(records, record)
		}
	}
	slices.SortFunc(records, func(a, b Record) int { return strings.Compare(a.Config, b.Config) })
	return records
}

// LoadRecords reads the setup records in dir. A missing file is an empty
// record file.
func LoadRecords(dir string) (RecordFile, error) {
	file := RecordFile{Version: 1, Harnesses: map[string]Record{}}
	data, err := os.ReadFile(filepath.Join(dir, recordFileName))
	if errors.Is(err, os.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return RecordFile{}, fmt.Errorf("reading harness records: %w", err)
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return RecordFile{}, fmt.Errorf("parsing harness records: %w", err)
	}
	if file.Harnesses == nil {
		file.Harnesses = map[string]Record{}
	}
	// The claude harness was recorded as claude-code before Claude Desktop joined it.
	if record, ok := file.Harnesses[ClaudeCode]; ok {
		if _, ok := file.Harnesses[Claude]; !ok {
			file.Harnesses[Claude] = record
		}
		delete(file.Harnesses, ClaudeCode)
	}
	// Earlier omp setups had one entry for the whole machine.
	if record, ok := file.Harnesses[OMP]; ok {
		key := RecordKey(OMP, record.Config)
		if _, exists := file.Harnesses[key]; !exists {
			file.Harnesses[key] = record
		}
		delete(file.Harnesses, OMP)
	}
	return file, nil
}

// SaveRecords writes the setup records to dir, replacing the file.
func SaveRecords(dir string, file RecordFile) error {
	file.Version = 1
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling harness records: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config directory: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, recordFileName), data, 0o600)
}
