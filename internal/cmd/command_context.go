package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/sandbox"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/lipgloss/table"
	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
	"golang.org/x/term"
)

// CommandContext is passed to run functions.
type CommandContext struct {
	context.Context
	Command      *cobra.Command
	Args         []string
	JSON         bool
	JSONCompact  bool
	JSONLines    bool
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	ExitWithCode func(int)
	OpenURL      func(string) error
	// JQQuery is a compiled --jq expression installed by the framework. When
	// non-nil, [OutputJSON] and [JSONArrayWriter.Write] route their input
	// through the query before encoding. Leaves should not set this directly.
	JQQuery *gojq.Query

	verbose           bool
	jqErr             error
	strictOutput      bool
	suppressJSONError bool

	// authInfo lazily resolves the remote and auth session. Use the Remote and
	// Session accessors; do not read its cached fields directly.
	authInfo authInfo
}

// Output writes to stdout.
func (c *CommandContext) Output(v string) {
	panicOnOutputError(fmt.Fprint(c.Stdout, v))
}

// OutputLine writes a line to stdout.
func (c *CommandContext) OutputLine(v string) {
	panicOnOutputError(fmt.Fprintln(c.Stdout, v))
}

// Outputf writes formatted output to stdout.
func (c *CommandContext) Outputf(format string, args ...any) {
	panicOnOutputError(fmt.Fprintf(c.Stdout, format, args...))
}

// OutputJSON writes a value as JSON to stdout. Uses indentation unless
// JSONCompact is set. When [CommandContext.JQQuery] is set, the value is
// routed through the jq query and each result is emitted in turn; a jq
// runtime error is stashed on the context and surfaced by the framework
// after the runner returns.
func (c *CommandContext) OutputJSON(v any) {
	if c.jqErr != nil {
		return
	}
	if c.JQQuery != nil {
		normalized, err := normalizeForJQ(v)
		if err != nil {
			c.jqErr = err
			return
		}
		iter := c.JQQuery.Run(normalized)
		for {
			res, ok := iter.Next()
			if !ok {
				return
			}
			if err, isErr := res.(error); isErr {
				c.jqErr = fmt.Errorf("jq error: %w", err)
				return
			}
			c.encodeJSON(res)
		}
	}
	c.encodeJSON(v)
}

// normalizeJSONSlice returns s, or an empty slice when s is nil, so JSON
// output prints [] instead of null. Wrap every non-omitempty slice the CLI
// builds for JSON output with it where the value is built, such as a list
// command's Items, since a list with no matches is a normal result.
func normalizeJSONSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// normalizeForJQ round-trips v through JSON so struct values become the
// map/slice primitives gojq expects.
func normalizeForJQ(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("normalizing value for jq: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("normalizing value for jq: %w", err)
	}
	return out, nil
}

func (c *CommandContext) encodeJSON(v any) {
	enc := json.NewEncoder(c.Stdout)
	if !c.JSONCompact {
		enc.SetIndent("", "  ")
	}
	panicOnOutputError(0, enc.Encode(v))
}

// SuppressJSONError declares that the JSON already written to stdout reports
// the failure the command is about to return, so the framework must not
// append an error envelope after it. Call it before returning an error from a
// command whose payload encodes its own verdict, keeping stdout a single JSON
// document under --output json.
func (c *CommandContext) SuppressJSONError() {
	c.suppressJSONError = true
}

// writeJSONError appends the error envelope for a failed command to stdout.
// Does nothing unless the output format is json or jsonl: under text output
// the stderr message is the whole report.
//
// The envelope bypasses [CommandContext.JQQuery], since a --jq expression is
// written against the command's payload and would drop or mangle the error.
// It is a document of its own rather than a wrapper on whatever preceded it,
// so it ends up as the last JSON document on stdout. Streamed commands
// terminate their array via the writer's deferred Close before this runs.
//
// A subprocess failure is the one failure the framework exempts on its own.
// The exit code belongs to the child, and so does stdout: [ErrSubprocess]
// commands hand the child's stream through untouched, and it is not
// guaranteed to be JSON at all. A command can also opt out for itself via
// [SuppressJSONError].
func (c *CommandContext) writeJSONError(ce cmd.CommandError, runErr error) {
	var subErr *ErrSubprocess
	if !c.JSON || c.suppressJSONError || errors.As(runErr, &subErr) {
		return
	}
	jsonErr := apiErrorFields(runErr)
	jsonErr.Message = ce.Error()
	jsonErr.Type = cmd.ErrorTypeName(ce)
	jsonErr.ExitCode = ce.ExitCode()
	c.encodeJSON(cmd.JSONErrorEnvelope{Error: jsonErr})
}

// NewJSONArrayWriter returns a writer that outputs a JSON array
// incrementally. Call Write for each element and Close when done.
func (c *CommandContext) NewJSONArrayWriter() *JSONArrayWriter {
	return &JSONArrayWriter{
		ctx:     c,
		w:       c.Stdout,
		compact: c.JSONCompact,
		lines:   c.JSONLines,
	}
}

// TableOutput describes a borderless table for OutputTable.
type TableOutput struct {
	Headers []string
	Rows    [][]string
	// RightAlignedColumns lists column indices whose header and cells are
	// right-aligned; columns absent from the list default to left-aligned.
	RightAlignedColumns []int
}

// OutputTable writes a borderless table to stdout with bold headers. Header
// styling auto-degrades when stdout is not a terminal.
func (c *CommandContext) OutputTable(out TableOutput) {
	if c.strictOutput {
		// A short row is padded on the right by lipgloss, so every cell past the
		// missing one silently renders under the wrong header.
		for i, row := range out.Rows {
			if len(row) != len(out.Headers) {
				panic(fmt.Sprintf("table row %d has %d cells, want %d for headers %v",
					i, len(row), len(out.Headers), out.Headers))
			}
		}
	}
	renderer := lipgloss.NewRenderer(c.Stdout)
	rightAligned := make(map[int]bool, len(out.RightAlignedColumns))
	for _, col := range out.RightAlignedColumns {
		rightAligned[col] = true
	}
	headerStyle := renderer.NewStyle().Bold(true).PaddingRight(2)
	cellStyle := renderer.NewStyle().PaddingRight(2)
	t := table.New().
		Border(lipgloss.HiddenBorder()).
		BorderTop(false).
		BorderBottom(false).
		BorderLeft(false).
		BorderRight(false).
		BorderHeader(false).
		BorderColumn(false).
		BorderRow(false).
		Headers(out.Headers...).
		Rows(out.Rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			style := cellStyle
			if row == table.HeaderRow {
				style = headerStyle
			}
			if rightAligned[col] {
				style = style.Align(lipgloss.Right)
			}
			return style
		})
	panicOnOutputError(fmt.Fprintln(c.Stdout, t.Render()))
}

// Log writes to stderr.
func (c *CommandContext) Log(v string) {
	panicOnOutputError(fmt.Fprint(c.Stderr, v))
}

// LogLine writes a line to stderr.
func (c *CommandContext) LogLine(v string) {
	panicOnOutputError(fmt.Fprintln(c.Stderr, v))
}

// Logf writes formatted output to stderr.
func (c *CommandContext) Logf(format string, args ...any) {
	panicOnOutputError(fmt.Fprintf(c.Stderr, format, args...))
}

// Warn writes msg to stderr as one warning line, with a "warning:" prefix
// colored when stderr is a terminal.
func (c *CommandContext) Warn(msg string) {
	prefix := lipgloss.NewRenderer(c.Stderr).NewStyle().Inherit(warningStyle).Render("warning:")
	panicOnOutputError(fmt.Fprintln(c.Stderr, prefix, strings.TrimSuffix(msg, "\n")))
}

// Warnf formats a message and writes it with [CommandContext.Warn].
func (c *CommandContext) Warnf(format string, args ...any) {
	c.Warn(fmt.Sprintf(format, args...))
}

// VerboseLog writes to stderr if verbose mode is enabled.
func (c *CommandContext) VerboseLog(v string) {
	if c.verbose {
		panicOnOutputError(fmt.Fprint(c.Stderr, v))
	}
}

// VerboseLogLine writes a line to stderr if verbose mode is enabled.
func (c *CommandContext) VerboseLogLine(v string) {
	if c.verbose {
		panicOnOutputError(fmt.Fprintln(c.Stderr, v))
	}
}

// VerboseLogf writes formatted output to stderr if verbose mode is enabled.
func (c *CommandContext) VerboseLogf(format string, args ...any) {
	if c.verbose {
		panicOnOutputError(fmt.Fprintf(c.Stderr, format, args...))
	}
}

// VerboseLogHTTPRequest writes the request method and URL to stderr if verbose
// mode is enabled.
func (c *CommandContext) VerboseLogHTTPRequest(method, url string) {
	c.VerboseLogf("> %s %s\n", method, url)
}

// VerboseLogHTTPResponse writes the response status and headers to stderr if
// verbose mode is enabled.
func (c *CommandContext) VerboseLogHTTPResponse(resp *http.Response) {
	// Check eagerly to skip sorting headers when not verbose.
	if !c.verbose {
		return
	}
	c.VerboseLogf("< %s %s\n", resp.Proto, resp.Status)
	for _, k := range slices.Sorted(maps.Keys(resp.Header)) {
		for _, v := range resp.Header[k] {
			c.VerboseLogf("< %s: %s\n", k, v)
		}
	}
}

// JSONArrayWriter writes a JSON array to a writer incrementally.
type JSONArrayWriter struct {
	ctx     *CommandContext
	w       io.Writer
	compact bool
	lines   bool
	started bool
}

// Write writes a single element to the JSON array. When the owning context
// has [CommandContext.JQQuery] set, the element is routed through the query
// and each result is emitted as its own record; runtime errors are stashed
// on the context and surfaced by the framework.
func (w *JSONArrayWriter) Write(v any) {
	if w.ctx.jqErr != nil {
		return
	}
	if w.ctx.JQQuery != nil {
		normalized, err := normalizeForJQ(v)
		if err != nil {
			w.ctx.jqErr = err
			return
		}
		iter := w.ctx.JQQuery.Run(normalized)
		for {
			res, ok := iter.Next()
			if !ok {
				return
			}
			if err, isErr := res.(error); isErr {
				w.ctx.jqErr = fmt.Errorf("jq error: %w", err)
				return
			}
			w.writeOne(res)
		}
	}
	w.writeOne(v)
}

func (w *JSONArrayWriter) writeOne(v any) {
	if w.lines {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		panicOnOutputError(fmt.Fprintf(w.w, "%s\n", b))
		return
	}
	if !w.started {
		panicOnOutputError(fmt.Fprint(w.w, "[\n"))
		w.started = true
	} else {
		panicOnOutputError(fmt.Fprint(w.w, ",\n"))
	}
	var b []byte
	var err error
	if w.compact {
		b, err = json.Marshal(v)
	} else {
		b, err = json.MarshalIndent(v, "  ", "  ")
	}
	if err != nil {
		panic(err)
	}
	panicOnOutputError(fmt.Fprintf(w.w, "  %s", b))
}

// Close finishes the JSON array.
func (w *JSONArrayWriter) Close() {
	if w.lines {
		return
	}
	if !w.started {
		panicOnOutputError(fmt.Fprint(w.w, "[]\n"))
	} else {
		panicOnOutputError(fmt.Fprint(w.w, "\n]\n"))
	}
}

func panicOnOutputError(_ any, err error) {
	if err != nil {
		panic(fmt.Sprintf("unexpected output error: %v", err))
	}
}

const (
	oauthClientID          = "baseten-cli"
	longLivedOAuthClientID = "baseten-cli-long-lived"
)

// IsInteractive returns true if the context's stdin is a terminal. It asks the
// terminal driver rather than checking for a character device, because
// /dev/null is a character device without being a terminal, and redirecting
// stdin from it is how cron and CI usually run.
func (c *CommandContext) IsInteractive() bool {
	if _, ok := c.promptAnswers(); ok {
		return true
	}
	f, ok := c.Stdin.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// TerminalWidth returns the width of the terminal stdout is attached to,
// honoring any override installed via WithTerminalWidth, or false when
// stdout isn't a terminal.
func (c *CommandContext) TerminalWidth() (int, bool) {
	if w, ok := c.Value(terminalWidthKey{}).(int); ok {
		return w, true
	}
	f, ok := c.Stdout.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return 0, false
	}
	w, _, _ := term.GetSize(int(f.Fd()))
	if w <= 0 {
		w = 80
	}
	return w, true
}

// ConfirmYesNo prompts the user with a yes/no question. Returns an ErrUsage
// when stdin is not a terminal so callers can instruct the user to pass --yes
// or similar. Returns a non-nil error if the user declines.
func (c *CommandContext) ConfirmYesNo(title string) error {
	if !c.IsInteractive() {
		return cmd.NewErrUsagef("cannot confirm: stdin is not a terminal; pass --yes to skip the prompt")
	}
	ok := false
	if err := c.RunPrompt(huh.NewSelect[bool]().
		Title(title).
		Options(huh.NewOption("Yes", true), huh.NewOption("No", false)).
		Value(&ok)); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("aborted")
	}
	return nil
}

// RunPrompt runs a single interactive prompt field, aborting it when the
// command context is cancelled.
func (c *CommandContext) RunPrompt(field huh.Field) error {
	return c.RunPromptForm(huh.NewForm(huh.NewGroup(field)))
}

// RunPromptForm runs form with the CLI's prompt theme and I/O, aborting it
// when the command context is cancelled.
func (c *CommandContext) RunPromptForm(form *huh.Form) error {
	// Equivalent to the form's own Run, which ignores the context and so
	// leaves the prompt running when the command is cancelled by a SIGTERM or
	// an externally sent SIGINT. Ctrl-C at the prompt is a keypress, not a
	// signal, which huh handles itself by returning huh.ErrUserAborted. I/O is
	// set explicitly because huh's accessible mode (e.g. TERM=dumb) defaults
	// output to stdout, which would corrupt command output.
	//
	// huh's base theme leaves titles and options in the terminal's default
	// foreground. Its default Charm theme colors them for one background,
	// drawing options near-white on a light terminal.
	form = form.WithTheme(huh.ThemeFunc(promptTheme)).WithShowHelp(false).WithInput(c.Stdin).WithOutput(c.Stderr)
	if answers, ok := c.promptAnswers(); ok {
		if len(*answers) == 0 {
			return errors.New("no answer for the prompt")
		}
		answer := (*answers)[0]
		*answers = (*answers)[1:]
		form = form.WithAccessible(true).WithInput(strings.NewReader(answer + "\n"))
	}
	return form.RunWithContext(c)
}

// promptArrowExit makes an arrow key leave a prompt field for its neighbor
// when the field's own cursor has nowhere further to go.
type promptArrowExit struct {
	huh.Field
	arrow  string
	atEdge func() bool
	// exit is the key the field itself moves to the neighbor on.
	exit tea.KeyPressMsg
}

func (f *promptArrowExit) Update(msg tea.Msg) (huh.Model, tea.Cmd) {
	if press, ok := msg.(tea.KeyPressMsg); ok && press.String() == f.arrow && f.atEdge() {
		msg = f.exit
	}
	field, cmd := f.Field.Update(msg)
	f.Field = field.(huh.Field)
	return f, cmd
}

// OAuthConfig returns the OAuth2 configuration for the given host.
func OAuthConfig(host string) *oauth2.Config {
	return oauthConfigForClient(host, oauthClientID)
}

func oauthConfigForClient(host, clientID string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: clientID,
		Endpoint: oauth2.Endpoint{
			DeviceAuthURL: host + "/v1/users/auth/device/authorize",
			TokenURL:      host + "/v1/users/auth/device/token",
		},
	}
}

// NewAuthStore creates an auth store using the default config directory.
func NewAuthStore(insecureStorage bool) (*auth.Store, error) {
	dir, err := auth.DefaultConfigDir()
	if err != nil {
		return nil, err
	}
	return auth.NewStore(auth.StoreOptions{
		Dir:             dir,
		InsecureStorage: insecureStorage,
	}), nil
}

// selectExplicitProfile handles an [auth.ErrExplicitProfileRequired] by
// prompting for a profile on a terminal. Other errors, and that error when not
// on a terminal, are returned as is.
func (c *CommandContext) selectExplicitProfile(err error) (string, error) {
	var required *auth.ErrExplicitProfileRequired
	if !errors.As(err, &required) || len(required.Profiles) == 0 || !c.IsInteractive() {
		return "", err
	}
	var name string
	if err := c.RunPrompt(huh.NewSelect[string]().
		Title("Use which profile?").
		Options(huh.NewOptions(required.Profiles...)...).
		Filtering(true).
		Value(&name)); err != nil {
		return "", err
	}
	return name, nil
}

// SetDefaultProfile sets a fallback profile, used only when no profile is
// selected via --profile, BASETEN_API_KEY, workload identity, or BASETEN_PROFILE. It must be
// called before anything that resolves auth (AuthTransport, NewManagementClient,
// NewInferenceClient, or the Remote/Session accessors): the session resolves
// once and is cached, so a call afterward has no effect.
func (c *CommandContext) SetDefaultProfile(name string) {
	c.authInfo.defaultProfile = name
}

// AuthTransport builds an HTTP transport that injects the active session's
// credential on every request, regardless of the request host. Shared by the
// SDK clients and by commands that POST to non-SDK hosts (e.g. a Model API URL).
// The resolved remote is returned alongside so callers can derive URLs without
// resolving it again.
func (c *CommandContext) AuthTransport() (*auth.Transport, *Remote, error) {
	remote, err := c.authInfo.Remote()
	if err != nil {
		return nil, nil, err
	}
	session, err := c.authInfo.Session()
	if err != nil {
		return nil, nil, err
	}
	t := &auth.Transport{
		Session:     session,
		OAuthConfig: OAuthConfig(remote.ManagementURL()),
		Base:        c.httpClient().Transport,
	}
	if session.WorkloadIdentity() != nil {
		if t.WorkloadIdentity, err = c.authInfo.workloadIdentityCredentials(c.httpClient()); err != nil {
			return nil, nil, err
		}
	}
	return t, remote, nil
}

// GridAuthTransport builds an HTTP transport like [AuthTransport] that prefers
// the profile's long-lived Grid OAuth credential before falling back to the
// profile's primary credential.
func (c *CommandContext) GridAuthTransport() (*auth.Transport, *Remote, error) {
	t, remote, err := c.AuthTransport()
	if err != nil {
		return nil, nil, err
	}
	t.PreferGridOAuth = true
	return t, remote, nil
}

// NewManagementClient creates a management API client that resolves
// credentials via the auth store (env var > stored credential).
func (c *CommandContext) NewManagementClient() (*client.ManagementClient, error) {
	transport, remote, err := c.AuthTransport()
	if err != nil {
		return nil, err
	}
	return newManagementClientWithTransport(transport, remote)
}

// NewGridManagementClient creates a management API client for Grid commands
// that prefers the profile's long-lived Grid OAuth credential and falls back
// to the profile's primary credential.
func (c *CommandContext) NewGridManagementClient() (*client.ManagementClient, error) {
	transport, remote, err := c.GridAuthTransport()
	if err != nil {
		return nil, err
	}
	return newManagementClientWithTransport(transport, remote)
}

func newManagementClientWithTransport(transport *auth.Transport, remote *Remote) (*client.ManagementClient, error) {
	return client.NewManagementClient(client.ManagementClientOptions{
		BaseURL:    remote.ManagementURL(),
		DeferAuth:  true,
		HTTPClient: transport,
		VolumeTokenProvider: &volumeTokenProvider{
			scope: auth.VolumeTokenScope{
				ManagementURL: remote.ManagementURL(),
				Identity:      transport.Session.CacheIdentity(),
			},
			persist: transport.Session.CachesCapabilityTokens(),
		},
		DriveTokenProvider: &driveTokenProvider{
			scope: auth.DriveTokenScope{
				ManagementURL: remote.ManagementURL(),
				Identity:      transport.Session.CacheIdentity(),
			},
			persist: transport.Session.CachesCapabilityTokens(),
		},
	})
}

// NewDriveClient creates the drive client. Drive tokens are minted through the
// auth store's management client, so API keys and OAuth logins both work, and
// cached across invocations. The team argument is resolved like
// [CommandContext.NewSandboxClient]'s, and the resolved ID is also returned,
// nil when no team was given, for calls through the client's generated API.
func (c *CommandContext) NewDriveClient(team string) (drives *client.DriveClient, teamID *string, err error) {
	managementClient, err := c.NewManagementClient()
	if err != nil {
		return nil, nil, err
	}
	resolvedTeam, err := ResolveTeam(c.Context, managementClient.API(), team)
	if err != nil {
		return nil, nil, err
	}
	if resolvedTeam != "" {
		teamID = &resolvedTeam
	}
	return managementClient.Drives(), teamID, nil
}

// NewSandboxClient creates the high-level sandbox client. Sandbox tokens are
// minted through the auth store's management client, so API keys and OAuth
// logins both work, and cached across invocations. The team argument is a team name or ID, resolved like
// every other command's --team; the resolved ID is also returned, nil when no
// team was given, for calls through the client's generated API.
func (c *CommandContext) NewSandboxClient(team string) (client *sandbox.Client, teamID *string, err error) {
	remote, err := c.authInfo.Remote()
	if err != nil {
		return nil, nil, err
	}
	managementClient, err := c.NewManagementClient()
	if err != nil {
		return nil, nil, err
	}
	resolvedTeam, err := ResolveTeam(c.Context, managementClient.API(), team)
	if err != nil {
		return nil, nil, err
	}
	tokenProvider, err := sandboxTokenProvider(c, managementClient)
	if err != nil {
		return nil, nil, err
	}
	// The sandbox planes get the plain HTTP client: the auth transport would
	// overwrite the sandbox token with the management credential.
	client, err = sandbox.NewClient(sandbox.ClientOptions{
		TokenProvider: tokenProvider,
		TeamID:        resolvedTeam,
		BaseURL:       remote.ManagementURL(),
		HTTPClient:    c.httpClient(),
	})
	if err != nil {
		return nil, nil, err
	}
	if resolvedTeam != "" {
		teamID = &resolvedTeam
	}
	return client, teamID, nil
}

// NewManagementClientWithAuth creates a management API client against mgmtURL
// with a specific auth header. Used during login to validate a credential
// before storing it, before any profile exists.
func (c *CommandContext) NewManagementClientWithAuth(mgmtURL, authHeader string) (*client.ManagementClient, error) {
	return client.NewManagementClient(client.ManagementClientOptions{
		BaseURL:   mgmtURL,
		DeferAuth: true,
		HTTPClient: &staticAuthClient{
			header: authHeader,
			base:   c.httpClient(),
		},
	})
}

// NewInferenceClient creates an inference API client that resolves
// credentials via the auth store.
func (c *CommandContext) NewInferenceClient(flags cmd.InferenceClientFlags) (*client.InferenceClient, error) {
	transport, remote, err := c.AuthTransport()
	if err != nil {
		return nil, err
	}
	baseURL, err := remote.InferenceBaseURL(flags.ModelID, flags.ChainID, flags.Environment)
	if err != nil {
		return nil, err
	}
	hostHeader, hostOverride, err := remote.InferenceHostHeader(flags.ModelID, flags.ChainID, flags.Environment)
	if err != nil {
		return nil, err
	}
	opts := client.InferenceClientOptions{
		BaseURL:    baseURL,
		DeferAuth:  true,
		HTTPClient: transport,
	}
	if hostOverride {
		opts.HTTPClient = &hostHeaderClient{host: hostHeader, base: transport}
	}
	return client.NewInferenceClient(opts)
}

func (c *CommandContext) httpClient() *http.Client {
	if cl, ok := c.Value(httpClientKey{}).(*http.Client); ok {
		return cl
	}
	return client.NewDefaultHTTPClient()
}

type httpClientKey struct{}

type promptAnswersKey struct{}

func WithPromptAnswers(ctx context.Context, answers ...string) context.Context {
	return context.WithValue(ctx, promptAnswersKey{}, &answers)
}

func (c *CommandContext) promptAnswers() (*[]string, bool) {
	if c.Context == nil {
		return nil, false
	}
	answers, ok := c.Value(promptAnswersKey{}).(*[]string)
	return answers, ok
}

// WithHTTPClient returns a context that overrides the HTTP client used by
// CommandContext and therefore all SDK clients created from it.
func WithHTTPClient(ctx context.Context, c *http.Client) context.Context {
	return context.WithValue(ctx, httpClientKey{}, c)
}

// Now returns the current wall-clock time, honoring any override installed
// via WithNow. Used by command runners for any "now" calculation so tests
// can pin the clock.
func (c *CommandContext) Now() time.Time {
	if fn, ok := c.Value(nowKey{}).(func() time.Time); ok {
		return fn()
	}
	return time.Now()
}

// Sleep pauses for d, honoring any override installed via WithSleep and
// returning early with ctx.Err() if the context is cancelled.
func (c *CommandContext) Sleep(d time.Duration) error {
	if fn, ok := c.Value(sleepKey{}).(func(context.Context, time.Duration) error); ok {
		return fn(c, d)
	}
	select {
	case <-c.Done():
		return c.Err()
	case <-time.After(d):
		return nil
	}
}

// NewTicker returns periodic ticks and a cleanup function. WithTicker can
// replace the timer in tests while keeping command invocation unchanged.
func (c *CommandContext) NewTicker(interval time.Duration) (<-chan time.Time, func()) {
	if fn, ok := c.Value(tickerKey{}).(func(time.Duration) (<-chan time.Time, func())); ok {
		return fn(interval)
	}
	ticker := time.NewTicker(interval)
	return ticker.C, ticker.Stop
}

type tickerKey struct{}

// WithTicker overrides CommandContext.NewTicker so tests can trigger ticks
// without waiting for wall-clock intervals. The returned channel must remain
// open until cleanup; cleanup must stop the tick source without closing it.
func WithTicker(ctx context.Context, fn func(time.Duration) (<-chan time.Time, func())) context.Context {
	return context.WithValue(ctx, tickerKey{}, fn)
}

type nowKey struct{}
type sleepKey struct{}
type terminalWidthKey struct{}

// WithTerminalWidth returns a context that makes CommandContext.TerminalWidth
// report stdout as a terminal of the given width. Intended for tests of
// output that only a terminal gets, such as charts.
func WithTerminalWidth(ctx context.Context, width int) context.Context {
	return context.WithValue(ctx, terminalWidthKey{}, width)
}

// WithNow returns a context that pins CommandContext.Now to fn. Intended for
// tests; production code uses time.Now via the default path.
func WithNow(ctx context.Context, fn func() time.Time) context.Context {
	return context.WithValue(ctx, nowKey{}, fn)
}

// WithSleep returns a context that intercepts CommandContext.Sleep with fn.
// Intended for tests so polling loops complete instantly.
func WithSleep(ctx context.Context, fn func(context.Context, time.Duration) error) context.Context {
	return context.WithValue(ctx, sleepKey{}, fn)
}

// S3APIClientFactory builds an S3 client from a fully-populated aws.Config
// (region + credentials). Tests can inject a fake to capture upload calls.
type S3APIClientFactory func(aws.Config) transfermanager.S3APIClient

type s3FactoryKey struct{}

// WithS3APIClientFactory returns a context that overrides how
// CommandContext.NewS3APIClient builds the S3 client used for archive uploads.
func WithS3APIClientFactory(ctx context.Context, f S3APIClientFactory) context.Context {
	return context.WithValue(ctx, s3FactoryKey{}, f)
}

// newS3APIClient builds the S3 client used for archive uploads. The default
// is s3.NewFromConfig; tests can substitute a fake via WithS3APIClientFactory.
func (c *CommandContext) newS3APIClient(cfg aws.Config) transfermanager.S3APIClient {
	if f, ok := c.Value(s3FactoryKey{}).(S3APIClientFactory); ok {
		return f(cfg)
	}
	return s3.NewFromConfig(cfg)
}

// VolumeTransfer reaches a volume's contents: the bytes of a version and the
// manifest describing its file tree. Satisfied by the management client, and
// an interface so tests can substitute a fake rather than speak the volume
// service's protocol.
type VolumeTransfer interface {
	PushVolume(context.Context, client.PushVolumeOptions) (*client.PushVolumeResult, error)
	PullVolume(context.Context, client.PullVolumeOptions) (*client.PullVolumeResult, error)
	FetchVolumeManifest(
		context.Context, client.FetchVolumeManifestOptions,
	) (*client.VolumeManifest, error)
}

type volumeTransferKey struct{}

// WithVolumeTransfer returns a context that overrides what reaches volume
// contents. Intended for tests.
func WithVolumeTransfer(ctx context.Context, t VolumeTransfer) context.Context {
	return context.WithValue(ctx, volumeTransferKey{}, t)
}

// NewVolumeTransfer returns what reaches volume contents, honoring any
// override installed via [WithVolumeTransfer].
func (c *CommandContext) NewVolumeTransfer() (VolumeTransfer, error) {
	if t, ok := c.Value(volumeTransferKey{}).(VolumeTransfer); ok {
		return t, nil
	}
	return c.NewManagementClient()
}

// Execer looks up and runs external commands. The default uses os/exec; tests
// inject a fake via WithExecer to avoid spawning real processes.
type Execer interface {
	// LookPath reports whether name is an executable on PATH, like exec.LookPath.
	LookPath(name string) (string, error)
	// Exec runs cmd (already built via exec.CommandContext, so it carries the
	// command context and wired stdio/env) and returns an [ErrSubprocess] on a
	// non-zero exit so the inner exit code propagates.
	Exec(cmd *exec.Cmd) error
}

// defaultExecer is the production [Execer] backed by os/exec.
type defaultExecer struct{}

func (defaultExecer) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (defaultExecer) Exec(cmd *exec.Cmd) error {
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &ErrSubprocess{Err: err, Code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

type execerKey struct{}

// WithExecer returns a context that overrides the [Execer] used by
// CommandContext to look up and run external commands. Intended for tests.
func WithExecer(ctx context.Context, e Execer) context.Context {
	return context.WithValue(ctx, execerKey{}, e)
}

// Execer returns the [Execer] used to run external commands, honoring any
// override installed via [WithExecer].
func (c *CommandContext) Execer() Execer {
	if e, ok := c.Value(execerKey{}).(Execer); ok {
		return e
	}
	return defaultExecer{}
}

// staticAuthClient is an HTTP client that sets a fixed Authorization header.
type staticAuthClient struct {
	header string
	base   *http.Client
}

func (c *staticAuthClient) Do(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", c.header)
	return c.base.Do(req)
}

// hostHeaderClient wraps an HTTP client to force a specific Host header on
// outgoing requests. Used when the remote requires a Host header that does
// not match the request URL's host.
type hostHeaderClient struct {
	host string
	base interface {
		Do(*http.Request) (*http.Response, error)
	}
}

func (c *hostHeaderClient) Do(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Host = c.host
	return c.base.Do(req)
}

// authInfo lazily resolves and caches the remote and auth session for one
// invocation. Because the selected profile carries the remote URL, both are
// resolved together by resolve (guarded by once). The remote and session
// fields are caches; callers use the Remote and Session accessors.
type authInfo struct {
	profileFlag    string
	defaultProfile string
	// selectProfile, when set, picks a profile when explicit profile selection
	// is required and nothing selected one. See
	// [CommandContext.selectExplicitProfile].
	selectProfile func(error) (string, error)

	once    sync.Once
	err     error
	remote  *Remote
	session *auth.Session

	wifOnce  sync.Once
	wifErr   error
	wifCreds *client.WorkloadIdentityCredentials
}

// workloadIdentityCredentials returns the invocation's workload identity
// credentials, built once so every client shares one cached access token.
func (a *authInfo) workloadIdentityCredentials(httpClient *http.Client) (*client.WorkloadIdentityCredentials, error) {
	if err := a.resolve(); err != nil {
		return nil, err
	}
	a.wifOnce.Do(func() {
		a.wifCreds, a.wifErr = a.session.NewWorkloadIdentityCredentials(a.remote.ManagementURL(), httpClient)
	})
	return a.wifCreds, a.wifErr
}

func (a *authInfo) resolve() error {
	a.once.Do(func() {
		a.session, a.err = auth.ResolveSession(a.profileFlag, a.defaultProfile)
		if a.err != nil && a.selectProfile != nil {
			var name string
			if name, a.err = a.selectProfile(a.err); a.err == nil {
				a.session, a.err = auth.ResolveSession(name, "")
			}
		}
		if a.err != nil {
			return
		}
		a.remote, a.err = NewRemote(a.session.RemoteURL())
	})
	return a.err
}

// Reset forgets the resolved session and remote, so the next use resolves them
// again. For a command that changes the stored profiles partway through.
func (a *authInfo) Reset() {
	a.once = sync.Once{}
	a.err, a.remote, a.session = nil, nil, nil
}

// Remote returns the remote for this invocation, derived from the selected
// profile (or ephemeral env credentials, or the default).
func (a *authInfo) Remote() (*Remote, error) {
	if err := a.resolve(); err != nil {
		return nil, err
	}
	return a.remote, nil
}

// Session returns the auth session for this invocation.
func (a *authInfo) Session() (*auth.Session, error) {
	if err := a.resolve(); err != nil {
		return nil, err
	}
	return a.session, nil
}
