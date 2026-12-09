package cmd_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/basetenlabs/baseten-cli/internal/cmd"
)

// modelPushFakeS3 satisfies transfermanager.S3APIClient via embedding; only
// PutObject is implemented, so any other method call (multipart, etc.) panics.
type modelPushFakeS3 struct {
	transfermanager.S3APIClient
	// mu guards bucket, key, body.
	mu     sync.Mutex
	bucket string
	key    string
	body   []byte
}

func (f *modelPushFakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	body, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bucket = aws.ToString(in.Bucket)
	f.key = aws.ToString(in.Key)
	f.body = body
	return &s3.PutObjectOutput{}, nil
}

// modelPushHarness wires the CommandHarness with the shared MockManagementAPI
// and a fake S3 client (captured upload body).
type modelPushHarness struct {
	*CommandHarness
	API *MockManagementAPI
	S3  *modelPushFakeS3
}

func newModelPushHarness(t *testing.T) *modelPushHarness {
	h := &modelPushHarness{
		CommandHarness: NewCommandHarness(t),
		S3:             &modelPushFakeS3{},
	}
	h.API = h.MockManagementAPI()
	h.API.SetRoute("GET", "/v1/models", 200, map[string]any{"models": []any{}})
	h.API.SetRoute("POST", "/v1/prepare_model_upload", 200, map[string]any{
		"creds": map[string]any{
			"aws_access_key_id":     "AKIA-TEST",
			"aws_secret_access_key": "secret",
			"aws_session_token":     "token",
		},
		"s3_bucket": "baseten-uploads",
		"s3_key":    "uploads/test-key.tar",
		"s3_region": "us-west-2",
	})
	defaultCreated := map[string]any{
		"model": map[string]any{
			"id":                 "model-123",
			"name":               "test-model",
			"created_at":         "2026-01-01T00:00:00Z",
			"deployments_count":  1,
			"instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id":             "deploy-456",
			"model_id":       "model-123",
			"name":           "v1",
			"created":        "2026-01-01T00:00:00Z",
			"updated":        "2026-01-01T00:00:00Z",
			"is_development": false,
			"status":         "BUILDING",
		},
	}
	h.API.SetRoute("POST", "/v1/models", 200, defaultCreated)
	h.API.SetRoute("POST", "/v1/models/model-123/deployments", 200, defaultCreated)

	h.Context = cmd.WithS3APIClientFactory(h.Context, func(aws.Config) transfermanager.S3APIClient {
		return h.S3
	})
	return h
}

// WriteModelDir creates a minimal Truss directory: config.yaml + model.py.
// configYAML is written verbatim.
func (h *modelPushHarness) WriteModelDir(configYAML string) string {
	h.T.Helper()
	dir := h.T.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configYAML), 0o644); err != nil {
		h.T.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model.py"), []byte("class Model:\n    pass\n"), 0o644); err != nil {
		h.T.Fatal(err)
	}
	return dir
}

// UntarUploaded reads the captured S3 body as a tar stream and returns a
// map of archive-path -> file contents.
func (h *modelPushHarness) UntarUploaded() map[string]string {
	h.T.Helper()
	tr := tar.NewReader(bytes.NewReader(h.S3.body))
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			h.T.Fatalf("tar.Next: %v", err)
		}
		buf, err := io.ReadAll(tr)
		if err != nil {
			h.T.Fatalf("read entry %s: %v", hdr.Name, err)
		}
		out[hdr.Name] = string(buf)
	}
}

const modelPushMinimalConfig = "model_name: test-model\n"

// Dry-run path: prepare is called with dry_run=true, no S3 upload happens,
// no model is created.
func Test_Model_Push_DryRun(t *testing.T) {
	h := newModelPushHarness(t)
	h.API.SetRoute("POST", "/v1/prepare_model_upload", 200, map[string]any{
		// dry-run response: creds/bucket/key are null per the REST contract.
		"creds": nil, "s3_bucket": nil, "s3_key": nil,
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--dry-run"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	body := prep.BodyJSON(h.T)
	h.Require.Equal(true, body["dry_run"])
	h.Require.Equal("test-model", body["name"])

	h.Require.Nil(h.S3.body, "no S3 upload on dry run")
	h.Require.Nil(h.API.FindCall("POST", "/v1/models"))
	h.Require.Contains(h.Stderr.String(), "Dry run successful")
}

// New-model happy path: routes through POST /v1/models, S3 receives the tar
// archive, deployment payload reflects user-env client version.
func Test_Model_Push_NewModel(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)

	h.Require.NoError(h.Execute("model", "push", "--dir", dir))

	// Prepare uses Name (new), not ModelId (existing).
	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	prepBody := prep.BodyJSON(h.T)
	h.Require.Equal("test-model", prepBody["name"])
	h.Require.NotContains(prepBody, "model_id")
	dep, _ := prepBody["deployment"].(map[string]any)
	h.Require.NotNil(dep)
	h.Require.NotContains(dep, "user_env")

	// S3 received the uncompressed tar with both source files.
	h.Require.Equal("baseten-uploads", h.S3.bucket)
	h.Require.Equal("uploads/test-key.tar", h.S3.key)
	entries := h.UntarUploaded()
	h.Require.Equal(modelPushMinimalConfig, entries["config.yaml"])
	h.Require.Contains(entries, "model.py")

	// Create-model call references the same s3_key.
	create := h.API.FindCall("POST", "/v1/models")
	h.Require.NotNil(create)
	src, _ := create.BodyJSON(h.T)["source"].(map[string]any)
	h.Require.NotNil(src)
	h.Require.Equal("uploads/test-key.tar", src["s3_key"])
	h.Require.Equal("test-model", src["name"])

	// No existing-model route hit.
	h.Require.Nil(h.API.FindCall("POST", "/v1/models/model-123/deployments"))

	// The predict hint targets the deployment just pushed, not production.
	h.Require.Contains(h.Stdout.String(), "baseten model predict --model-id model-123 --deployment-id deploy-456")
}

// Existing model: GetModels finds a match, push routes through
// POST /v1/models/{id}/deployments and skips POST /v1/models.
func Test_Model_Push_ExistingModel(t *testing.T) {
	h := newModelPushHarness(t)
	h.API.SetRoute("GET", "/v1/models", 200, map[string]any{
		"models": []any{
			map[string]any{
				"id": "model-123", "name": "test-model",
				"created_at":        "2026-01-01T00:00:00Z",
				"deployments_count": 1, "instance_type_name": "1x2",
			},
		},
	})
	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	body := prep.BodyJSON(h.T)
	h.Require.Equal("model-123", body["model_id"])
	h.Require.NotContains(body, "name")

	h.Require.NotNil(h.API.FindCall("POST", "/v1/models/model-123/deployments"))
	h.Require.Nil(h.API.FindCall("POST", "/v1/models"))
}

// --team <id>: resolves through GET /v1/teams, sets prepareReq.team_id, and
// routes create through POST /v1/teams/{team_id}/models.
func Test_Model_Push_TeamByID(t *testing.T) {
	h := newModelPushHarness(t)
	h.API.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{
			map[string]any{"id": "team-abc", "name": "ml"},
			map[string]any{"id": "team-xyz", "name": "infra"},
		},
	})
	h.API.SetRoute("GET", "/v1/teams/team-abc/models", 200, map[string]any{"models": []any{}})
	h.API.SetRoute("POST", "/v1/teams/team-abc/models", 200, map[string]any{
		"model": map[string]any{
			"id": "model-123", "name": "test-model",
			"created_at":        "2026-01-01T00:00:00Z",
			"deployments_count": 1, "instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id": "deploy-456", "model_id": "model-123", "name": "v1",
			"created": "2026-01-01T00:00:00Z", "updated": "2026-01-01T00:00:00Z",
			"is_development": false, "status": "BUILDING",
		},
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--team", "team-abc"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	h.Require.Equal("team-abc", prep.BodyJSON(h.T)["team_id"])

	h.Require.NotNil(h.API.FindCall("POST", "/v1/teams/team-abc/models"))
	h.Require.Nil(h.API.FindCall("POST", "/v1/models"))
}

// --team <name>: ResolveTeam matches by Name, routing uses the resolved ID.
func Test_Model_Push_TeamByName(t *testing.T) {
	h := newModelPushHarness(t)
	h.API.SetRoute("GET", "/v1/teams", 200, map[string]any{
		"teams": []any{
			map[string]any{"id": "team-abc", "name": "ml"},
			map[string]any{"id": "team-xyz", "name": "infra"},
		},
	})
	h.API.SetRoute("GET", "/v1/teams/team-abc/models", 200, map[string]any{"models": []any{}})
	h.API.SetRoute("POST", "/v1/teams/team-abc/models", 200, map[string]any{
		"model": map[string]any{
			"id": "model-123", "name": "test-model",
			"created_at":        "2026-01-01T00:00:00Z",
			"deployments_count": 1, "instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id": "deploy-456", "model_id": "model-123", "name": "v1",
			"created": "2026-01-01T00:00:00Z", "updated": "2026-01-01T00:00:00Z",
			"is_development": false, "status": "BUILDING",
		},
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--team", "ml"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	h.Require.Equal("team-abc", prep.BodyJSON(h.T)["team_id"])

	h.Require.NotNil(h.API.FindCall("POST", "/v1/teams/team-abc/models"))
	h.Require.Nil(h.API.FindCall("POST", "/v1/models"))
}

// Verifies the asymmetry: --override-name and --no-build-cache mutate the API
// `config` payload but NOT the archived config.yaml bytes. Also verifies
// external_package_dirs are bundled under the configured directory and
// stripped from the config the server builds from, while raw_config keeps
// the original on-disk bytes verbatim.
func Test_Model_Push_OverridesAndExternalPackages(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir("model_name: original\nexternal_package_dirs:\n  - extras\n")

	extras := filepath.Join(dir, "extras")
	h.Require.NoError(os.Mkdir(extras, 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(extras, "util.py"), []byte("X = 1\n"), 0o644))

	h.Require.NoError(h.Execute("model", "push", "--dir", dir,
		"--override-name", "renamed", "--no-build-cache"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	body := prep.BodyJSON(h.T)
	h.Require.Equal("renamed", body["name"])
	dep := body["deployment"].(map[string]any)
	cfg := dep["config"].(map[string]any)
	h.Require.Equal("renamed", cfg["model_name"])
	build := cfg["build"].(map[string]any)
	h.Require.Equal(true, build["no_cache"])
	// external_package_dirs is stripped from the parsed config: the server's
	// truss validation would reject the now-nonexistent relative paths.
	h.Require.NotContains(cfg, "external_package_dirs")
	// raw_config is the on-disk bytes, NOT the mutated map.
	h.Require.Equal("model_name: original\nexternal_package_dirs:\n  - extras\n", dep["raw_config"])

	entries := h.UntarUploaded()
	// Archived config.yaml (what the build reads) has external_package_dirs
	// stripped; the override-name rename only lands on the API-level config.
	h.Require.Equal("model_name: original\n", entries["config.yaml"])
	// External package dir contents bundled under the default "packages/".
	h.Require.Equal("X = 1\n", entries["packages/util.py"])
}

// .truss_ignore at the truss root is parsed as gitignore-style patterns
// and replaces (not merges with) the SDK's bundled defaults, matching the
// Python Truss behavior.
func Test_Model_Push_TrussIgnore(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)

	// User-supplied .truss_ignore with a mix of patterns.
	trussIgnore := "secret.txt\ndata/*.csv\n*.log\n"
	h.Require.NoError(os.WriteFile(filepath.Join(dir, ".truss_ignore"), []byte(trussIgnore), 0o644))

	// Files that the user's patterns should drop.
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("nope"), 0o644))
	h.Require.NoError(os.MkdirAll(filepath.Join(dir, "data"), 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "data", "rows.csv"), []byte("nope"), 0o644))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "app.log"), []byte("nope"), 0o644))
	// Files the user's patterns do NOT mention. With the SDK defaults
	// replaced, these would normally be ignored by defaults but should
	// now ship, matching Python's replace-not-merge semantics.
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "model.pyc"), []byte("kept"), 0o644))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("kept"), 0o644))
	// Plain file that should always ship.
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("kept"), 0o644))

	h.Require.NoError(h.Execute("model", "push", "--dir", dir))

	entries := h.UntarUploaded()
	h.Require.NotContains(entries, "secret.txt")
	h.Require.NotContains(entries, "data/rows.csv")
	h.Require.NotContains(entries, "app.log")
	h.Require.Equal("kept", entries["model.pyc"])
	h.Require.Equal("kept", entries[".DS_Store"])
	h.Require.Equal("kept", entries["keep.txt"])
}

// Without a .truss_ignore present, the SDK's bundled default patterns apply,
// covering both basename (e.g., __pycache__, *.pyc) and path-anchored
// (e.g., docs/_build/, share/python-wheels/) cases.
func Test_Model_Push_DefaultIgnore(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)

	h.Require.NoError(os.WriteFile(filepath.Join(dir, "model.pyc"), []byte("junk"), 0o644))
	h.Require.NoError(os.MkdirAll(filepath.Join(dir, "__pycache__"), 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "__pycache__", "x.pyc"), []byte("junk"), 0o644))
	h.Require.NoError(os.MkdirAll(filepath.Join(dir, "docs", "_build"), 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "docs", "_build", "out.html"), []byte("junk"), 0o644))
	h.Require.NoError(os.MkdirAll(filepath.Join(dir, "share", "python-wheels"), 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "share", "python-wheels", "x.whl"), []byte("junk"), 0o644))
	// Top-level _build/ must NOT be matched by the docs/_build/ anchored pattern.
	h.Require.NoError(os.MkdirAll(filepath.Join(dir, "_build"), 0o755))
	h.Require.NoError(os.WriteFile(filepath.Join(dir, "_build", "keep.txt"), []byte("kept"), 0o644))

	h.Require.NoError(h.Execute("model", "push", "--dir", dir))

	entries := h.UntarUploaded()
	h.Require.NotContains(entries, "model.pyc")
	h.Require.NotContains(entries, "__pycache__/x.pyc")
	h.Require.NotContains(entries, "docs/_build/out.html")
	h.Require.NotContains(entries, "share/python-wheels/x.whl")
	h.Require.Equal("kept", entries["_build/keep.txt"])
}

// --file uploads the config alone as config.yaml, whatever the file is named,
// and none of its neighbors.
func Test_Model_Push_File(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	file := filepath.Join(dir, "other.yaml")
	h.Require.NoError(os.WriteFile(file, []byte("# config only\nmodel_name: test-model\n"), 0o644))

	h.Require.NoError(h.Execute("model", "push", "--file", file))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	body := prep.BodyJSON(h.T)
	h.Require.Equal("test-model", body["name"])
	h.Require.Equal("# config only\nmodel_name: test-model\n", body["deployment"].(map[string]any)["raw_config"])

	entries := h.UntarUploaded()
	h.Require.Equal(map[string]string{"config.yaml": "# config only\nmodel_name: test-model\n"}, entries)
}

// --file - reads the config from stdin.
func Test_Model_Push_FileStdin(t *testing.T) {
	h := newModelPushHarness(t)
	h.Stdin.WriteString(modelPushMinimalConfig)

	h.Require.NoError(h.Execute("model", "push", "--file", "-"))

	entries := h.UntarUploaded()
	h.Require.Equal(map[string]string{"config.yaml": modelPushMinimalConfig}, entries)
}

// Combined flag-validation coverage. Each subtest is a single Execute, no
// HTTP/S3 traffic expected for the failure cases.
func Test_Model_Push_Validation(t *testing.T) {
	t.Run("missing_config_file", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := t.TempDir()
		err := h.Execute("model", "push", "--dir", dir)
		h.Require.ErrorContains(err, "config.yaml not found")
		h.Require.ErrorContains(err, "--dir")
	})

	t.Run("file_with_dir", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--file", filepath.Join(dir, "config.yaml"))
		h.Require.ErrorContains(err, "--file cannot be combined with --dir")
	})

	t.Run("file_with_watch", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--file", filepath.Join(dir, "config.yaml"), "--watch")
		h.Require.ErrorContains(err, "--file cannot be combined with --watch")
	})

	t.Run("file_with_external_package_dirs", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir("model_name: test-model\nexternal_package_dirs:\n  - extras\n")
		err := h.Execute("model", "push", "--file", filepath.Join(dir, "config.yaml"))
		h.Require.ErrorContains(err, "external_package_dirs is not supported with --file")
	})

	t.Run("file_empty", func(t *testing.T) {
		h := newModelPushHarness(t)
		err := h.Execute("model", "push", "--file", "-", "--override-name", "test-model")
		h.Require.ErrorContains(err, "stdin is empty")
	})

	t.Run("missing_model_name", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir("build: {}\n")
		err := h.Execute("model", "push", "--dir", dir)
		h.Require.ErrorContains(err, "model_name is required")
	})

	t.Run("labels_invalid_json", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--labels", "not-json")
		h.Require.ErrorContains(err, "--labels")
	})

	t.Run("labels_not_object", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--labels", `[1,2]`)
		h.Require.ErrorContains(err, "JSON object")
	})

	t.Run("deploy_timeout_out_of_range", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--deploy-timeout", "5m")
		h.Require.ErrorContains(err, "--deploy-timeout")
	})

	t.Run("disable_archive_download_on_existing", func(t *testing.T) {
		h := newModelPushHarness(t)
		h.API.SetRoute("GET", "/v1/models", 200, map[string]any{
			"models": []any{
				map[string]any{
					"id": "model-123", "name": "test-model",
					"created_at":        "2026-01-01T00:00:00Z",
					"deployments_count": 1, "instance_type_name": "1x2",
				},
			},
		})
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--disable-archive-download")
		h.Require.ErrorContains(err, "--disable-archive-download")
	})

	t.Run("labels_and_timeout_success", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		h.Require.NoError(h.Execute("model", "push", "--dir", dir,
			"--labels", `{"team":"ml","priority":1}`,
			"--deploy-timeout", "30m",
			"--region", "us-west-2",
		))
		prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
		h.Require.NotNil(prep)
		dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
		h.Require.Equal(map[string]any{"team": "ml", "priority": float64(1)}, dep["labels"])
		h.Require.Equal(float64(30), dep["deploy_timeout_minutes"])
		h.Require.Equal("us-west-2", dep["region"])
	})

	t.Run("deactivated_success", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--deactivated"))
		prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
		h.Require.NotNil(prep)
		dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
		h.Require.Equal(true, dep["deactivated"])

		commit := h.API.FindCall("POST", "/v1/models")
		h.Require.NotNil(commit)
		source := commit.BodyJSON(h.T)["source"].(map[string]any)
		commitDep := source["deployment"].(map[string]any)
		h.Require.Equal(true, commitDep["deactivated"])
	})

	for _, tc := range []struct {
		name string
		flag []string
	}{
		{"deactivated_with_develop", []string{"--develop"}},
		{"deactivated_with_watch", []string{"--watch"}},
		{"deactivated_with_environment", []string{"--environment", "staging"}},
		{"deactivated_with_wait", []string{"--wait"}},
		{"deactivated_with_tail", []string{"--tail"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newModelPushHarness(t)
			dir := h.WriteModelDir(modelPushMinimalConfig)
			args := append([]string{"model", "push", "--dir", dir, "--deactivated"}, tc.flag...)
			err := h.Execute(args...)
			h.Require.ErrorContains(err, "--deactivated")
		})
	}
}

// deploymentResponse builds a JSON payload matching managementapi.Deployment
// for the test model+deployment IDs the harness creates by default.
func deploymentResponse(status string) map[string]any {
	return map[string]any{
		"id":                   "deploy-456",
		"model_id":             "model-123",
		"name":                 "v1",
		"status":               status,
		"created_at":           "2026-01-01T00:00:00Z",
		"active_replica_count": 0,
		"autoscaling_settings": map[string]any{},
		"is_development":       false,
		"is_production":        false,
	}
}

// stubModelPushTimeAndSleep pins ctx.Now and makes ctx.Sleep an instant
// no-op so polling loops finish in the test goroutine.
func stubModelPushTimeAndSleep(h *modelPushHarness) {
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, _ time.Duration) error { return nil })
	fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h.Context = cmd.WithNow(h.Context, func() time.Time { return fixed })
}

// --wait polls deployment status, logs transitions to stderr, finishes
// cleanly when status reaches ACTIVE, and the JSON result reflects the
// final status.
func Test_Model_Push_WaitSuccess(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	statuses := []string{"BUILDING", "BUILDING", "ACTIVE"}
	idx := 0
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456", func(w http.ResponseWriter, _ *http.Request) {
		s := statuses[idx]
		if idx < len(statuses)-1 {
			idx++
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(deploymentResponse(s))
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--wait", "--output", "json"))

	h.Require.Contains(h.Stderr.String(), "Status: BUILDING")
	h.Require.Contains(h.Stderr.String(), "Status: ACTIVE")
	// Summary up front, settled verdict at the end, both on stderr in JSON mode.
	h.Require.Contains(h.Stderr.String(), "was successfully pushed")
	h.Require.Contains(h.Stderr.String(), "is deployed and active")

	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("ACTIVE", dep["status"])
}

// --wait exits non-zero on a terminal-failure status, and the JSON result
// still emits with the failure status in deployment.status.
func Test_Model_Push_WaitFailure(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	statuses := []string{"BUILDING", "BUILD_FAILED"}
	idx := 0
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456", func(w http.ResponseWriter, _ *http.Request) {
		s := statuses[idx]
		if idx < len(statuses)-1 {
			idx++
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(deploymentResponse(s))
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--wait", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "failed deployment status: BUILD_FAILED")
	h.Require.NotZero(h.ExitCode)
	h.Require.Contains(h.Stderr.String(), "did not become active (status: BUILD_FAILED)")

	// The result carries the failed status, so it stands as the only document
	// on stdout: no error envelope follows it.
	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("BUILD_FAILED", dep["status"])
	h.Require.NotContains(result, "error")
}

// When the server reports why a deployment failed, --wait surfaces the reason
// in both the error and the settled verdict, and the JSON result carries it.
func Test_Model_Push_WaitFailureReason(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456", func(w http.ResponseWriter, _ *http.Request) {
		resp := deploymentResponse("DEPLOY_FAILED")
		resp["failure_reason"] = "hf://org/repo@main: No files found to mirror"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--wait", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(err.Error(),
		"failed deployment status: DEPLOY_FAILED (reason: hf://org/repo@main: No files found to mirror)")
	h.Require.Contains(h.Stderr.String(),
		"did not become active (status: DEPLOY_FAILED, reason: hf://org/repo@main: No files found to mirror)")

	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("hf://org/repo@main: No files found to mirror", dep["failure_reason"])
}

// A development push replaces the dev deployment in place, and the server
// reports FAILED while the old service is gone, so --wait keeps polling
// through it and settles on the ACTIVE that follows.
func Test_Model_Push_WaitDevelopmentToleratesTransientFailed(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	h.API.SetRoute("POST", "/v1/models", 200, map[string]any{
		"model": map[string]any{
			"id":                 "model-123",
			"name":               "test-model",
			"created_at":         "2026-01-01T00:00:00Z",
			"deployments_count":  1,
			"instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id":             "deploy-456",
			"model_id":       "model-123",
			"name":           "v1",
			"created":        "2026-01-01T00:00:00Z",
			"updated":        "2026-01-01T00:00:00Z",
			"is_development": true,
			"status":         "LOADING_MODEL",
		},
	})
	statuses := []string{"LOADING_MODEL", "FAILED", "FAILED", "ACTIVE"}
	idx := 0
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456", func(w http.ResponseWriter, _ *http.Request) {
		dep := deploymentResponse(statuses[idx])
		dep["is_development"] = true
		if idx < len(statuses)-1 {
			idx++
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dep)
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--develop", "--wait", "--output", "json"))
	h.Require.Contains(h.Stderr.String(), "is deployed and active")

	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("ACTIVE", dep["status"])
}

// The development grace period is bounded: a FAILED that outlasts it settles
// as a failed deploy rather than polling forever.
func Test_Model_Push_WaitDevelopmentFailedOutlastsGrace(t *testing.T) {
	h := newModelPushHarness(t)
	// Sleeping advances the clock, so the grace period actually elapses.
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h.Context = cmd.WithSleep(h.Context, func(_ context.Context, d time.Duration) error {
		now = now.Add(d)
		return nil
	})
	h.Context = cmd.WithNow(h.Context, func() time.Time { return now })
	h.API.SetRoute("POST", "/v1/models", 200, map[string]any{
		"model": map[string]any{
			"id":                 "model-123",
			"name":               "test-model",
			"created_at":         "2026-01-01T00:00:00Z",
			"deployments_count":  1,
			"instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id":             "deploy-456",
			"model_id":       "model-123",
			"name":           "v1",
			"created":        "2026-01-01T00:00:00Z",
			"updated":        "2026-01-01T00:00:00Z",
			"is_development": true,
			"status":         "LOADING_MODEL",
		},
	})
	dep := deploymentResponse("FAILED")
	dep["is_development"] = true
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456", 200, dep)

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--develop", "--wait", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "failed deployment status: FAILED")
}

// The grace period is specific to the development deployment a push replaces:
// on any other deployment the first FAILED settles immediately.
func Test_Model_Push_WaitFailedNotToleratedOutsideDevelopment(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	gets := 0
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456", func(w http.ResponseWriter, _ *http.Request) {
		gets++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(deploymentResponse("FAILED"))
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--wait", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "failed deployment status: FAILED")
	// Time is pinned here, so a grace period would poll forever; one read
	// proves FAILED was terminal on sight.
	h.Require.Equal(1, gets)
}

// --tail without --wait stops only on terminal-failure statuses; logs go
// to stderr as text regardless of --output, and the JSON result reflects
// the final fetched status.
func Test_Model_Push_TailFailure(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456/logs", 200, map[string]any{
		"logs": []any{
			map[string]any{"timestamp": "1", "message": "build started", "replica": nil},
		},
	})
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456", 200, deploymentResponse("BUILD_FAILED"))

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--tail", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "failed deployment status: BUILD_FAILED")
	h.Require.Contains(h.Stderr.String(), "build started")
	// The settled verdict belongs to --wait; a bare --tail only gets the error.
	h.Require.NotContains(h.Stderr.String(), "did not become active")

	// JSON result is on stdout regardless of --tail.
	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("BUILD_FAILED", dep["status"])
}

// --tail --wait stops on ACTIVE (success), exits zero, and the JSON
// result reflects the final ACTIVE status.
func Test_Model_Push_TailWaitSuccess(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456/logs", 200, map[string]any{
		"logs": []any{
			map[string]any{"timestamp": "1", "message": "almost ready", "replica": nil},
		},
	})
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456", 200, deploymentResponse("ACTIVE"))

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--tail", "--wait", "--output", "json"))
	h.Require.Contains(h.Stderr.String(), "almost ready")

	var result map[string]any
	h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
	dep, _ := result["deployment"].(map[string]any)
	h.Require.Equal("ACTIVE", dep["status"])
}

// --tail tolerates 404s from the logs API during the warmup window
// (brand-new deployments may 404 for a few seconds after creation), then
// proceeds normally once the first response succeeds.
func Test_Model_Push_TailWarmup404(t *testing.T) {
	h := newModelPushHarness(t)
	stubModelPushTimeAndSleep(h)

	logsCall := 0
	h.API.SetRouteFunc("GET", "/v1/models/model-123/deployments/deploy-456/logs", func(w http.ResponseWriter, _ *http.Request) {
		logsCall++
		w.Header().Set("Content-Type", "application/json")
		if logsCall <= 2 {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"logs": []any{
				map[string]any{"timestamp": "1", "message": "online", "replica": nil},
			},
		})
	})
	h.API.SetRoute("GET", "/v1/models/model-123/deployments/deploy-456", 200, deploymentResponse("BUILD_FAILED"))

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--tail")
	h.Require.Error(err)
	h.Require.Contains(err.Error(), "failed deployment status: BUILD_FAILED")
	h.Require.Contains(h.Stderr.String(), "online")
	h.Require.GreaterOrEqual(logsCall, 3, "two 404s plus one success")
}

// addPushWatchRoutes points the inference base at the mock and registers the
// patch-loop routes against the deployment the push harness creates.
func addPushWatchRoutes(h *modelPushHarness) {
	h.T.Setenv("BASETEN_INFERENCE_BASE_URL_OVERRIDE", h.API.URL)
	h.API.SetRoute("GET", watchDepPath, 200, deploymentResponse("ACTIVE"))
	h.API.SetRoute("GET", watchStatePath, 200, map[string]any{
		"running_patch_point": map[string]any{
			"config": "", "content_hashes": map[string]any{}, "hash": "h0",
		},
	})
	h.API.SetRoute("POST", watchStagePath, 200, map[string]any{
		"patch_point": map[string]any{
			"config": "", "content_hashes": map[string]any{}, "hash": "h1",
		},
	})
	h.API.SetRoute("POST", watchSyncPath, 200, map[string]any{})
}

// --develop (without --watch) sets is_development on the deployment payload and
// otherwise pushes normally.
func Test_Model_Push_Develop_SetsIsDevelopment(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--develop"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
	h.Require.Equal(true, dep["is_development"])
}

// Both environment behaviors are opt-in, so a plain environment push sends them
// off rather than leaving the server to apply its own defaults.
func Test_Model_Push_EnvironmentFlagsDefaultOff(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--environment", "staging"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
	h.Require.Equal(false, dep["preserve_env_instance_type"])
	h.Require.Equal(false, dep["create_environment_if_missing"])
	for _, field := range []string{
		"instance_type_id", "autoscaling_settings", "request_backpressure_settings",
		"autoscaling_schedule_settings", "promotion_settings_override",
	} {
		h.Require.NotContains(dep, field)
	}
}

func Test_Model_Push_SettingsWithEnvironment(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--environment", "staging",
		"--instance-type", "A10Gx4x16", "--min-replica", "2", "--request-backpressure-policy", "reject-on-full",
		"--autoscaling-schedule-update-json", `{"delete_schedules":["s-1"]}`,
		"--override-rolling-deploy", "true", "--override-max-surge-percent", "10"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
	h.Require.Equal("staging", dep["environment_name"])
	h.Require.Equal("A10Gx4x16", dep["instance_type_id"])
	h.Require.Equal(map[string]any{"min_replica": float64(2)}, dep["autoscaling_settings"])
	h.Require.Equal(map[string]any{"policy": "REJECT_ON_FULL"}, dep["request_backpressure_settings"])
	h.Require.Equal(map[string]any{"delete_schedules": []any{"s-1"}}, dep["autoscaling_schedule_settings"])
	h.Require.Equal(map[string]any{
		"rolling_deploy":        true,
		"rolling_deploy_config": map[string]any{"max_surge_percent": float64(10)},
	}, dep["promotion_settings_override"])
}

// The API rejects every push-time setting without environment_name ("Setting
// `autoscaling_settings` requires `environment_name`."), so the push fails as a
// usage error naming the flags before anything is sent.
func Test_Model_Push_SettingsWithoutEnvironmentIsUsageError(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"help_example":         {[]string{"--min-replica", "1", "--max-replica", "2"}, "--min-replica, --max-replica can only be used with --environment"},
		"min_replica_zero":     {[]string{"--min-replica", "0"}, "--min-replica can only be used with --environment"},
		"instance_type":        {[]string{"--instance-type", "A10Gx4x16"}, "--instance-type can only be used with --environment"},
		"request_backpressure": {[]string{"--request-backpressure-policy", "null"}, "--request-backpressure-policy can only be used with --environment"},
		"autoscaling_schedule": {[]string{"--autoscaling-schedule-update-json", `{"delete_schedules":["s-1"]}`}, "--autoscaling-schedule-update-json can only be used with --environment"},
		"promotion_override":   {[]string{"--override-rolling-deploy", "true"}, "--override-rolling-deploy can only be used with --environment"},
		"develop":              {[]string{"--develop", "--max-replica", "2"}, "--max-replica can only be used with --environment"},
		"deactivated":          {[]string{"--deactivated", "--min-replica", "1"}, "--min-replica can only be used with --environment"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newModelPushHarness(t)
			dir := h.WriteModelDir(modelPushMinimalConfig)
			err := h.Execute(append([]string{"model", "push", "--dir", dir}, tc.args...)...)
			h.Require.ErrorContains(err, tc.want)
			h.Require.Nil(h.API.FindCall("POST", "/v1/prepare_model_upload"))
		})
	}
}

func Test_Model_Push_InstanceTypeWithPreserveIsUsageError(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--environment", "staging",
		"--instance-type", "A10Gx4x16", "--preserve-env-instance-type")
	h.Require.ErrorContains(err, "--instance-type cannot be combined with --preserve-env-instance-type")
	h.Require.Nil(h.API.FindCall("POST", "/v1/prepare_model_upload"))
}

func Test_Model_Push_AutoscalingScheduleUpdateRejectsEmptyObject(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--environment", "staging",
		"--autoscaling-schedule-update-json", `{}`)
	h.Require.ErrorContains(err, "set at least one of schedules, delete_schedules, or timezone")
	h.Require.Nil(h.API.FindCall("POST", "/v1/prepare_model_upload"))
}

func Test_Model_Push_EnvironmentFlagsOptIn(t *testing.T) {
	h := newModelPushHarness(t)
	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--environment", "staging",
		"--preserve-env-instance-type", "--create-environment-if-missing"))

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
	h.Require.Equal(true, dep["preserve_env_instance_type"])
	h.Require.Equal(true, dep["create_environment_if_missing"])
}

// A push into a region reports the per-region invoke URL, since the plain host
// resolves to the model's default workload plane rather than the pinned one.
func Test_Model_Push_Region(t *testing.T) {
	h := newModelPushHarness(t)
	h.API.SetRoute("POST", "/v1/models", 200, map[string]any{
		"model": map[string]any{
			"id": "model-123", "name": "test-model", "created_at": "2026-01-01T00:00:00Z",
			"deployments_count": 1, "instance_type_name": "1x2",
		},
		"deployment": map[string]any{
			"id": "deploy-456", "model_id": "model-123", "name": "v1",
			"created": "2026-01-01T00:00:00Z", "updated": "2026-01-01T00:00:00Z",
			"is_development": false, "status": "BUILDING",
			"region": map[string]any{"slug": "us", "display_name": "United States"},
		},
	})

	dir := h.WriteModelDir(modelPushMinimalConfig)
	h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--region", "us"))

	h.Require.Contains(h.Stdout.String(), "model-model-123-region-us.")
}

func Test_Model_Push_WatchValidation(t *testing.T) {
	t.Run("watch_and_environment", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--watch", "--environment", "production")
		h.Require.ErrorContains(err, "cannot be combined with --environment")
	})

	t.Run("watch_and_wait", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--watch", "--wait")
		h.Require.ErrorContains(err, "--watch cannot be combined with --wait")
	})

	t.Run("hot_reload_requires_watch", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		err := h.Execute("model", "push", "--dir", dir, "--watch-hot-reload")
		h.Require.ErrorContains(err, "require --watch")
	})
}

// push --watch with a development deployment that never becomes ready fails out
// of the watch loop, and because the loop errored no JSON result is written to
// stdout (the success document must not precede a failed watch).
func Test_Model_Push_Watch_ReadinessFailureNoJSON(t *testing.T) {
	h := newModelPushHarness(t)
	addPushWatchRoutes(h)
	h.API.SetRoute("GET", watchDepPath, 200, deploymentResponse("BUILD_FAILED"))

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--watch", "--output", "json")
	h.Require.Error(err)
	h.Require.Contains(h.Stderr.String(), "not ready")
	// A failed watch produces no push result, so the error envelope stands
	// alone on stdout.
	h.Require.Contains(decodeJSONErrorEnvelope(h.CommandHarness).Message, "not ready")

	prep := h.API.FindCall("POST", "/v1/prepare_model_upload")
	h.Require.NotNil(prep)
	dep := prep.BodyJSON(h.T)["deployment"].(map[string]any)
	h.Require.Equal(true, dep["is_development"])
}

// push --watch pushes a development deployment then enters the patch loop; a
// simulated Ctrl-C during the first sync ends it as an interrupt. The summary
// precedes the loop, so its links are on stdout even though the run was
// interrupted.
func Test_Model_Push_Watch_EntersLoopThenInterrupt(t *testing.T) {
	h := newModelPushHarness(t)
	addPushWatchRoutes(h)
	interruptWatchOnSync(h.CommandHarness, h.API)

	dir := h.WriteModelDir(modelPushMinimalConfig)
	err := h.Execute("model", "push", "--dir", dir, "--watch")
	h.Require.Error(err)
	h.Require.Equal(130, h.ExitCode)
	h.Require.NotNil(h.API.FindCall("POST", watchSyncPath))
	h.Require.Contains(h.Stdout.String(), "was successfully pushed")
}

// runGit runs git in dir with a fixed author, failing the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// initGitRepo commits everything in dir to a new git repository.
func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "first")
}

// pushedGitInfo returns the git_info sent with the push.
func (h *modelPushHarness) pushedGitInfo() map[string]any {
	h.T.Helper()
	dep := h.API.FindCall("POST", "/v1/prepare_model_upload").BodyJSON(h.T)["deployment"].(map[string]any)
	return dep["user_env"].(map[string]any)["git_info"].(map[string]any)
}

func Test_Model_Push_IncludeGitInfo(t *testing.T) {
	t.Run("on_a_tag", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		initGitRepo(t, dir)
		runGit(t, dir, "tag", "v1.4.0")

		h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--include-git-info"))

		gitInfo := h.pushedGitInfo()
		h.Require.Len(gitInfo["latest_commit_sha"], 40)
		h.Require.Equal("v1.4.0", gitInfo["latest_tag"])
		h.Require.Equal(float64(0), gitInfo["commits_since_tag"])
		h.Require.Equal(false, gitInfo["has_uncommitted_changes"])
	})

	t.Run("untagged", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		initGitRepo(t, dir)

		h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--include-git-info"))

		gitInfo := h.pushedGitInfo()
		h.Require.Nil(gitInfo["latest_tag"])
		h.Require.Nil(gitInfo["commits_since_tag"])
	})

	t.Run("commits_since_tag_and_uncommitted_changes", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		initGitRepo(t, dir)
		runGit(t, dir, "tag", "v1.4.0")
		h.Require.NoError(os.WriteFile(filepath.Join(dir, "model.py"), []byte("class Model: pass\n"), 0o644))
		runGit(t, dir, "commit", "-q", "-am", "second")
		h.Require.NoError(os.WriteFile(filepath.Join(dir, "model.py"), []byte("class Model:\n    pass\n"), 0o644))

		h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--include-git-info"))

		gitInfo := h.pushedGitInfo()
		h.Require.Equal("v1.4.0", gitInfo["latest_tag"])
		h.Require.Equal(float64(1), gitInfo["commits_since_tag"])
		h.Require.Equal(true, gitInfo["has_uncommitted_changes"])
	})

	// A config file nested inside a repository reports the repository's state.
	t.Run("file_in_a_subdirectory", func(t *testing.T) {
		h := newModelPushHarness(t)
		repo := t.TempDir()
		sub := filepath.Join(repo, "models", "llama")
		h.Require.NoError(os.MkdirAll(sub, 0o755))
		file := filepath.Join(sub, "config.yaml")
		h.Require.NoError(os.WriteFile(file, []byte(modelPushMinimalConfig), 0o644))
		initGitRepo(t, repo)

		h.Require.NoError(h.Execute("model", "push", "--file", file, "--include-git-info"))

		h.Require.Len(h.pushedGitInfo()["latest_commit_sha"], 40)
	})

	t.Run("outside_a_repo", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)

		h.Require.NoError(h.Execute("model", "push", "--dir", dir, "--include-git-info"))

		dep := h.API.FindCall("POST", "/v1/prepare_model_upload").BodyJSON(h.T)["deployment"].(map[string]any)
		h.Require.NotContains(dep, "user_env")
	})

	t.Run("git_not_installed", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		t.Setenv("PATH", t.TempDir())

		err := h.Execute("model", "push", "--dir", dir, "--include-git-info")

		h.Require.ErrorContains(err, "git not found on PATH")
	})

	t.Run("stdin_rejected", func(t *testing.T) {
		h := newModelPushHarness(t)

		err := h.Execute("model", "push", "--file", "-", "--include-git-info")

		h.Require.ErrorContains(err, "--file - cannot be combined with --include-git-info")
	})

	t.Run("without_the_flag", func(t *testing.T) {
		h := newModelPushHarness(t)
		dir := h.WriteModelDir(modelPushMinimalConfig)
		initGitRepo(t, dir)

		h.Require.NoError(h.Execute("model", "push", "--dir", dir))

		dep := h.API.FindCall("POST", "/v1/prepare_model_upload").BodyJSON(h.T)["deployment"].(map[string]any)
		h.Require.NotContains(dep, "user_env")
	})
}
