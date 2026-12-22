package e2etests

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// repoRoot returns the module root (two levels up from this file in
// internal/e2e-tests), so commands like `go build ./cmd/baseten` run against
// the current source rather than whatever the working directory happens to be.
func repoRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("runtime.Caller failed")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

const (
	// defaultCLITimeout bounds an ordinary CLI call. Ordinary commands finish
	// in seconds, and the few that legitimately run for minutes pass their own
	// context.
	defaultCLITimeout = 5 * time.Minute

	// pushCLITimeout bounds a push, which builds an image and waits for the
	// deployment or job it created.
	pushCLITimeout = 5 * time.Minute

	// cleanupReserve is how long before `go test -timeout` a test's own work is
	// cut off. When the timeout fires, the test binary panics and exits without
	// running cleanup, leaking whatever the run created, so work stops early
	// enough for cleanup to delete it first.
	cleanupReserve = 3 * time.Minute

	// exitReserve is how long before `go test -timeout` cleanup is cut off, so
	// the binary exits on its own rather than in the timeout's panic.
	exitReserve = 10 * time.Second
)

// e2eBinary is the CLI built from this checkout by TestMain, which every test
// runs as a subprocess, the way a user would.
var e2eBinary string

// The e2e account's credential and backend, which every test needs. TestMain
// fails the run without them.
var (
	e2eAPIKey    = os.Getenv("BASETEN_E2E_TEST_API_KEY")
	e2eRemoteURL = os.Getenv("BASETEN_E2E_TEST_REMOTE_URL")
)

// e2eModelAPI is the Model API every test that needs a Baseten-hosted model
// uses. The e2e account must already have a Grid route targeting it, since the
// grid tests use that route and never create one.
const e2eModelAPI = "zai-org/GLM-5.3"

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	if e2eAPIKey == "" || e2eRemoteURL == "" {
		fmt.Fprintln(os.Stderr, "BASETEN_E2E_TEST_API_KEY and BASETEN_E2E_TEST_REMOTE_URL are required")
		return 1
	}
	// The space is deliberate. Harness configs and the SSH config run this
	// path, so it proves they quote it.
	dir, err := os.MkdirTemp("", "baseten e2e bin")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating the CLI build dir: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)
	e2eBinary = filepath.Join(dir, "baseten")
	if runtime.GOOS == "windows" {
		e2eBinary += ".exe"
	}
	build := exec.Command("go", "build", "-o", e2eBinary, "./cmd/baseten")
	build.Dir = repoRoot()
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	start := time.Now()
	if err := build.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "building the CLI: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "built %s in %s\n", e2eBinary, time.Since(start).Round(time.Millisecond))
	return m.Run()
}

// e2eEnv is a test's handle on the e2e account, with its assertions, its
// [testing.T], and the environment every CLI it runs gets. Each test gets its
// own config dir, and secrets stay out of the system keyring, so parallel
// tests share nothing on this machine. Subtests get their own through
// [e2eEnv.run].
type e2eEnv struct {
	*require.Assertions
	T *testing.T

	// configDir is the test's BASETEN_CONFIG_DIR.
	configDir string

	// env is what CLI runs get on top of this process's environment, which
	// has every BASETEN_ variable removed.
	env map[string]string

	// deadline is when `go test -timeout` fires, zero without one.
	deadline time.Time
}

// newE2E starts a top-level e2e test, in parallel with the others.
func newE2E(t *testing.T) *e2eEnv {
	t.Parallel()
	configDir := t.TempDir()
	deadline, _ := t.Deadline()
	return &e2eEnv{
		Assertions: require.New(t),
		T:          t,
		configDir:  configDir,
		env: map[string]string{
			"BASETEN_API_KEY":               e2eAPIKey,
			"BASETEN_REMOTE_URL":            e2eRemoteURL,
			"BASETEN_CONFIG_DIR":            configDir,
			"BASETEN_AUTH_INSECURE_STORAGE": "1",
			"BASETEN_RETRY_CONNECT":         "1",
		},
		deadline: deadline,
	}
}

// run runs fn as a subtest with its own [e2eEnv], which starts with a copy of
// this one's environment.
func (e *e2eEnv) run(name string, fn func(e *e2eEnv)) bool {
	e.T.Helper()
	return e.T.Run(name, func(t *testing.T) {
		child := *e
		child.Assertions = require.New(t)
		child.T = t
		child.env = maps.Clone(e.env)
		fn(&child)
	})
}

// setenv sets an environment variable for this test's CLI runs, and those of
// subtests started after it.
func (e *e2eEnv) setenv(key, value string) {
	e.env[key] = value
}

// unsetenv removes an environment variable from this test's CLI runs, and
// those of subtests started after it.
func (e *e2eEnv) unsetenv(key string) {
	delete(e.env, key)
}

// environ is the environment a CLI run gets.
func (e *e2eEnv) environ() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "BASETEN_") })
	for _, key := range slices.Sorted(maps.Keys(e.env)) {
		env = append(env, key+"="+e.env[key])
	}
	return env
}

// timeout is a context for the test's own work, canceled when the test ends,
// after d, or cleanupReserve before `go test -timeout`, whichever is first.
func (e *e2eEnv) timeout(d time.Duration) (context.Context, context.CancelFunc) {
	return e.within(e.T.Context(), d, cleanupReserve)
}

// cleanupTimeout is a context for cleanup, which runs after T.Context() is
// canceled. It is done after d, or exitReserve before `go test -timeout`,
// whichever is first.
func (e *e2eEnv) cleanupTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return e.within(context.Background(), d, exitReserve)
}

func (e *e2eEnv) within(parent context.Context, d, reserve time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(d)
	if !e.deadline.IsZero() && e.deadline.Add(-reserve).Before(deadline) {
		deadline = e.deadline.Add(-reserve)
	}
	return context.WithDeadline(parent, deadline)
}

// step logs a phase boundary with a UTC wall-clock timestamp. CI runs these
// tests with -v, so step lines stream as the run progresses. They are what
// identifies where a hung run stopped, and their timestamps line up with the
// build and deployment logs the platform shows for the same window.
func (e *e2eEnv) step(format string, args ...any) {
	e.T.Helper()
	e.T.Logf("[%s] %s", time.Now().UTC().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// cliRunOptions configures [e2eEnv.runCLI].
type cliRunOptions struct {
	Args []string

	// Stdin is the command's stdin, empty when nil.
	Stdin io.Reader

	// Stdout and Stderr, when set, receive the command's output instead of
	// [cliResult] capturing it.
	Stdout io.Writer
	Stderr io.Writer

	// OnStart, when set, is called with the command's process once it has
	// started.
	OnStart func(*os.Process)
}

// cliResult is the outcome of [e2eEnv.runCLI].
type cliResult struct {
	// Stdout and Stderr are the captured output, empty when
	// [cliRunOptions] redirected it.
	Stdout string
	Stderr string

	ExitCode int

	// Err is non-nil when the command failed, including any non-zero exit.
	Err error
}

// APIStatus is the HTTP status of the failed API call that ended a command
// run with --output json, read from the JSON error the CLI documents as the
// last JSON document on stdout. Zero when the failure did not come from an API
// call.
func (r cliResult) APIStatus(t *testing.T) int {
	t.Helper()
	type envelope struct {
		Error struct {
			APIStatusCode int `json:"api_status_code"`
		} `json:"error"`
	}
	// Anything the command printed before failing comes first.
	var last envelope
	decoder := json.NewDecoder(strings.NewReader(r.Stdout))
	for decoder.More() {
		last = envelope{}
		require.NoError(t, decoder.Decode(&last), "stdout: %s", r.Stdout)
	}
	return last.Error.APIStatusCode
}

// runCLI runs the built CLI until it exits, logging the command, how it ended
// and how long it took. It is the e2e tests' only way into the CLI, so they use
// it the way a user would, through arguments, the environment, the standard
// streams, and the exit code. Canceling ctx interrupts the command, as Ctrl+C
// would, and kills it if it has not exited 10 seconds later.
func (e *e2eEnv) runCLI(ctx context.Context, options cliRunOptions) cliResult {
	e.T.Helper()
	run := exec.CommandContext(ctx, e2eBinary, options.Args...)
	run.Env = e.environ()
	run.Stdin = options.Stdin
	if run.Stdin == nil {
		run.Stdin = strings.NewReader("")
	}
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	if options.Stdout != nil {
		run.Stdout = options.Stdout
	}
	if options.Stderr != nil {
		run.Stderr = options.Stderr
	}
	run.Cancel = func() error {
		// Windows has no interrupt to send.
		if err := run.Process.Signal(os.Interrupt); err != nil {
			return run.Process.Kill()
		}
		return nil
	}
	run.WaitDelay = 10 * time.Second
	command := "baseten " + strings.Join(options.Args, " ")
	start := time.Now()
	err := run.Start()
	if err == nil {
		if options.OnStart != nil {
			options.OnStart(run.Process)
		}
		err = run.Wait()
	}
	elapsed := time.Since(start).Round(time.Millisecond)
	result := cliResult{Stdout: stdout.String(), Stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		e.T.Logf("%s: ok in %s", command, elapsed)
	case errors.As(err, &exitErr) && exitErr.Exited():
		result.ExitCode = exitErr.ExitCode()
		result.Err = fmt.Errorf("%s: exit %d", command, result.ExitCode)
		e.T.Logf("%s: exit %d after %s", command, result.ExitCode, elapsed)
	default:
		result.Err = fmt.Errorf("%s: %w", command, err)
		e.T.Logf("%s: %v after %s", command, err, elapsed)
	}
	return result
}

// cli runs the CLI with the given args, returning its stdout and stderr. A
// non-zero exit is a non-nil error. The call is bounded by defaultCLITimeout,
// so use cliCtx for a command that needs longer.
func (e *e2eEnv) cli(args ...string) (stdout, stderr string, err error) {
	e.T.Helper()
	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	return e.cliCtx(ctx, args...)
}

// cliCtx is cli with an explicit context, from [e2eEnv.timeout] or, in
// cleanup, [e2eEnv.cleanupTimeout].
func (e *e2eEnv) cliCtx(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	e.T.Helper()
	return e.cliStdinCtx(ctx, "", args...)
}

// cliRetryOn500 is cliCtx that runs the command once more when it fails with an
// HTTP 500. Deleting API keys sometimes fails that way while another test
// deletes a key at the same time. Only commands that are safe to repeat, such
// as teardowns and key deletes, use it.
// TODO: Remove once deleting API keys concurrently no longer fails.
func (e *e2eEnv) cliRetryOn500(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	e.T.Helper()
	stdout, stderr, err = e.cliCtx(ctx, args...)
	if err != nil && strings.Contains(stderr, "(HTTP 500)") {
		e.T.Logf("running it again after an HTTP 500")
		stdout, stderr, err = e.cliCtx(ctx, args...)
	}
	return stdout, stderr, err
}

// cliStdinCtx is cliCtx that pipes the given string to the command's stdin.
func (e *e2eEnv) cliStdinCtx(ctx context.Context, stdin string, args ...string) (stdout, stderr string, err error) {
	e.T.Helper()
	result := e.runCLI(ctx, cliRunOptions{Args: args, Stdin: strings.NewReader(stdin)})
	return result.Stdout, result.Stderr, result.Err
}

// mustCLI runs cli and fails the test on error, returning stdout.
func (e *e2eEnv) mustCLI(args ...string) string {
	e.T.Helper()
	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	return e.mustCLICtx(ctx, args...)
}

// mustCLICtx is mustCLI with an explicit context, for commands that outlast
// defaultCLITimeout.
func (e *e2eEnv) mustCLICtx(ctx context.Context, args ...string) string {
	e.T.Helper()
	out, errOut, err := e.cliCtx(ctx, args...)
	if err != nil {
		e.T.Fatalf("%v\nstderr: %s", err, errOut)
	}
	return out
}

// mustCLIStdin is mustCLI with a string piped to the command's stdin.
func (e *e2eEnv) mustCLIStdin(stdin string, args ...string) string {
	e.T.Helper()
	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	out, errOut, err := e.cliStdinCtx(ctx, stdin, args...)
	if err != nil {
		e.T.Fatalf("%v\nstderr: %s", err, errOut)
	}
	return out
}

// cliJSON runs the CLI, failing the test on error, and decodes its stdout. The
// output flag goes before any "--", after which everything is the sandbox
// command's.
func (e *e2eEnv) cliJSON[T any](args ...string) T {
	e.T.Helper()
	at := len(args)
	if i := slices.Index(args, "--"); i >= 0 {
		at = i
	}
	out := e.mustCLI(slices.Insert(slices.Clone(args), at, "--output", "json")...)
	var value T
	e.NoError(json.Unmarshal([]byte(out), &value), "stdout: %s", out)
	return value
}

// randomSuffix is 16 random hex characters, for names that must not collide
// with another run's.
func randomSuffix(t *testing.T) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return hex.EncodeToString(b[:])
}

// syncBuffer is an io.Writer safe for concurrent writes by a running command
// and reads by the test goroutine inspecting its output.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lineLogger is an io.Writer that logs each complete line written to it, so a
// long-running command's output streams into the test log, labeled with the
// test, as it runs. A trailing partial line is not logged.
type lineLogger struct {
	t      *testing.T
	prefix string

	mu      sync.Mutex
	partial []byte
}

func (l *lineLogger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partial = append(l.partial, p...)
	for {
		i := bytes.IndexByte(l.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.t.Logf("%s%s", l.prefix, bytes.TrimRight(l.partial[:i], "\r"))
		l.partial = l.partial[i+1:]
	}
}
