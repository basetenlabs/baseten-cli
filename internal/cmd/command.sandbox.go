package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/auth"
	"github.com/basetenlabs/baseten-cli/internal/sandboxconnect"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/basetenlabs/baseten-go/client/sandboxapi"
	"github.com/basetenlabs/baseten-go/sandbox"
	"golang.org/x/term"
)

func init() {
	Register("sandbox list", commandSandboxList)
	Register("sandbox describe", commandSandboxDescribe)
	Register("sandbox create", commandSandboxCreate)
	Register("sandbox update", commandSandboxUpdate)
	Register("sandbox delete", commandSandboxDelete)
	Register("sandbox exec", commandSandboxExec)
	Register("sandbox connect", commandSandboxConnect)
}

func commandSandboxList(ctx *CommandContext, flags *cmd.SandboxListFlags) error {
	client, teamID, err := ctx.NewSandboxClient(flags.Team)
	if err != nil {
		return err
	}
	params := managementapi.ListSandboxesParams{TeamId: teamID}
	if flags.Query != "" {
		params.Q = &flags.Query
	}
	if len(flags.Status) > 0 {
		statuses := make([]string, 0, len(flags.Status))
		for _, status := range flags.Status {
			statuses = append(statuses, enumToAPIValue(status))
		}
		params.Status = &statuses
	}
	items, truncated, err := sandboxCollectPages(flags.Limit, func(cursor *string, pageLimit int) ([]managementapi.Sandbox, managementapi.SandboxApiPagination, error) {
		params.Cursor, params.Limit = cursor, &pageLimit
		page, err := client.API().ListSandboxes(ctx, params)
		if err != nil {
			return nil, managementapi.SandboxApiPagination{}, err
		}
		return page.Items, page.Pagination, nil
	})
	if err != nil {
		return fmt.Errorf("listing sandboxes: %w", err)
	}
	if truncated {
		ctx.Logf("Reached the --limit of %d; more exist. Increase --limit or use --limit 0 for no limit.\n", flags.Limit)
	}

	if ctx.JSON {
		ctx.OutputJSON(cmd.SandboxList{Items: normalizeJSONSlice(items)})
		return nil
	}
	if len(items) == 0 {
		ctx.LogLine("No sandboxes found.")
		return nil
	}
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, []string{deref(item.Name), string(item.Status), deref(item.Region), sandboxFormatTime(item.CreatedAt)})
	}
	ctx.OutputTable(TableOutput{
		Headers: []string{"NAME", "STATUS", "REGION", "CREATED"},
		Rows:    rows,
	})
	return nil
}

// sandboxListPageSize is the most items asked for per page, the sandbox API's
// largest page.
const sandboxListPageSize = 100

// sandboxCollectPages collects a sandbox API listing page by page through
// fetch, until limit items (0 for no limit) or the last page, and reports
// whether the limit left items out. fetch gets the cursor of the page to get,
// nil for the first, and the most items to return.
func sandboxCollectPages[T any](limit int, fetch func(cursor *string, pageLimit int) ([]T, managementapi.SandboxApiPagination, error)) ([]T, bool, error) {
	if limit < 0 {
		return nil, false, cmd.NewErrUsagef("--limit must be zero (no limit) or a positive number")
	}
	var items []T
	var cursor *string
	seen := map[string]bool{}
	for {
		pageLimit := sandboxListPageSize
		if limit > 0 {
			pageLimit = min(pageLimit, limit-len(items))
		}
		page, pagination, err := fetch(cursor, pageLimit)
		if err != nil {
			return nil, false, err
		}
		items = append(items, page...)
		more := pagination.HasMore && pagination.Cursor != nil
		if limit > 0 && len(items) >= limit {
			return items[:limit], more || len(items) > limit, nil
		} else if !more {
			return items, false, nil
		}
		// A repeated cursor would page forever.
		if seen[*pagination.Cursor] {
			return nil, false, fmt.Errorf("the server returned the cursor %q twice", *pagination.Cursor)
		}
		seen[*pagination.Cursor] = true
		cursor = pagination.Cursor
	}
}

func commandSandboxDescribe(ctx *CommandContext, flags *cmd.SandboxDescribeFlags) error {
	client, teamID, err := ctx.NewSandboxClient(flags.Team)
	if err != nil {
		return err
	}
	record, err := client.API().GetSandbox(ctx, flags.Name, managementapi.GetSandboxParams{TeamId: teamID})
	if err != nil {
		return fmt.Errorf("describing sandbox %s: %w", flags.Name, err)
	}
	sandboxOutputRecord(ctx, record)
	return nil
}

func commandSandboxCreate(ctx *CommandContext, flags *cmd.SandboxCreateFlags) error {
	envs, err := sandboxParseEnvs(flags.SandboxEnvFlags)
	if err != nil {
		return err
	}
	labels, err := sandboxParseKeyValues("label", flags.Label)
	if err != nil {
		return err
	}
	volumes, err := sandboxParseVolumes(flags.Volume)
	if err != nil {
		return err
	}
	lifecycle, err := sandboxLifecycle(flags.SandboxLifecycleFlags)
	if err != nil {
		return err
	}
	client, teamID, err := ctx.NewSandboxClient(flags.Team)
	if err != nil {
		return err
	}
	request := managementapi.CreateSandboxRequest{
		Volumes:   volumes,
		Name:      sandboxOptionalString(flags.Name),
		Region:    sandboxOptionalString(flags.Region),
		Image:     sandboxOptionalString(flags.Image),
		Envs:      envs,
		Lifecycle: lifecycle,
	}
	if flags.IfNotExists {
		request.CreateIfNotExists = &flags.IfNotExists
	}
	// Sent whenever passed, 0 included, so the server rejects what was typed
	// rather than applying its default.
	if ctx.Command.Flags().Changed("memory") {
		request.Memory = &flags.Memory
	}
	if ctx.Command.Flags().Changed("cpu") {
		request.Cpu = &flags.CPU
	}
	if ctx.Command.Flags().Changed("filesystem-max-memory-usage") {
		// The API takes a number of Mi or a percentage/size string, so a bare
		// integer is sent as the number and anything else as the string.
		var usage managementapi.SandboxFilesystem_MaxMemoryUsage
		var err error
		if mi, atoiErr := strconv.Atoi(flags.FileSystemMaxMemoryUsage); atoiErr == nil {
			err = usage.FromSandboxFilesystemMaxMemoryUsage1(mi)
		} else {
			err = usage.FromSandboxFilesystemMaxMemoryUsage0(flags.FileSystemMaxMemoryUsage)
		}
		if err != nil {
			return fmt.Errorf("encoding --filesystem-max-memory-usage: %w", err)
		}
		request.Filesystem = &managementapi.SandboxFilesystem{MaxMemoryUsage: &usage}
	}
	if labels != nil {
		sandboxLabels := managementapi.SandboxMetadataLabels(labels)
		request.Labels = &sandboxLabels
	}
	record, err := client.API().CreateSandbox(ctx, managementapi.CreateSandboxParams{TeamId: teamID}, request)
	if err != nil {
		return fmt.Errorf("creating sandbox: %w", err)
	}
	sandboxOutputRecord(ctx, record)
	return nil
}

func commandSandboxUpdate(ctx *CommandContext, flags *cmd.SandboxUpdateFlags) error {
	if flags.ClearLabels && len(flags.Label) > 0 {
		return cmd.NewErrUsagef("--label and --clear-labels cannot be combined")
	}
	envs, err := sandboxParseEnvs(flags.SandboxEnvFlags)
	if err != nil {
		return err
	}
	labels, err := sandboxParseKeyValues("label", flags.Label)
	if err != nil {
		return err
	}
	// An empty map is sent, not left out, so the server removes every label.
	if flags.ClearLabels {
		labels = map[string]string{}
	}
	lifecycle, err := sandboxLifecycle(flags.SandboxLifecycleFlags)
	if err != nil {
		return err
	}
	client, teamID, err := ctx.NewSandboxClient(flags.Team)
	if err != nil {
		return err
	}
	request := managementapi.UpdateSandboxRequest{Envs: envs, Lifecycle: lifecycle}
	if labels != nil {
		sandboxLabels := managementapi.SandboxMetadataLabels(labels)
		request.Labels = &sandboxLabels
	}
	record, err := client.API().UpdateSandbox(ctx, flags.Name, managementapi.UpdateSandboxParams{TeamId: teamID}, request)
	if err != nil {
		return fmt.Errorf("updating sandbox %s: %w", flags.Name, err)
	}
	sandboxOutputRecord(ctx, record)
	return nil
}

func commandSandboxDelete(ctx *CommandContext, flags *cmd.SandboxDeleteFlags) error {
	if !flags.Yes {
		if err := ctx.ConfirmYesNo(fmt.Sprintf("Delete sandbox %s and everything in it? This cannot be undone.", flags.Name)); err != nil {
			return err
		}
	}
	client, teamID, err := ctx.NewSandboxClient(flags.Team)
	if err != nil {
		return err
	}
	record, err := client.API().DeleteSandbox(ctx, flags.Name, managementapi.DeleteSandboxParams{TeamId: teamID})
	if err != nil {
		return fmt.Errorf("deleting sandbox %s: %w", flags.Name, err)
	}
	if ctx.JSON {
		ctx.OutputJSON(record)
		return nil
	}
	ctx.Logf("Deleting sandbox %s.\n", flags.Name)
	return nil
}

func commandSandboxExec(ctx *CommandContext, flags *cmd.SandboxExecFlags) error {
	commandLine, err := sandboxCommandLine(ctx.Args)
	if err != nil {
		return err
	}
	options, err := sandboxProcessOptions(commandLine, flags.SandboxProcessOptionFlags)
	if err != nil {
		return err
	}
	instance, err := sandboxInstance(ctx, flags.SandboxRefFlags)
	if err != nil {
		return err
	}
	process := instance.Process()

	// Stdin can only be written once the process exists, and a streamed exec
	// yields nothing until the process writes, so with stdin the process is
	// started, then its stdin written while its output is followed, then
	// waited for: what 'process start' and 'process wait' do.
	if flags.Stdin {
		options.Stdin = true
		started, err := process.Exec(ctx, options)
		if err != nil {
			return fmt.Errorf("running command in sandbox %s: %w", flags.Name, err)
		}
		pid := started.PID
		// Following and waiting end early, with the copy's error, if copying
		// stdin fails while the process still runs, since it may be waiting for
		// the rest of its input. A process that exited without reading all of
		// it fails the copy without being the command's failure.
		waitCtx, cancelWait := context.WithCancelCause(ctx)
		defer cancelWait(nil)
		// The copy's error ended following or waiting, rather than the command
		// being interrupted.
		copyFailed := func() error {
			if waitCtx.Err() != nil && ctx.Err() == nil {
				return context.Cause(waitCtx)
			}
			return nil
		}
		// Copies stdin in chunks, closing the process's stdin at end of input.
		go func() {
			copyErr := func() error {
				buf := make([]byte, 64*1024)
				for {
					n, readErr := ctx.Stdin.Read(buf)
					if n > 0 {
						if err := process.WriteStdin(ctx, sandbox.ProcessWriteStdinOptions{Identifier: pid, Data: slices.Clone(buf[:n])}); err != nil {
							return err
						}
					}
					if errors.Is(readErr, io.EOF) {
						return process.CloseStdin(ctx, sandbox.ProcessCloseStdinOptions{Identifier: pid})
					} else if readErr != nil {
						return readErr
					}
				}
			}()
			if copyErr == nil {
				return
			}
			if info, err := process.Get(ctx, sandbox.ProcessGetOptions{Identifier: pid}); err == nil && info.Status != sandbox.ProcessStatusRunning {
				return
			}
			cancelWait(fmt.Errorf("writing stdin to sandbox %s: %w", flags.Name, copyErr))
		}()
		if !ctx.JSON {
			for line, err := range process.StreamLogs(waitCtx, sandbox.ProcessStreamLogsOptions{Identifier: pid}) {
				if err != nil {
					if copyErr := copyFailed(); copyErr != nil {
						return copyErr
					}
					return fmt.Errorf("running command in sandbox %s: %w", flags.Name, err)
				}
				if line.TextStream == sandbox.ProcessStreamStderr {
					ctx.LogLine(line.Text)
				} else {
					ctx.OutputLine(line.Text)
				}
			}
		}
		finished, err := process.Wait(waitCtx, sandbox.ProcessWaitOptions{Identifier: pid, Timeout: -1})
		if err != nil {
			if copyErr := copyFailed(); copyErr != nil {
				return copyErr
			}
			return fmt.Errorf("running command in sandbox %s: %w", flags.Name, err)
		}
		if ctx.JSON {
			ctx.OutputJSON(sandboxProcessResponseFromInfo(*finished))
			ctx.SuppressJSONError()
		}
		return sandboxProcessExitError(*finished)
	}

	if ctx.JSON {
		// Exec is never retried, so the generated client loses nothing, and
		// its record is the API's own.
		waitForCompletion := true
		request := sandboxapi.ProcessRequest{
			Command:           options.Command,
			WorkingDir:        sandboxOptionalString(options.WorkingDir),
			Name:              sandboxOptionalString(options.Name),
			WaitForCompletion: &waitForCompletion,
		}
		if len(options.Env) > 0 {
			request.Env = &options.Env
		}
		if options.Timeout > 0 {
			// Whole seconds, rounded up so a sub-second timeout is not none.
			seconds := int((options.Timeout + time.Second - 1) / time.Second)
			request.Timeout = &seconds
		}
		finished, err := instance.API().PostProcess(ctx, request)
		if err != nil {
			return fmt.Errorf("running command in sandbox %s: %w", flags.Name, err)
		}
		ctx.OutputJSON(finished)
		if finished.ExitCode != 0 {
			ctx.SuppressJSONError()
			return &ErrSubprocess{Err: fmt.Errorf("command exited with code %d", finished.ExitCode), Code: finished.ExitCode}
		}
		return nil
	}

	var finished *sandbox.ProcessInfo
	for event, err := range process.ExecStream(ctx, sandbox.ProcessExecStreamOptions{
		Command:    options.Command,
		Env:        options.Env,
		WorkingDir: options.WorkingDir,
		Name:       options.Name,
		Timeout:    options.Timeout,
	}) {
		if err != nil {
			return fmt.Errorf("running command in sandbox %s: %w", flags.Name, err)
		}
		switch {
		case event.Exit != nil:
			finished = event.Exit
		case event.TextStream == sandbox.ProcessStreamStderr:
			ctx.Log(event.Text)
		default:
			ctx.Output(event.Text)
		}
	}
	if finished == nil {
		return fmt.Errorf("running command in sandbox %s: the output ended without the process's exit", flags.Name)
	}
	return sandboxProcessExitError(*finished)
}

func commandSandboxConnect(ctx *CommandContext, flags *cmd.SandboxConnectFlags) error {
	if err := sandboxConnectTerminal(ctx, flags.SandboxRefFlags, ""); err != nil {
		return err
	}
	ctx.Logf("\nDisconnected from sandbox %s.\n", flags.Name)
	return nil
}

// sandboxConnectTerminal opens an interactive terminal to a sandbox's shell,
// sending firstInput to the shell once connected, before the local keyboard.
// It takes over the terminal, reading keys from stdin and drawing to stdout.
type sandboxAPI interface {
	GetSandbox(ctx context.Context, sandboxName string, params managementapi.GetSandboxParams) (*managementapi.Sandbox, error)
}

func sandboxExistsInTeam(ctx context.Context, api sandboxAPI, teamID *string, sandboxName string) (bool, error) {
	_, err := api.GetSandbox(ctx, sandboxName, managementapi.GetSandboxParams{TeamId: teamID})
	if err == nil {
		return true, nil
	}
	var responseErr *managementapi.ResponseError
	if errors.As(err, &responseErr) && responseErr.StatusCode == 404 {
		return false, nil
	}
	return false, err
}

func sandboxConnectTerminal(ctx *CommandContext, ref cmd.SandboxRefFlags, firstInput string) error {
	// Checked before anything is sent: the session takes over the terminal,
	// reading keys from stdin and drawing to stdout.
	if !stdinStdoutAreTerminals(ctx) {
		return cmd.NewErrUsagef("connect requires an interactive terminal for both input and output")
	}
	stdin := ctx.Stdin.(*os.File)
	stdout := ctx.Stdout.(*os.File)
	instance, err := sandboxInstance(ctx, ref)
	if err != nil {
		return err
	}
	// The terminal endpoint reads the sandbox token from its URL, so connect
	// gets its own. A reconnection after a long hibernation may get a new one.
	managementClient, err := ctx.NewManagementClient()
	if err != nil {
		return err
	}
	tokenProvider, err := sandboxTokenProvider(ctx, managementClient)
	if err != nil {
		return err
	}
	_, sandboxTeamID, err := ctx.NewSandboxClient(ref.Team)
	if err != nil {
		return err
	}
	sandboxExists := func(ctx context.Context) (bool, error) {
		return sandboxExistsInTeam(ctx, managementClient.API(), sandboxTeamID, ref.Name)
	}
	terminalInput := io.Reader(stdin)
	if firstInput != "" {
		terminalInput = io.MultiReader(strings.NewReader(firstInput), stdin)
	}
	ctx.Logf("Connecting to sandbox %s. Exit the shell or press Ctrl+D to disconnect.\n\n", ref.Name)
	terminal, err := sandboxconnect.Dial(ctx, sandboxconnect.DialOptions{
		SandboxURL: instance.URL(),
		NewToken:   tokenProvider,
		Exists:     sandboxExists,
		Input:      terminalInput,
		Output:     stdout,
		Errors:     ctx.Stderr,
		Terminal:   sandboxconnect.NewOSTerminal(stdin, stdout),
	})
	if err != nil {
		return err
	}
	connectErr := terminal.Run(ctx)
	// A dropped transport kills tmux's client before it can disable mouse
	// reporting and leave the alternate screen, leaving the local terminal
	// scrolling through prompt history instead of the pane; restore locally.
	io.WriteString(stdout, "\x1b[?1049l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1015l\x1b[?1006l\x1b[?25h\x1b[0m")
	return connectErr
}

// sandboxInstance gets a handle to work in a sandbox.
func sandboxInstance(ctx *CommandContext, ref cmd.SandboxRefFlags) (*sandbox.Sandbox, error) {
	client, _, err := ctx.NewSandboxClient(ref.Team)
	if err != nil {
		return nil, err
	}
	instance, err := client.Get(ctx, sandbox.GetOptions{Name: ref.Name})
	if err != nil {
		return nil, fmt.Errorf("getting sandbox %s: %w", ref.Name, err)
	}
	return instance, nil
}

// sandboxTokenExpiryLeeway is how long before its stated expiry a cached token
// is treated as expired, the same as baseten-go's for the tokens it caches.
const sandboxTokenExpiryLeeway = 60 * time.Second

// sandboxTokenProvider returns a provider of sandbox tokens minted through
// managementClient. A token is cached in memory for this process and, unless
// the session rules it out, in the auth store across invocations, so each
// command does not wait on a mint.
// Temporary, until the sandbox APIs accept other credentials.
func sandboxTokenProvider(ctx *CommandContext, managementClient *client.ManagementClient) (sandbox.TokenProvider, error) {
	remote, err := ctx.authInfo.Remote()
	if err != nil {
		return nil, err
	}
	session, err := ctx.authInfo.Session()
	if err != nil {
		return nil, err
	}
	store, err := NewAuthStore(false)
	if err != nil {
		return nil, err
	}
	scope := auth.SandboxTokenScope{ManagementURL: remote.ManagementURL(), Identity: session.CacheIdentity()}
	persist := session.CachesCapabilityTokens()
	var mu sync.Mutex
	var current *auth.SandboxToken
	return func(tokenCtx context.Context, opts sandbox.TokenProviderOptions) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		// A revoked token is skipped in both layers; the mint replacing it
		// overwrites the stored one.
		usable := func(token *auth.SandboxToken) bool {
			return token != nil && token.Token != opts.RevokedToken &&
				time.Now().Before(token.ExpiresAt.Add(-sandboxTokenExpiryLeeway))
		}
		if usable(current) {
			return current.Token, nil
		}
		if persist {
			stored, err := store.GetSandboxToken(tokenCtx, scope)
			if err != nil {
				return "", err
			}
			if usable(stored) {
				current = stored
				return current.Token, nil
			}
		}
		minted, err := managementClient.API().PostToken(tokenCtx, managementapi.CreateTokenRequest{
			Scopes: []managementapi.TokenScope{managementapi.TokenScope_sandboxes},
		})
		if err != nil {
			return "", err
		}
		current = &auth.SandboxToken{Token: minted.Token, ExpiresAt: minted.ExpiresAt}
		if !persist {
			return current.Token, nil
		}
		if err := store.SetSandboxToken(tokenCtx, scope, *current); err != nil {
			return "", err
		}
		return current.Token, nil
	}, nil
}

// sandboxCommandLine joins the arguments after -- into one shell command
// line: one argument as is, several quoted so each stays one argument.
func sandboxCommandLine(args []string) (string, error) {
	if len(args) == 0 {
		return "", cmd.NewErrUsagef("a command is required after --")
	} else if len(args) == 1 {
		return args[0], nil
	}
	quoted := make([]string, 0, len(args))
	for _, arg := range args {
		quoted = append(quoted, sandboxShellQuote(arg))
	}
	return strings.Join(quoted, " "), nil
}

// stdinStdoutAreTerminals reports whether this process can take over the
// terminal, reading keys from stdin and drawing to stdout.
func stdinStdoutAreTerminals(ctx *CommandContext) bool {
	_, stdinIsFile := ctx.Stdin.(*os.File)
	stdout, stdoutIsFile := ctx.Stdout.(*os.File)
	return ctx.IsInteractive() && stdinIsFile && stdoutIsFile && term.IsTerminal(int(stdout.Fd()))
}

// sandboxShellQuote quotes one argument for a POSIX shell, unless it has
// nothing the shell would interpret.
func sandboxShellQuote(arg string) string {
	if arg == "" || strings.IndexFunc(arg, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_/.=:@%+,", r))
	}) >= 0 {
		return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	return arg
}

// sandboxProcessOptions builds the SDK options for a command that 'sandbox
// exec' or 'sandbox process start' runs.
func sandboxProcessOptions(commandLine string, flags cmd.SandboxProcessOptionFlags) (sandbox.ProcessExecOptions, error) {
	env, err := sandboxParseKeyValues("env", flags.Env)
	if err != nil {
		return sandbox.ProcessExecOptions{}, err
	}
	if flags.Timeout < 0 {
		return sandbox.ProcessExecOptions{}, cmd.NewErrUsagef("--timeout must be positive")
	}
	return sandbox.ProcessExecOptions{
		Command:    commandLine,
		Env:        env,
		WorkingDir: flags.WorkingDir,
		Name:       flags.ProcessName,
		Timeout:    flags.Timeout,
	}, nil
}

// sandboxProcessExitError is the error for a process that exited with a
// failure, whose exit code becomes the CLI's.
func sandboxProcessExitError(info sandbox.ProcessInfo) error {
	if info.ExitCode == 0 {
		return nil
	}
	return &ErrSubprocess{Err: fmt.Errorf("command exited with code %d", info.ExitCode), Code: info.ExitCode}
}

func sandboxOutputRecord(ctx *CommandContext, record *managementapi.Sandbox) {
	if ctx.JSON {
		ctx.OutputJSON(record)
		return
	}
	ctx.Outputf("Name:         %s\n", deref(record.Name))
	ctx.Outputf("Status:       %s\n", record.Status)
	sandboxOutputField(ctx, "URL:          ", deref(record.Url))
	sandboxOutputField(ctx, "Image:        ", deref(record.Image))
	if record.Memory != nil {
		ctx.Outputf("Memory:       %d MB\n", *record.Memory)
	}
	if record.Cpu != nil {
		ctx.Outputf("CPU:          %d vCPU\n", *record.Cpu)
	}
	if record.Filesystem != nil && record.Filesystem.MaxMemoryUsage != nil {
		if usage, err := record.Filesystem.MaxMemoryUsage.AsSandboxFilesystemMaxMemoryUsage0(); err == nil {
			ctx.Outputf("FS mem usage: %s\n", usage)
		} else if mi, err := record.Filesystem.MaxMemoryUsage.AsSandboxFilesystemMaxMemoryUsage1(); err == nil {
			ctx.Outputf("FS mem usage: %dMi\n", mi)
		}
	}
	sandboxOutputField(ctx, "Region:       ", deref(record.Region))
	sandboxOutputField(ctx, "External ID:  ", deref(record.ExternalId))
	if record.Labels != nil && len(*record.Labels) > 0 {
		labels := *record.Labels
		pairs := make([]string, 0, len(labels))
		// Sorted, so the same labels always print the same way.
		for _, key := range slices.Sorted(maps.Keys(labels)) {
			pairs = append(pairs, key+"="+labels[key])
		}
		ctx.Outputf("Labels:       %s\n", strings.Join(pairs, ", "))
	}
	if record.Envs != nil && len(*record.Envs) > 0 {
		pairs := make([]string, 0, len(*record.Envs))
		for _, env := range *record.Envs {
			pairs = append(pairs, deref(env.Name)+"="+deref(env.Value))
		}
		slices.Sort(pairs)
		ctx.Outputf("Envs:         %s\n", strings.Join(pairs, ", "))
	}
	if record.Ports != nil && len(*record.Ports) > 0 {
		ports := make([]string, 0, len(*record.Ports))
		for _, port := range *record.Ports {
			ports = append(ports, strconv.Itoa(port.Target))
		}
		ctx.Outputf("Ports:        %s\n", strings.Join(ports, ", "))
	}
	if record.Volumes != nil {
		for _, volume := range *record.Volumes {
			readOnly := ""
			if volume.ReadOnly != nil && *volume.ReadOnly {
				readOnly = " (read-only)"
			}
			ctx.Outputf("Volume:       %s at %s%s\n", volume.Name, volume.MountPath, readOnly)
		}
	}
	sandboxOutputField(ctx, "Created:      ", sandboxFormatTime(record.CreatedAt))
	sandboxOutputField(ctx, "Last used:    ", sandboxFormatTime(record.LastUsedAt))
	if record.ExpiresIn != nil {
		ctx.Outputf("Expires in:   %s\n", time.Duration(*record.ExpiresIn)*time.Second)
	}
	if record.Lifecycle != nil && record.Lifecycle.ExpirationPolicies != nil {
		for _, policy := range *record.Lifecycle.ExpirationPolicies {
			sandboxOutputExpirationPolicy(ctx, policy)
		}
	}
}

// sandboxOutputExpirationPolicy prints one expiration policy line. A type this
// CLI does not know prints by its type name.
func sandboxOutputExpirationPolicy(ctx *CommandContext, policy managementapi.SandboxExpirationPolicy) {
	policyType, _ := policy.Discriminator()
	switch policyType {
	case string(managementapi.SandboxTTLIdleExpirationPolicyType_TTL_IDLE):
		if idle, err := policy.AsSandboxTTLIdleExpirationPolicy(); err == nil {
			ctx.Outputf("Idle TTL:     %s\n", idle.Value)
			return
		}
	case string(managementapi.SandboxTTLMaxAgeExpirationPolicyType_TTL_MAX_AGE):
		if maxAge, err := policy.AsSandboxTTLMaxAgeExpirationPolicy(); err == nil {
			ctx.Outputf("Max age:      %s\n", maxAge.Value)
			return
		}
	case string(managementapi.SandboxDateExpirationPolicyType_DATE):
		if date, err := policy.AsSandboxDateExpirationPolicy(); err == nil {
			ctx.Outputf("Expires at:   %s\n", sandboxFormatTime(&date.Value))
			return
		}
	}
	ctx.Outputf("Expiry:       %s\n", policyType)
}

// sandboxOutputField prints one labeled field, unless its value is empty or
// a placeholder.
func sandboxOutputField(ctx *CommandContext, label, value string) {
	if value != "" && value != "-" {
		ctx.Outputf("%s%s\n", label, value)
	}
}

func sandboxFormatTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// sandboxParseKeyValues turns KEY=VALUE flag repeats into a map, nil when
// there are none, rejecting malformed entries rather than dropping them.
func sandboxParseKeyValues(flagName string, values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	parsed := make(map[string]string, len(values))
	for _, value := range values {
		key, rest, found := strings.Cut(value, "=")
		if !found || key == "" {
			return nil, cmd.NewErrUsagef("--%s must be KEY=VALUE, got %q", flagName, value)
		}
		parsed[key] = rest
	}
	return parsed, nil
}

// sandboxParseVolumes reads --volume NAME:MOUNT_PATH[:ro] values, nil when
// none are passed.
func sandboxParseVolumes(values []string) (*[]managementapi.SandboxVolumeAttachment, error) {
	if len(values) == 0 {
		return nil, nil
	}
	volumes := make([]managementapi.SandboxVolumeAttachment, 0, len(values))
	for _, value := range values {
		// Volume names cannot contain a colon, so the first one ends the name
		// and the path may contain more. A path that itself ends in :ro cannot
		// be expressed, since that suffix always means read-only.
		name, path, found := strings.Cut(value, ":")
		path, readOnly := strings.CutSuffix(path, ":ro")
		if !found || name == "" || path == "" {
			return nil, cmd.NewErrUsagef("--volume must be NAME:MOUNT_PATH or NAME:MOUNT_PATH:ro, got %q", value)
		}
		volume := managementapi.SandboxVolumeAttachment{Name: name, MountPath: path}
		if readOnly {
			volume.ReadOnly = &readOnly
		}
		volumes = append(volumes, volume)
	}
	return &volumes, nil
}

// sandboxParseEnvs builds a sandbox's environment variables, nil when no flag
// sets any. --env leaves secret out, so the server's default, secret, applies.
func sandboxParseEnvs(flags cmd.SandboxEnvFlags) (*[]managementapi.SandboxEnv, error) {
	secret, err := sandboxParseKeyValues("env", flags.Env)
	if err != nil {
		return nil, err
	}
	plain, err := sandboxParseKeyValues("plain-env", flags.PlainEnv)
	if err != nil {
		return nil, err
	}
	if secret == nil && plain == nil {
		return nil, nil
	}
	notSecret := false
	var envs []managementapi.SandboxEnv
	// Sorted, so the same flags always send the same request.
	for _, name := range slices.Sorted(maps.Keys(secret)) {
		envs = append(envs, managementapi.SandboxEnv{Name: &name, Value: new(secret[name])})
	}
	for _, name := range slices.Sorted(maps.Keys(plain)) {
		if _, ok := secret[name]; ok {
			return nil, cmd.NewErrUsagef("environment variable %s is set by both --env and --plain-env", name)
		}
		envs = append(envs, managementapi.SandboxEnv{Name: &name, Value: new(plain[name]), Secret: &notSecret})
	}
	return &envs, nil
}

// sandboxLifecycle builds a sandbox's lifecycle, nil when no flag sets any.
// Every policy deletes, the only action the API has. Durations go out in Go
// syntax, which the server accepts and echoes back as sent.
func sandboxLifecycle(flags cmd.SandboxLifecycleFlags) (*managementapi.SandboxLifecycle, error) {
	var policies []managementapi.SandboxExpirationPolicy
	if flags.IdleTTL != 0 {
		var policy managementapi.SandboxExpirationPolicy
		if err := policy.FromSandboxTTLIdleExpirationPolicy(managementapi.SandboxTTLIdleExpirationPolicy{
			Action: managementapi.SandboxTTLIdleExpirationPolicyAction_DELETE,
			Type:   managementapi.SandboxTTLIdleExpirationPolicyType_TTL_IDLE,
			Value:  flags.IdleTTL.String(),
		}); err != nil {
			return nil, err
		}
		policies = append(policies, policy)
	}
	if flags.MaxAge != 0 {
		var policy managementapi.SandboxExpirationPolicy
		if err := policy.FromSandboxTTLMaxAgeExpirationPolicy(managementapi.SandboxTTLMaxAgeExpirationPolicy{
			Action: managementapi.SandboxTTLMaxAgeExpirationPolicyAction_DELETE,
			Type:   managementapi.SandboxTTLMaxAgeExpirationPolicyType_TTL_MAX_AGE,
			Value:  flags.MaxAge.String(),
		}); err != nil {
			return nil, err
		}
		policies = append(policies, policy)
	}
	if !flags.ExpiresAt.IsZero() {
		var policy managementapi.SandboxExpirationPolicy
		if err := policy.FromSandboxDateExpirationPolicy(managementapi.SandboxDateExpirationPolicy{
			Action: managementapi.SandboxDateExpirationPolicyAction_DELETE,
			Type:   managementapi.SandboxDateExpirationPolicyType_DATE,
			Value:  flags.ExpiresAt,
		}); err != nil {
			return nil, err
		}
		policies = append(policies, policy)
	}
	if len(policies) == 0 && flags.TerminatedRetention == 0 {
		return nil, nil
	}
	var lifecycle managementapi.SandboxLifecycle
	if len(policies) > 0 {
		lifecycle.ExpirationPolicies = &policies
	}
	if flags.TerminatedRetention != 0 {
		lifecycle.TerminatedRetention = new(flags.TerminatedRetention.String())
	}
	return &lifecycle, nil
}

func sandboxOptionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
