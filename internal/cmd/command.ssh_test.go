package cmd_test

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	internalcmd "github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/basetenlabs/baseten-cli/internal/ssh"
)

// sshEnv points the SSH key dir and config path at fresh temp locations.
func sshEnv(t *testing.T) (dir, configPath string) {
	t.Helper()
	dir = t.TempDir()
	configPath = filepath.Join(t.TempDir(), "config")
	t.Setenv("BASETEN_SSH_DIR", dir)
	t.Setenv("BASETEN_SSH_CONFIG_PATH", configPath)
	return dir, configPath
}

// signResponse is a stub body for the ssh/sign endpoints.
func signResponse(jwt, proxyAddr string) map[string]any {
	return map[string]any{
		"jwt":                 jwt,
		"proxy_address":       proxyAddr,
		"ssh_certificate":     "the-cert",
		"ssh_cert_expires_at": "2026-01-02T03:04:05Z",
	}
}

func Test_SSH_Setup_GeneratesKeyAndConfig(t *testing.T) {
	h := NewCommandHarness(t)
	_, configPath := sshEnv(t)

	h.Require.NoError(h.Execute("ssh", "setup", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"key_reused": false`)
	h.Require.Contains(out, `"key_path"`)

	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "# --- baseten-cli-ssh ---")
	h.Require.Contains(string(cfg), "Match host model-*.ssh.baseten.co")
	h.Require.Contains(string(cfg), "Match host training-job-*.ssh.baseten.co")
	// The ephemeral BASETEN_API_KEY session has no profile name, so nothing is pinned.
	h.Require.NotContains(string(cfg), "--default-profile")
}

func Test_SSH_Setup_PinsProfile(t *testing.T) {
	h := NewCommandHarness(t)
	_, configPath := sshEnv(t)
	t.Setenv("BASETEN_API_KEY", "")
	t.Setenv("BASETEN_PROFILE", "prod")

	h.Require.NoError(h.Execute("ssh", "setup", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"profile": "prod"`)

	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "baseten ssh sign --default-profile=prod")
	h.Require.Contains(string(cfg), "baseten ssh proxy --default-profile=prod")
}

func Test_SSH_Setup_ExplicitProfilePrompts(t *testing.T) {
	h := newExplicitProfileHarness(t)
	_, configPath := sshEnv(t)
	h.Context = internalcmd.WithPromptAnswers(h.Context, "1")

	h.Require.NoError(h.Execute("ssh", "setup", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"profile": "alice"`)
	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "baseten ssh sign --default-profile=alice")
}

func Test_SSH_Setup_ExplicitProfileNonInteractiveWarns(t *testing.T) {
	h := newExplicitProfileHarness(t)
	_, configPath := sshEnv(t)

	h.Require.NoError(h.Execute("ssh", "setup"))
	h.Require.Contains(h.Stderr.String(), "warning: no profile selected to pin")
	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.NotContains(string(cfg), "--default-profile")
}

func Test_SSH_Setup_ReusesKeypair(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)

	h.Require.NoError(h.Execute("ssh", "setup", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"key_reused": false`)

	h.Require.NoError(h.Execute("ssh", "setup", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"key_reused": true`)
}

func Test_SSH_Setup_RefusesForeignConfig(t *testing.T) {
	h := NewCommandHarness(t)
	_, configPath := sshEnv(t)
	foreign := "Match host model-foo.ssh.baseten.co\n    ProxyCommand truss ssh proxy\n"
	h.Require.NoError(os.WriteFile(configPath, []byte(foreign), 0o644))

	err := h.Execute("ssh", "setup")
	h.Require.ErrorContains(err, "outside the managed block")
}

func Test_SSH_Sign_Model(t *testing.T) {
	h := NewCommandHarness(t)
	dir, _ := sshEnv(t)
	keyPath, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))

	h.Require.NoError(h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), "{}")

	call := m.FindCall("POST", "/v1/models/m1/deployments/d1/ssh/sign")
	h.Require.NotNil(call)
	h.Require.Contains(call.Body, `"public_key"`)
	h.Require.NotContains(call.Body, `"replica_id"`)

	cert, err := os.ReadFile(keyPath + "-cert.pub")
	h.Require.NoError(err)
	h.Require.Equal("the-cert", string(cert))
	_ = dir
}

func Test_SSH_Sign_ModelWithReplica(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))

	h.Require.NoError(h.Execute("ssh", "sign", "model-m1-d1-r1.ssh.baseten.co"))
	call := m.FindCall("POST", "/v1/models/m1/deployments/d1/ssh/sign")
	h.Require.NotNil(call)
	h.Require.Contains(call.Body, `"replica_id":"r1"`)
}

func Test_SSH_Sign_ModelEnvironment(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	m := h.MockManagementAPI()
	// The env form resolves the environment's current deployment, then signs
	// against that deployment id.
	m.SetRoute("GET", "/v1/models/m1/environments/staging", 200,
		map[string]any{"current_deployment": map[string]any{"id": "d1"}})
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))

	h.Require.NoError(h.Execute("ssh", "sign", "staging.model-m1.ssh.baseten.co"))
	h.Require.NotNil(m.FindCall("GET", "/v1/models/m1/environments/staging"))
	sign := m.FindCall("POST", "/v1/models/m1/deployments/d1/ssh/sign")
	h.Require.NotNil(sign)
	h.Require.NotContains(sign.Body, `"replica_id"`)
}

func Test_SSH_Sign_Training(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/training_jobs/search", 200,
		map[string]any{"training_jobs": []any{map[string]any{
			"id": "job-1", "training_project_id": "p-1",
		}}})
	m.SetRoute("POST", "/v1/training_projects/p-1/jobs/job-1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))

	h.Require.NoError(h.Execute("ssh", "sign", "training-job-job-1-0.ssh.baseten.co"))
	search := m.FindCall("POST", "/v1/training_jobs/search")
	h.Require.NotNil(search)
	h.Require.Contains(search.Body, `"job_id":"job-1"`)
	sign := m.FindCall("POST", "/v1/training_projects/p-1/jobs/job-1/ssh/sign")
	h.Require.NotNil(sign)
	// Training jobs always pin a node as the replica.
	h.Require.Contains(sign.Body, `"replica_id":"0"`)
}

func Test_SSH_Sign_InvalidHostname(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	err = h.Execute("ssh", "sign", "not-a-workload.example.com")
	h.Require.ErrorContains(err, "invalid ssh hostname")
}

func Test_SSH_Sign_NoKeypair(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)

	err := h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co")
	h.Require.ErrorContains(err, "no SSH keypair found")
}

func Test_SSH_Sign_ExplicitProfileNeverPrompts(t *testing.T) {
	h := newExplicitProfileHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	// ssh owns the terminal, so even an interactive session must not prompt.
	h.Context = internalcmd.WithPromptAnswers(h.Context, "1")

	h.Require.Error(h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co"))
	h.Require.NotContains(h.Stderr.String(), "Use which profile?")
	h.Require.Contains(h.Stderr.String(), "explicit profile selection is required")
	h.Require.Contains(h.Stderr.String(), "baseten ssh setup --profile <profile>")
}

func Test_SSH_Proxy_NoCachedCredential(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)

	err := h.Execute("ssh", "proxy", "model-m1-d1.ssh.baseten.co")
	h.Require.ErrorContains(err, "no cached SSH credential")
}

func Test_SSH_Proxy_IgnoresCacheFromOtherCredential(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)

	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))
	h.Require.NoError(h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co"))

	// Workload ids repeat across workspaces and remotes, so the same hostname
	// under a different credential must not pick up the token and proxy address
	// cached for the first one.
	t.Setenv("BASETEN_API_KEY", "other-key")
	err = h.Execute("ssh", "proxy", "model-m1-d1.ssh.baseten.co")
	h.Require.ErrorContains(err, "no cached SSH credential")
}

func Test_SSH_Proxy_RelaysUsingCachedCredential(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	t.Setenv("BASETEN_SSH_PROXY_INSECURE", "1")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	h.Require.NoError(err)
	defer ln.Close()
	gotJWT := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			gotJWT <- ""
			return
		}
		defer conn.Close()
		var lp [4]byte
		if _, err := io.ReadFull(conn, lp[:]); err != nil {
			gotJWT <- ""
			return
		}
		buf := make([]byte, binary.BigEndian.Uint32(lp[:]))
		if _, err := io.ReadFull(conn, buf); err != nil {
			gotJWT <- ""
			return
		}
		// Accept the connection.
		_, _ = conn.Write([]byte{0x00})
		gotJWT <- string(buf)
	}()

	// Sign first so the JWT and proxy address (our listener) get cached.
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("relay-tok", ln.Addr().String()))
	h.Require.NoError(h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co"))

	// Proxy reads from the (empty) stdin buffer, so the relay returns once the
	// local side closes.
	h.Require.NoError(h.Execute("ssh", "proxy", "model-m1-d1.ssh.baseten.co"))
	h.Require.Equal("relay-tok", <-gotJWT)
}

func Test_SSH_Setup_RejectsWorkloadIdentity(t *testing.T) {
	h := NewCommandHarness(t)
	dir, configPath := sshEnv(t)
	setWorkloadIdentityEnv(t)

	h.Require.Error(h.Execute("ssh", "setup"))
	h.Require.Contains(h.Stderr.String(), "workload identity credentials are not supported")
	h.Require.NoFileExists(configPath)
	entries, err := os.ReadDir(dir)
	h.Require.NoError(err)
	h.Require.Empty(entries, "no keypair is generated")
}

func Test_SSH_Setup_RejectsIncompleteWorkloadIdentity(t *testing.T) {
	h := NewCommandHarness(t)
	dir, configPath := sshEnv(t)
	setWorkloadIdentityEnv(t)
	t.Setenv("BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID", "")

	h.Require.Error(h.Execute("ssh", "setup"))
	h.Require.Contains(h.Stderr.String(), "BASETEN_WORKLOAD_IDENTITY_TRUST_RULE_ID")
	h.Require.NoFileExists(configPath)
	entries, err := os.ReadDir(dir)
	h.Require.NoError(err)
	h.Require.Empty(entries, "no keypair is generated")
}

func Test_SSH_Sign_RejectsWorkloadIdentity(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	setWorkloadIdentityEnv(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", "/v1/models/m1/deployments/d1/ssh/sign", 200,
		signResponse("tok", "127.0.0.1:9"))

	h.Require.Error(h.Execute("ssh", "sign", "model-m1-d1.ssh.baseten.co"))
	h.Require.Contains(h.Stderr.String(), "workload identity credentials are not supported")
	h.Require.Nil(m.FindCall("POST", "/v1/models/m1/deployments/d1/ssh/sign"))
}

func Test_SSH_Proxy_RejectsWorkloadIdentity(t *testing.T) {
	h := NewCommandHarness(t)
	sshEnv(t)
	setWorkloadIdentityEnv(t)

	h.Require.Error(h.Execute("ssh", "proxy", "model-m1-d1.ssh.baseten.co"))
	h.Require.Contains(h.Stderr.String(), "workload identity credentials are not supported")
}

// newSSHProfilesHarness stores two API key profiles on different remotes, as a
// user with a dev and a prod profile has, and routes both to one mock API. The
// mock tells them apart by API key: only the profile owning a workload finds it.
func newSSHProfilesHarness(t *testing.T) (*CommandHarness, *MockManagementAPI) {
	t.Helper()
	h := newAuthHarness(t)
	store := configDirStore(t)
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "dev", "https://app.dev.example.com", "key-dev", true, nil))
	h.Require.NoError(store.SetAPIKeyProfile(t.Context(), "prod", "https://app.example.com", "key-prod", false, nil))
	return h, h.MockManagementAPI()
}

// trainingJobOn makes job-1 exist only for the profile whose API key is key,
// and records which keys the sign endpoint was called with.
func trainingJobOn(m *MockManagementAPI, key, proxyAddr string) *[]string {
	var signedWith []string
	m.SetRouteFunc("POST", "/v1/training_jobs/search", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		jobs := []any{}
		if strings.Contains(r.Header.Get("Authorization"), key) {
			jobs = append(jobs, map[string]any{"id": "job-1", "training_project_id": "p-1"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"training_jobs": jobs})
	})
	m.SetRouteFunc("POST", "/v1/training_projects/p-1/jobs/job-1/ssh/sign", func(w http.ResponseWriter, r *http.Request) {
		signedWith = append(signedWith, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(signResponse("tok-"+key, proxyAddr))
	})
	return &signedWith
}

func Test_SSH_Setup_AddsProfilesAcrossRuns(t *testing.T) {
	h, _ := newSSHProfilesHarness(t)
	_, configPath := sshEnv(t)

	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "dev", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"profiles": [
    "dev"
  ]`)

	// With --append-profile, a second profile is added after the first.
	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "prod", "--append-profile"))
	h.Require.Contains(h.Stderr.String(), `Connections try profiles ["dev" "prod"] in order by default.`)
	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "baseten ssh sign --default-profile=dev --default-profile=prod %n")
	h.Require.Contains(string(cfg), "baseten ssh proxy --default-profile=dev --default-profile=prod %n")
	h.Require.Equal(1, strings.Count(string(cfg), "# --- baseten-cli-ssh ---"))

	// Re-running for a pinned profile keeps the list and its order.
	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "dev", "--append-profile"))
	again, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Equal(string(cfg), string(again))

	// Without --append-profile, the run's profile replaces the list.
	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "prod"))
	replaced, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(replaced), "baseten ssh sign --default-profile=prod %n")
}

func Test_SSH_Setup_AddsToSingleProfileConfig(t *testing.T) {
	h, _ := newSSHProfilesHarness(t)
	_, configPath := sshEnv(t)
	// A block written before profile lists existed pins one profile with the
	// same flag, so a user who set up only one profile keeps it.
	legacy := "# --- baseten-cli-ssh ---\n" +
		"Match host training-job-*.ssh.baseten.co exec \"baseten ssh sign --default-profile=dev %n\"\n" +
		"    ProxyCommand baseten ssh proxy --default-profile=dev %n\n" +
		"# --- end baseten-cli-ssh ---\n"
	h.Require.NoError(os.WriteFile(configPath, []byte(legacy), 0o644))

	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "prod", "--append-profile", "--output", "json"))
	h.Require.Contains(h.Stdout.String(), `"profile": "prod"`)
	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "baseten ssh sign --default-profile=dev --default-profile=prod %n")
}

func Test_SSH_Setup_UnpinnedRunKeepsPinnedProfiles(t *testing.T) {
	h, _ := newSSHProfilesHarness(t)
	_, configPath := sshEnv(t)
	h.Require.NoError(h.Execute("ssh", "setup", "--profile", "dev"))

	// BASETEN_API_KEY selects no stored profile, so this run pins nothing new.
	t.Setenv("BASETEN_API_KEY", "ephemeral")
	h.Require.NoError(h.Execute("ssh", "setup", "--append-profile"))
	cfg, err := os.ReadFile(configPath)
	h.Require.NoError(err)
	h.Require.Contains(string(cfg), "baseten ssh sign --default-profile=dev %n")
}

func Test_SSH_Sign_FallsBackToLaterProfile(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	signedWith := trainingJobOn(m, "key-prod", "127.0.0.1:9")

	h.Require.NoError(h.Execute("ssh", "sign", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co"))
	h.Require.Len(*signedWith, 1)
	h.Require.Contains((*signedWith)[0], "key-prod")
}

func Test_SSH_Sign_FirstProfileWins(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	signedWith := trainingJobOn(m, "key-dev", "127.0.0.1:9")

	h.Require.NoError(h.Execute("ssh", "sign", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co"))
	h.Require.Len(*signedWith, 1)
	h.Require.Contains((*signedWith)[0], "key-dev")
}

func Test_SSH_Sign_AllProfilesFailListsEach(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	trainingJobOn(m, "key-nobody", "127.0.0.1:9")

	// The same failure on every profile is reported once, naming the profiles.
	err = h.Execute("ssh", "sign", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co")
	h.Require.ErrorContains(err, `training job "job-1" not found (tried profiles ["dev" "prod"])`)

	// Differing failures are listed per profile.
	m.SetRoute("POST", "/v1/training_jobs/search", 200, map[string]any{"training_jobs": []any{
		map[string]any{"id": "job-1", "training_project_id": "p-1"},
	}})
	m.SetRouteFunc("POST", "/v1/training_projects/p-1/jobs/job-1/ssh/sign", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.Header.Get("Authorization"), "key-dev") {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(http.StatusConflict)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "nope"})
	})
	err = h.Execute("ssh", "sign", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co")
	h.Require.ErrorContains(err, "no configured profile could sign for training-job-job-1-0.ssh.baseten.co")
	h.Require.ErrorContains(err, `profile "dev": `)
	h.Require.ErrorContains(err, `profile "prod": `)
}

func Test_SSH_Sign_ProfileIndependentErrorReportedOnce(t *testing.T) {
	h, _ := newSSHProfilesHarness(t)
	sshEnv(t)

	err := h.Execute("ssh", "sign", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co")
	h.Require.ErrorContains(err, "no SSH keypair found")
	h.Require.Equal(1, strings.Count(err.Error(), "no SSH keypair found"))
}

func Test_SSH_Sign_ExplicitProfileIgnoresDefaults(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	signedWith := trainingJobOn(m, "key-prod", "127.0.0.1:9")

	// --profile selects dev outright, so the pinned prod fallback is not tried.
	err = h.Execute("ssh", "sign", "--profile", "dev", "--default-profile=dev", "--default-profile=prod",
		"training-job-job-1-0.ssh.baseten.co")
	h.Require.ErrorContains(err, `training job "job-1" not found`)
	h.Require.NotContains(err.Error(), "no configured profile could sign")
	h.Require.Empty(*signedWith)
}

// acceptOneProxyConn listens like the SSH proxy for one connection and sends
// the JWT it was authorized with.
func acceptOneProxyConn(t *testing.T) (addr string, gotJWT <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			ch <- ""
			return
		}
		defer conn.Close()
		var lp [4]byte
		if _, err := io.ReadFull(conn, lp[:]); err != nil {
			ch <- ""
			return
		}
		buf := make([]byte, binary.BigEndian.Uint32(lp[:]))
		if _, err := io.ReadFull(conn, buf); err != nil {
			ch <- ""
			return
		}
		_, _ = conn.Write([]byte{0x00})
		ch <- string(buf)
	}()
	return ln.Addr().String(), ch
}

func Test_SSH_Proxy_UsesProfileThatSigned(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	t.Setenv("BASETEN_SSH_PROXY_INSECURE", "1")
	pinned := []string{"--default-profile=dev", "--default-profile=prod"}
	host := "training-job-job-1-0.ssh.baseten.co"

	// An earlier connection left a cache entry under dev for the same host,
	// pointing at a dead proxy.
	trainingJobOn(m, "key-dev", "127.0.0.1:1")
	h.Require.NoError(h.Execute(append([]string{"ssh", "sign", host}, pinned...)...))

	// The job now resolves under prod; the proxy must use prod's entry, not
	// dev's stale one.
	addr, gotJWT := acceptOneProxyConn(t)
	trainingJobOn(m, "key-prod", addr)
	h.Require.NoError(h.Execute(append([]string{"ssh", "sign", host}, pinned...)...))
	h.Require.NoError(h.Execute(append([]string{"ssh", "proxy", host}, pinned...)...))
	h.Require.Equal("tok-key-prod", <-gotJWT)
}

func Test_SSH_Proxy_IgnoresOverridingConnection(t *testing.T) {
	h, m := newSSHProfilesHarness(t)
	sshEnv(t)
	_, _, err := ssh.EnsureKeypair()
	h.Require.NoError(err)
	t.Setenv("BASETEN_SSH_PROXY_INSECURE", "1")
	pinned := []string{"--default-profile=dev", "--default-profile=prod"}
	host := "training-job-job-1-0.ssh.baseten.co"

	// The same job id exists on both remotes, each behind its own proxy.
	devAddr, gotJWT := acceptOneProxyConn(t)
	m.SetRoute("POST", "/v1/training_jobs/search", 200, map[string]any{"training_jobs": []any{
		map[string]any{"id": "job-1", "training_project_id": "p-1"},
	}})
	m.SetRouteFunc("POST", "/v1/training_projects/p-1/jobs/job-1/ssh/sign", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.Header.Get("Authorization"), "key-dev") {
			_ = json.NewEncoder(w).Encode(signResponse("tok-key-dev", devAddr))
		} else {
			_ = json.NewEncoder(w).Encode(signResponse("tok-key-prod", "127.0.0.1:1"))
		}
	})

	// Connection A signs with the pins and gets dev. Before A's proxy step,
	// connection B signs the same host with BASETEN_PROFILE overriding to prod.
	h.Require.NoError(h.Execute(append([]string{"ssh", "sign", host}, pinned...)...))
	t.Setenv("BASETEN_PROFILE", "prod")
	h.Require.NoError(h.Execute(append([]string{"ssh", "sign", host}, pinned...)...))

	// A's proxy must still use dev, the profile A signed with.
	t.Setenv("BASETEN_PROFILE", "")
	h.Require.NoError(h.Execute(append([]string{"ssh", "proxy", host}, pinned...)...))
	h.Require.Equal("tok-key-dev", <-gotJWT)
}
