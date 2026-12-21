package e2etests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// sandboxE2ERegion pins every e2e sandbox, as the SDK e2e suites do.
// TODO: Temporary, while other regions' exec planes reject our tokens.
const sandboxE2ERegion = "us-was-1"

// createE2ESandbox creates a sandbox and registers its deletion, which runs
// whether or not the test fails. Returns the created record.
func createE2ESandbox(e *e2eEnv, name string, args ...string) map[string]any {
	e.T.Helper()
	e.T.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(time.Minute)
		defer cancel()
		// Already deleted when the test got that far.
		if _, errOut, err := e.cliCtx(ctx, "sandbox", "delete", "--name", name, "--yes"); err != nil && !strings.Contains(errOut, "not found") {
			e.T.Logf("deleting sandbox %s: %v\nstderr: %s", name, err, errOut)
		}
	})
	out := e.mustCLI(append([]string{"sandbox", "create", "--name", name, "--region", sandboxE2ERegion,
		"--label", "created_by=cli-e2e", "--output", "json"}, args...)...)
	var record map[string]any
	e.NoError(json.Unmarshal([]byte(out), &record))
	return record
}

// TestE2ESandbox creates one sandbox, works in it with every sandbox, process,
// and drive command, and deletes it.
func TestE2ESandbox(t *testing.T) {
	e := newE2E(t)
	name := "cli-e2e-" + randomSuffix(t)[:8]

	e.step("create %s", name)
	created := createE2ESandbox(e, name, "--plain-env", "E2E_PLAIN=plain-value", "--env", "E2E_SECRET=secret-value")
	// Create returns once the sandbox is up, which is why it has no --wait.
	e.Equal("DEPLOYED", created["status"])

	e.run("Describe", func(e *e2eEnv) {
		out := e.mustCLI("sandbox", "describe", "--name", name)
		e.Contains(out, "Status:       DEPLOYED")
		e.Contains(out, "Region:       "+sandboxE2ERegion)

		envValues := func(record map[string]any) map[string]any {
			values := map[string]any{}
			for _, env := range record["envs"].([]any) {
				env := env.(map[string]any)
				values[env["name"].(string)] = env["value"]
			}
			return values
		}
		masked := envValues(e.cliJSON[map[string]any]("sandbox", "describe", "--name", name))
		e.Equal("plain-value", masked["E2E_PLAIN"])
		e.NotEqual("secret-value", masked["E2E_SECRET"])
	})

	e.run("List", func(e *e2eEnv) {
		listed := e.cliJSON[struct {
			Items []map[string]any `json:"items"`
		}]("sandbox", "list", "--query", name)
		e.Len(listed.Items, 1)
		e.Equal(name, listed.Items[0]["name"])
		e.Contains(e.mustCLI("sandbox", "list", "--query", name, "--status", "deployed"), name)
	})

	e.run("Update", func(e *e2eEnv) {
		updated := e.cliJSON[map[string]any]("sandbox", "update", "--name", name, "--label", "created_by=cli-e2e", "--label", "stage=two")
		e.Equal(map[string]any{"created_by": "cli-e2e", "stage": "two"}, updated["labels"])
	})

	e.run("Exec", func(e *e2eEnv) {
		e.Equal("hello world\n", e.mustCLI("sandbox", "exec", "--name", name, "--", "echo", "hello", "world"))
		// One argument is the whole command line, for the sandbox's shell.
		e.Equal("3\n", e.mustCLI("sandbox", "exec", "--name", name, "--", "echo $((1+2))"))
		e.Equal("/tmp\n", e.mustCLI("sandbox", "exec", "--name", name, "--working-dir", "/tmp", "--", "pwd"))
		e.Equal("on\n", e.mustCLI("sandbox", "exec", "--name", name, "--env", "E2E_FLAG=on", "--", "echo $E2E_FLAG"))

		// The command's exit code becomes the CLI's.
		out, errOut, err := e.cli("sandbox", "exec", "--name", name, "--", "echo out; echo err >&2; exit 7")
		e.ErrorContains(err, "exit 7")
		e.Equal("out\n", out)
		e.Contains(errOut, "err\n")

		record := e.cliJSON[map[string]any]("sandbox", "exec", "--name", name, "--", "printf json")
		e.Equal("json", record["stdout"])
		e.Equal(float64(0), record["exitCode"])

		ctx, cancel := e.timeout(defaultCLITimeout)
		defer cancel()
		stdinOut, errOut, err := e.cliStdinCtx(ctx, "a\nb\nc\n", "sandbox", "exec", "--name", name, "--stdin", "--", "wc -l")
		e.NoError(err, errOut)
		e.Equal("3", strings.TrimSpace(stdinOut))
	})

	e.run("Process", func(e *e2eEnv) {
		started := e.cliJSON[map[string]any]("sandbox", "process", "start", "--name", name, "--process-name", "e2e-echo",
			"--", "sh -c 'echo first; sleep 1; echo second >&2; echo third'")
		pid := started["pid"].(string)
		e.NotEmpty(pid)
		e.Contains(e.mustCLI("sandbox", "process", "list", "--name", name), "e2e-echo")

		finished := e.cliJSON[map[string]any]("sandbox", "process", "wait", "--name", name, "--process-name", "e2e-echo")
		e.Equal("completed", finished["status"])
		e.Equal("first\nthird\n", finished["stdout"])
		e.Equal("second\n", finished["stderr"])
		e.Equal(pid, e.cliJSON[map[string]any]("sandbox", "process", "describe", "--name", name, "--pid", pid)["pid"])

		// TODO: Assert the order once the spec says how the output so far
		// orders standard output and standard error.
		logs := e.mustCLI("sandbox", "process", "logs", "--name", name, "--pid", pid)
		e.ElementsMatch([]string{"first", "second", "third"}, strings.Split(strings.TrimSuffix(logs, "\n"), "\n"))
		// Following a finished process replays its output, each line marked
		// with its stream.
		tailed := e.mustCLI("sandbox", "process", "logs", "--name", name, "--pid", pid, "--tail", "--output", "jsonl")
		e.Contains(tailed, `{"stream":"stdout","text":"first"}`)
		e.Contains(tailed, `{"stream":"stderr","text":"second"}`)

		// A failed process's exit code becomes wait's.
		e.mustCLI("sandbox", "process", "start", "--name", name, "--process-name", "e2e-fail", "--", "sh -c 'exit 5'")
		_, _, err := e.cli("sandbox", "process", "wait", "--name", name, "--process-name", "e2e-fail")
		e.ErrorContains(err, "exit 5")

		for _, action := range []string{"stop", "kill"} {
			processName := "e2e-" + action
			e.mustCLI("sandbox", "process", "start", "--name", name, "--process-name", processName, "--", "sleep 300")
			e.mustCLI("sandbox", "process", action, "--name", name, "--process-name", processName)
			// Waiting fails with the ended process's exit code, but still
			// prints its record.
			out, _, _ := e.cli("sandbox", "process", "wait", "--name", name, "--process-name", processName, "--output", "json")
			var ended map[string]any
			e.NoError(json.Unmarshal([]byte(out), &ended))
			e.NotEqual("running", ended["status"], action)
		}
	})

	e.run("API", func(e *e2eEnv) {
		url := created["url"].(string)
		record := e.cliJSON[map[string]any]("api", "sandbox", "process", "--sandbox-url", url,
			"-f", "command=echo raw", "-F", "waitForCompletion=true")
		e.Equal("raw\n", record["stdout"])
	})

	e.run("Connect", func(e *e2eEnv) {
		if runtime.GOOS == "windows" {
			e.T.Skip("connect is tested through a Unix pseudo-terminal")
		}
		session := startE2EConnect(e, name, 30, 100)
		// Commands are typed with quotes the shell drops, so the terminal's
		// echo of what was typed never matches the output looked for.
		session.run("tt''y", "/dev/pts/")
		session.run("echo si''ze-$(stty size)", "size-30 100")
		// The shell redraws its prompt on a resize only while at the prompt.
		session.waitFor("# ")
		e.NoError(pty.Setsize(session.terminal, &pty.Winsize{Rows: 40, Cols: 120}))
		// SIGWINCH, which tells connect the window changed, as a terminal
		// would. Signal 28 on Linux and macOS.
		e.NoError(session.process.Signal(syscall.Signal(28)))
		// The redraw, which starts by clearing the line, shows the resize
		// reached the shell.
		session.waitFor("\x1b[K")
		session.run("echo si''ze-$(stty size)", "size-40 120")
		session.run("export E2E_VALUE=ke''pt; cd /tmp", "")
		session.run("echo st''ate-$E2E_VALUE-$(pwd)", "state-kept-/tmp")
		session.run("false; echo ex''it-$?", "exit-1")
		session.run("echo std''err >&2", "stderr")
		session.run("echo h''éllo-✓", "héllo-✓")
		// An interactive prompt, answered at the terminal.
		session.run("read -p 'na''me? ' answer; echo go''t-$answer", "name? ")
		session.keys("zed\r")
		session.waitFor("got-zed")
		// Ctrl+C reaches the remote command, not connect, which stays up: the
		// next prompt comes well before the sleep would have ended.
		session.run("echo sl''eeping; sleep 30", "sleeping")
		session.keys("\x03")
		session.run("echo af''ter-interrupt", "after-interrupt")
		e.T.Logf("connect shell: %s", session.run("echo sh''ell-$0", "shell-"))
		// TODO: Assert that exit and Ctrl+D at the prompt end connect cleanly,
		// once the server closes the connection when the shell exits. Today it
		// stays open.

		// A second connect is a new shell, without the first one's state.
		session = startE2EConnect(e, name, 24, 80)
		session.run("echo ne''w-[$E2E_VALUE]-$(pwd)", "new-[]-")
	})

	e.run("Preview", func(e *e2eEnv) {
		e.mustCLI("sandbox", "process", "start", "--name", name, "--process-name", "e2e-web", "--wait-for-port", "8123",
			"--", "python3 -m http.server 8123")
		previewName := "e2e-" + randomSuffix(e.T)[:8]
		previewFlags := []string{"--name", name, "--preview-name", previewName}

		created := e.cliJSON[map[string]any](append([]string{"sandbox", "preview", "create", "--port", "8123",
			"--response-header", "X-E2E=added", "--ttl", "1h"}, previewFlags...)...)
		e.Equal(previewName, created["name"])
		e.Equal(float64(8123), created["port"])
		e.Equal(false, created["public"])
		url := created["url"].(string)
		e.True(strings.HasPrefix(url, "https://"), url)

		described := e.mustCLI(append([]string{"sandbox", "preview", "describe"}, previewFlags...)...)
		e.Contains(described, "URL:               "+url+"\n")
		e.Contains(described, "Response headers:  X-E2E=added\n")
		e.Contains(e.mustCLI("sandbox", "preview", "list", "--name", name), previewName)

		// A token cannot outlive its preview, which was created with a 1h TTL.
		expiresAt := time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)
		tokenText := e.mustCLI(append([]string{"sandbox", "preview", "token", "create", "--expires-at", expiresAt}, previewFlags...)...)
		// The printed URL is the one fetched, so it must work as printed.
		tokenURL := regexp.MustCompile(`URL:\s+(` + regexp.QuoteMeta(url) + `\?preview_token=\S+)\n`).FindStringSubmatch(tokenText)
		e.NotNil(tokenURL, tokenText)
		header := fetchE2EPreview(e, tokenURL[1])
		e.Equal("added", header.Get("X-E2E"))

		tokenNameMatch := regexp.MustCompile(`Name:\s+(\S+)\n`).FindStringSubmatch(tokenText)
		e.NotNil(tokenNameMatch, tokenText)
		tokenName := tokenNameMatch[1]
		e.Contains(e.mustCLI(append([]string{"sandbox", "preview", "token", "list"}, previewFlags...)...), tokenName)
		_, errOut, err := e.cli(append([]string{"sandbox", "preview", "token", "delete", "--token-name", tokenName, "--yes"}, previewFlags...)...)
		e.NoError(err, errOut)
		e.Contains(errOut, "Deleted token "+tokenName+".")

		updated := e.cliJSON[map[string]any](append([]string{"sandbox", "preview", "update", "--public"}, previewFlags...)...)
		e.Equal(true, updated["public"])
		fetchE2EPreview(e, url)

		_, errOut, err = e.cli(append([]string{"sandbox", "preview", "delete", "--yes"}, previewFlags...)...)
		e.NoError(err, errOut)
		e.Contains(errOut, "Deleted preview "+previewName+".")
	})

	e.run("Drive", func(e *e2eEnv) {
		driveName := "cli-e2e-" + randomSuffix(e.T)[:8]
		e.T.Cleanup(func() {
			ctx, cancel := e.cleanupTimeout(time.Minute)
			defer cancel()
			// Already deleted when the test got that far.
			if _, errOut, err := e.cliCtx(ctx, "drive", "delete", "--name", driveName, "--yes"); err != nil && !strings.Contains(errOut, "not found") {
				e.T.Logf("deleting drive %s: %v\nstderr: %s", driveName, err, errOut)
			}
		})
		created := e.cliJSON[map[string]any]("drive", "create", "--name", driveName, "--region", sandboxE2ERegion,
			"--label", "created_by=cli-e2e")
		e.Equal(driveName, created["name"])
		e.Equal(sandboxE2ERegion, created["region"])

		e.Contains(e.mustCLI("drive", "describe", "--name", driveName), "Region:       "+sandboxE2ERegion+"\n")
		listed := e.cliJSON[struct {
			Items []map[string]any `json:"items"`
		}]("drive", "list", "--query", driveName)
		e.Len(listed.Items, 1)
		e.Equal(driveName, listed.Items[0]["name"])
		updated := e.cliJSON[map[string]any]("drive", "update", "--name", driveName, "--label", "created_by=cli-e2e", "--label", "stage=two")
		e.Equal(map[string]any{"created_by": "cli-e2e", "stage": "two"}, updated["labels"])

		mounted := e.cliJSON[map[string]any]("sandbox", "drive", "mount", "--name", name, "--drive-name", driveName,
			"--mount-path", "/mnt/e2e-drive")
		e.Equal(driveName, mounted["driveName"])
		e.Equal("/mnt/e2e-drive", mounted["mountPath"])
		mounts := e.cliJSON[struct {
			Items []map[string]any `json:"items"`
		}]("sandbox", "drive", "list", "--name", name)
		e.True(slices.ContainsFunc(mounts.Items, func(mount map[string]any) bool {
			return mount["driveName"] == driveName && mount["mountPath"] == "/mnt/e2e-drive"
		}), "mounts: %v", mounts.Items)
		e.Equal("kept\n", e.mustCLI("sandbox", "exec", "--name", name, "--",
			"echo kept > /mnt/e2e-drive/e2e.txt && cat /mnt/e2e-drive/e2e.txt"))

		_, errOut, err := e.cli("sandbox", "drive", "unmount", "--name", name, "--mount-path", "/mnt/e2e-drive")
		e.NoError(err, errOut)
		e.Contains(errOut, "Unmounted the drive at /mnt/e2e-drive.")
		e.NotContains(e.mustCLI("sandbox", "drive", "list", "--name", name, "--output", "json"), driveName)

		_, errOut, err = e.cli("drive", "delete", "--name", driveName, "--yes")
		e.NoError(err, errOut)
		e.Contains(errOut, "Deleting drive "+driveName+".")
	})

	e.run("ListLibrary", func(e *e2eEnv) {
		e.Contains(e.mustCLI("sandbox", "image", "list-library"), "baseten/base-image:latest")
	})

	e.step("delete %s", name)
	_, errOut, err := e.cli("sandbox", "delete", "--name", name, "--yes")
	e.NoError(err, errOut)
	e.Contains(errOut, "Deleting sandbox "+name+".")
}

// fetchE2EPreview GETs a preview URL until it answers 200, and returns the
// response's header. The edge applies preview changes shortly after the API
// returns, so other responses and connection errors are retried, but only for
// a few seconds.
func fetchE2EPreview(e *e2eEnv, url string) http.Header {
	e.T.Helper()
	// No cookie jar, so the cookie a token request sets never stands in for
	// the token.
	client := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var last string
		resp, err := client.Get(url)
		if err != nil {
			last = err.Error()
		} else {
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			e.NoError(err)
			if resp.StatusCode == http.StatusOK {
				return resp.Header
			}
			last = fmt.Sprintf("status %d: %s", resp.StatusCode, body)
		}
		if time.Now().After(deadline) {
			e.T.Fatalf("preview %s: want 200, got %s", url, last)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// e2eConnectSession is a 'sandbox connect' running in a pseudo-terminal, as a
// user's would, driven from the terminal's other side.
type e2eConnectSession struct {
	e *e2eEnv
	// terminal is the command's stdin and stdout; control is the other side,
	// where keys are typed and output read.
	terminal *os.File
	control  *os.File
	// process is the running connect, which a terminal would signal on a
	// resize.
	process *os.Process
	chunks  <-chan []byte
	output  string
	seen    int
	stderr  *syncBuffer
	done    <-chan error
}

// startE2EConnect runs 'sandbox connect' in a new pseudo-terminal of the
// given size. Cleanup stops it, then closes the terminal.
func startE2EConnect(e *e2eEnv, name string, rows, cols uint16) *e2eConnectSession {
	e.T.Helper()
	control, terminal, err := pty.Open()
	e.NoError(err)
	e.T.Cleanup(func() { control.Close(); terminal.Close() })
	e.NoError(pty.Setsize(terminal, &pty.Winsize{Rows: rows, Cols: cols}))
	chunks := make(chan []byte, 64)
	go func() {
		defer close(chunks)
		buf := make([]byte, 4096)
		for {
			n, err := control.Read(buf)
			if n > 0 {
				chunks <- bytes.Clone(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	ctx, cancel := e.timeout(defaultCLITimeout)
	stderr := &syncBuffer{}
	started := make(chan *os.Process, 1)
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- e.runCLI(ctx, cliRunOptions{
			Args:    []string{"sandbox", "connect", "--name", name},
			Stdin:   terminal,
			Stdout:  terminal,
			Stderr:  stderr,
			OnStart: func(process *os.Process) { started <- process },
		}).Err
	}()
	e.T.Cleanup(func() {
		cancel()
		<-exited
	})
	var process *os.Process
	select {
	case process = <-started:
	case err := <-done:
		e.T.Fatalf("connect did not start: %v", err)
	}
	return &e2eConnectSession{e: e, terminal: terminal, control: control, process: process, chunks: chunks, stderr: stderr, done: done}
}

// run waits for the shell's prompt, types a command and Enter, then waits
// until the output after anything already matched contains want, returning
// the rest of that line. An empty want only types the command. Typing only at
// the prompt matters: the shell can drop keys typed while it switches the
// terminal between commands.
func (s *e2eConnectSession) run(command, want string) string {
	s.e.T.Helper()
	s.waitFor("# ")
	s.keys(command + "\r")
	if want == "" {
		return ""
	}
	return s.waitFor(want)
}

func (s *e2eConnectSession) keys(keys string) {
	s.e.T.Helper()
	_, err := s.control.Write([]byte(keys))
	s.e.NoError(err)
}

// waitFor reads output until it contains want past what was already matched.
// The 20s limit is shorter than the sleep the Ctrl+C check interrupts.
func (s *e2eConnectSession) waitFor(want string) string {
	s.e.T.Helper()
	timeout := time.After(20 * time.Second)
	for {
		if i := strings.Index(s.output[s.seen:], want); i >= 0 {
			start := s.seen + i
			end := strings.IndexAny(s.output[start:], "\r\n")
			if end < 0 {
				end = len(s.output) - start
			}
			s.seen = start + len(want)
			return s.output[start : start+end]
		}
		select {
		case chunk, ok := <-s.chunks:
			if !ok {
				s.e.T.Fatalf("terminal closed waiting for %q; output so far:\n%s", want, s.output)
			}
			s.output += string(chunk)
		case err := <-s.done:
			s.e.T.Fatalf("connect ended waiting for %q: %v\nstderr: %s\noutput so far:\n%s", want, err, s.stderr, s.output)
		case <-timeout:
			s.e.T.Fatalf("timed out waiting for %q; output so far:\n%s", want, s.output)
		}
	}
}

// Bound on each sandbox volume state change TestE2ESandboxVolume waits for:
// deploying, resizing, becoming deletable once unmounted. Each has taken about
// 3s in the SDK e2e suites.
const (
	sandboxVolumeE2EWait = 30 * time.Second
	sandboxVolumeE2EPoll = 200 * time.Millisecond
)

// TestE2ESandboxVolume walks one sandbox volume through its life: CRUD, then
// mounted in a sandbox and grown there. Cleanups run last-registered first, so
// the sandbox is deleted before the volume, which cannot be deleted while
// mounted.
func TestE2ESandboxVolume(t *testing.T) {
	e := newE2E(t)
	volumeName := "cli-e2e-" + randomSuffix(t)[:8]
	volumeDeleted := false
	// Fails only with the 409 of a volume still mounted in a sandbox being
	// deleted; any other failure fails the test.
	deleteVolume := func(ctx context.Context) (map[string]any, bool) {
		result := e.runCLI(ctx, cliRunOptions{Args: []string{"sandbox", "volume", "delete", "--name", volumeName, "--yes", "--output", "json"}})
		if result.Err == nil {
			var deleted map[string]any
			e.NoError(json.Unmarshal([]byte(result.Stdout), &deleted))
			return deleted, true
		}
		e.Equal(http.StatusConflict, result.APIStatus(t), "stdout: %s\nstderr: %s", result.Stdout, result.Stderr)
		return nil, false
	}
	t.Cleanup(func() {
		if volumeDeleted {
			return
		}
		ctx, cancel := e.cleanupTimeout(2 * sandboxVolumeE2EWait)
		defer cancel()
		for ctx.Err() == nil {
			if _, done := deleteVolume(ctx); done {
				return
			}
			time.Sleep(sandboxVolumeE2EPoll)
		}
		t.Logf("deleting sandbox volume %s: still mounted", volumeName)
	})

	e.step("create volume %s", volumeName)
	created := e.cliJSON[map[string]any]("sandbox", "volume", "create", "--name", volumeName, "--size", "512",
		"--region", sandboxE2ERegion, "--label", "created_by=cli-e2e")
	// The server normalizes either size form to a size string.
	e.Equal("512Mi", created["size"])
	elapsed := waitE2ESandboxVolume(e, "volume deployed", func() bool {
		status := e.cliJSON[map[string]any]("sandbox", "volume", "describe", "--name", volumeName)["status"]
		e.NotEqual("FAILED", status)
		return status == "DEPLOYED"
	})
	e.step("volume deployed %v after create returned", elapsed)

	described := e.mustCLI("sandbox", "volume", "describe", "--name", volumeName)
	e.Contains(described, "Labels:       created_by=cli-e2e")
	e.Contains(e.mustCLI("sandbox", "volume", "list", "--query", volumeName), volumeName)
	updated := e.cliJSON[map[string]any]("sandbox", "volume", "update", "--name", volumeName,
		"--label", "created_by=cli-e2e", "--label", "stage=two")
	e.Equal(map[string]any{"created_by": "cli-e2e", "stage": "two"}, updated["labels"])
	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	shrunk := e.runCLI(ctx, cliRunOptions{Args: []string{"sandbox", "volume", "update", "--name", volumeName, "--size", "256", "--output", "json"}})
	e.Error(shrunk.Err)
	e.Equal(http.StatusBadRequest, shrunk.APIStatus(t), "stdout: %s\nstderr: %s", shrunk.Stdout, shrunk.Stderr)

	sandboxName := "cli-e2e-" + randomSuffix(t)[:8]
	e.step("create sandbox %s with volume %s", sandboxName, volumeName)
	createE2ESandbox(e, sandboxName, "--volume", volumeName+":/data")
	e.Contains(e.mustCLI("sandbox", "describe", "--name", sandboxName), "Volume:       "+volumeName+" at /data\n")
	e.Equal(sandboxName, e.cliJSON[map[string]any]("sandbox", "volume", "describe", "--name", volumeName)["attached_to"])
	e.mustCLI("sandbox", "exec", "--name", sandboxName, "--", "echo written > /data/written.txt")
	e.Equal("written\n", e.mustCLI("sandbox", "exec", "--name", sandboxName, "--", "cat /data/written.txt"))
	megabytes := func() int {
		fields := strings.Fields(e.mustCLI("sandbox", "exec", "--name", sandboxName, "--", "df -m /data | tail -n 1"))
		e.GreaterOrEqual(len(fields), 2, "unexpected df output %q", fields)
		value, err := strconv.Atoi(fields[1])
		e.NoError(err)
		return value
	}
	initial := megabytes()
	e.step("df reports %d MB for a 512 MB volume", initial)

	deleteCtx, deleteCancel := e.timeout(defaultCLITimeout)
	_, mounted := deleteVolume(deleteCtx)
	deleteCancel()
	e.False(mounted, "volume deleted while mounted")

	grown := e.cliJSON[map[string]any]("sandbox", "volume", "update", "--name", volumeName, "--size", "1Gi")
	e.Equal("1Gi", grown["size"])
	elapsed = waitE2ESandboxVolume(e, "sandbox sees the grown volume", func() bool { return megabytes() > initial })
	e.step("sandbox saw the grown volume %v after update returned", elapsed)

	e.mustCLI("sandbox", "delete", "--name", sandboxName, "--yes")
	var deleted map[string]any
	elapsed = waitE2ESandboxVolume(e, "volume deletable", func() bool {
		ctx, cancel := e.timeout(defaultCLITimeout)
		defer cancel()
		var done bool
		deleted, done = deleteVolume(ctx)
		return done
	})
	volumeDeleted = true
	e.step("volume deletable %v after sandbox delete returned", elapsed)
	e.Equal("DELETING", deleted["status"])
}

// waitE2ESandboxVolume polls check until it reports true, failing once
// sandboxVolumeE2EWait passes. A hard failure inside check fails the test at
// once. Returns how long it took.
func waitE2ESandboxVolume(e *e2eEnv, what string, check func() bool) time.Duration {
	e.T.Helper()
	started := time.Now()
	for !check() {
		if time.Since(started) > sandboxVolumeE2EWait {
			e.T.Fatalf("%s: not within %v", what, sandboxVolumeE2EWait)
		}
		time.Sleep(sandboxVolumeE2EPoll)
	}
	return time.Since(started)
}

// TestE2ESandboxImage pushes an image from a directory with a .dockerignore,
// creates a sandbox from it, and checks what the build context held. It is the
// run's only image push, since builds are costly.
func TestE2ESandboxImage(t *testing.T) {
	e := newE2E(t)
	suffix := randomSuffix(t)[:8]
	imageName := "cli-e2e-" + suffix
	dir := t.TempDir()
	for path, content := range map[string]string{
		// The sandbox API is what a sandbox's commands run through.
		"Dockerfile": "FROM debian:bookworm-slim\n" +
			"COPY --from=ghcr.io/blaxel-ai/sandbox:latest /sandbox-api /usr/local/bin/sandbox-api\n" +
			"COPY . /context\n" +
			"ENTRYPOINT [\"/usr/local/bin/sandbox-api\"]\n",
		".dockerignore": "excluded.txt\n",
		// Unique per run, so the build is never shared with another image's,
		// which would block deleting either while the other exists.
		"included.txt": "included " + suffix,
		"excluded.txt": "excluded",
	} {
		e.NoError(os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644))
	}
	t.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(time.Minute)
		defer cancel()
		if _, errOut, err := e.cliCtx(ctx, "sandbox", "image", "delete", "--name", imageName, "--yes"); err != nil {
			t.Logf("deleting sandbox image %s: %v\nstderr: %s", imageName, err, errOut)
		}
	})

	e.step("push %s", imageName)
	ctx, cancel := e.timeout(pushCLITimeout)
	defer cancel()
	out := e.mustCLICtx(ctx, "sandbox", "image", "push", "--name", imageName, "--dir", dir, "--wait", "--output", "json")
	var pushed map[string]any
	e.NoError(json.Unmarshal([]byte(out), &pushed))
	e.Equal("BUILT", pushed["status"])

	image := e.cliJSON[struct {
		Status   string `json:"status"`
		TagCount int    `json:"tag_count"`
	}]("sandbox", "image", "describe", "--name", imageName)
	e.Equal("BUILT", image.Status)
	e.Positive(image.TagCount)
	e.Contains(e.mustCLI("sandbox", "image", "list"), imageName)
	// The tag list is eventually consistent, so right after a build it can
	// briefly have fewer tags than the image.
	deadline := time.Now().Add(30 * time.Second)
	for {
		tags := e.cliJSON[struct {
			Items []map[string]any `json:"items"`
		}]("sandbox", "image", "list-tags", "--name", imageName)
		if len(tags.Items) == image.TagCount {
			break
		}
		e.False(time.Now().After(deadline), "listed %d tags, want %d", len(tags.Items), image.TagCount)
		time.Sleep(time.Second)
	}
	// Build logs can be empty, so only the command is checked.
	e.mustCLI("sandbox", "image", "logs", "--name", imageName)

	sandboxName := "cli-e2e-" + randomSuffix(t)[:8]
	e.step("create %s from %s", sandboxName, imageName)
	createE2ESandbox(e, sandboxName, "--image", imageName+":latest")
	// TODO: Drop --output json once ghcr.io/blaxel-ai/sandbox:latest, copied in
	// by the Dockerfile, streams for Accept: application/x-ndjson. Until then
	// only the non-streaming exec works in this sandbox.
	type execResult struct {
		Stdout   string `json:"stdout"`
		ExitCode int    `json:"exitCode"`
	}
	included := e.cliJSON[execResult]("sandbox", "exec", "--name", sandboxName, "--", "cat /context/included.txt")
	e.Equal("included "+suffix, included.Stdout)
	excluded := e.cliJSON[execResult]("sandbox", "exec", "--name", sandboxName, "--", "test ! -e /context/excluded.txt")
	e.Equal(0, excluded.ExitCode)
	// The sandbox goes first, since an image in use cannot be deleted.
	e.mustCLI("sandbox", "delete", "--name", sandboxName, "--yes")
}
