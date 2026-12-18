package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/help"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func init() {
	client.SetClientName("baseten-cli")
	client.SetClientVersion(Version)
}

// GetAPIKey returns the Baseten API key from the BASETEN_API_KEY environment
// variable or an ErrUsage if not set.
func GetAPIKey() (string, error) {
	key := os.Getenv("BASETEN_API_KEY")
	if key == "" {
		return "", cmd.NewErrUsagef("BASETEN_API_KEY environment variable is required")
	}
	return key, nil
}

// runner is a registered run function for a command.
type runner struct {
	// func(*CommandContext, *T) error stored as any
	fn       any
	flagType reflect.Type
}

var runners = map[string]runner{}

// Register associates a run function with a command path (e.g. "api management").
// Panics if the path is already registered.
func Register[T any](path string, fn func(*CommandContext, *T) error) {
	if _, ok := runners[path]; ok {
		panic(fmt.Sprintf("runner already registered for %q", path))
	}
	runners[path] = runner{
		fn:       fn,
		flagType: reflect.TypeOf((*T)(nil)).Elem(),
	}
}

// ExecuteOptions configures command execution.
type ExecuteOptions struct {
	Args         []string
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	ExitWithCode func(int)
	// OpenURL overrides the system browser opener.
	OpenURL func(string) error
	// StrictOutputChecks panics on output that is malformed in a way a user
	// would see but the code cannot detect for itself, such as a table row whose
	// cell count does not match its headers. Tests set it; production renders
	// whatever it was given rather than failing a command over its formatting.
	StrictOutputChecks bool
}

func (o *ExecuteOptions) applyDefaults() {
	if o.Args == nil {
		o.Args = os.Args[1:]
	}
	if o.Stdin == nil {
		o.Stdin = os.Stdin
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.OpenURL == nil {
		o.OpenURL = openBrowserURL
	}
	if o.ExitWithCode == nil {
		o.ExitWithCode = os.Exit
	}
}

// Execute builds the Cobra command tree and runs it.
func Execute(ctx context.Context, options ExecuteOptions) error {
	options.applyDefaults()
	root := buildCommand(cmd.Root, "", &options)
	root.SetOut(options.Stdout)
	root.SetErr(options.Stderr)
	root.SetArgs(options.Args)
	root.Version = Version
	root.SetVersionTemplate("{{.Version}}\n")
	root.ResetCommands()
	for _, child := range cmd.Root.Children {
		root.AddCommand(buildCommand(child, "", &options))
	}
	err := help.Execute(ctx, root, help.Options{
		Args:    options.Args,
		Version: Version,
		Signals: []os.Signal{os.Interrupt, syscall.SIGTERM},
		Tree:    cmd.Root,
	})
	if err == nil {
		return nil
	}

	// The invocation was rejected before any runner ran: an unparseable flag,
	// an unknown subcommand, or the wrong argument count. Cobra has already
	// printed the message to stderr, but the failure never passed through a
	// leaf's error handling, so classify it here as the usage error it is and
	// give it the same exit code and envelope a leaf would produce.
	ce := cmd.NewErrUsage(err)
	format := outputFormatFromArgs(options.Args)
	(&CommandContext{
		Stdout:      options.Stdout,
		JSON:        format == "json" || format == "jsonl",
		JSONCompact: format == "jsonl",
	}).writeJSONError(ce, err)
	options.ExitWithCode(int(ce.ExitCode()))
	return err
}

func buildCommand(def cmd.Command, parentPath string, options *ExecuteOptions) *cobra.Command {
	path := def.Name
	if parentPath != "" {
		path = parentPath + " " + def.Name
	}

	use := def.Name
	if def.ArgsUsage != "" {
		use += " " + def.ArgsUsage
	}

	c := &cobra.Command{
		Use:    use,
		Short:  def.Summary,
		Long:   def.Description,
		Hidden: def.Hidden,
	}
	c.InitDefaultHelpFlag()
	if f := c.Flags().Lookup("help"); f != nil {
		f.Usage += " (use --help-output for output details)"
		if f.Annotations == nil {
			f.Annotations = map[string][]string{}
		}
		f.Annotations[cmd.FlagAnnotationGroup] = []string{"common"}
		f.Annotations[cmd.FlagAnnotationGroupPri] = []string{"500"}
	}

	if def.DisableFlagParsing {
		c.DisableFlagParsing = true
		c.Args = cobra.ArbitraryArgs
	} else if def.ExactArgs > 0 {
		c.Args = cobra.ExactArgs(def.ExactArgs)
	} else {
		switch def.MaxArgs {
		case -1:
			c.Args = cobra.ArbitraryArgs
		case 0:
			c.Args = cobra.NoArgs
		default:
			c.Args = cobra.MaximumNArgs(def.MaxArgs)
		}
	}

	if len(def.Children) > 0 {
		if def.Flags != nil {
			panic(fmt.Sprintf("command %q has children and must not have Flags", path))
		}
		if def.Output != nil {
			panic(fmt.Sprintf("command %q has children and must not have Output", path))
		}
		c.Args = cobra.ArbitraryArgs
		c.RunE = func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return c.Help()
			}
			return fmt.Errorf("unknown command %q for %q", args[0], c.CommandPath())
		}
		for _, child := range def.Children {
			c.AddCommand(buildCommand(child, path, options))
		}

		// Hoist shared flags: if all children share an embedded struct,
		// add those flags to the parent so they appear in its help output.
		// These are regular flags (not persistent) because each child binds
		// its own copy — persistent flags would be shadowed and unused.
		// Never required on the parent: the parent only shows help, and a
		// required mark would fail it before help runs. Children still enforce
		// their own.
		if shared := sharedEmbeddedTypes(def.Children); len(shared) > 0 {
			for _, t := range shared {
				metas := cmd.LoadFlagsFromType(t)
				for i := range metas {
					metas[i].Required = false
				}
				bindFlags(c.Flags(), reflect.New(t).Elem(), metas)
			}
		}
	} else if def.Flags == nil {
		panic(fmt.Sprintf("command %q has no children and must have Flags", path))
	} else {
		if def.Output == nil {
			panic(fmt.Sprintf("command %q has no children and must have Output", path))
		}
		validateOutput(path, def)
		flagMetas := def.LoadFlags()
		// Create a fresh instance so repeated Build() calls don't share state.
		flagsPtr := reflect.New(reflect.TypeOf(def.Flags))
		flagsVal := flagsPtr.Elem()
		bindFlags(c.Flags(), flagsVal, flagMetas)
		applyOneofGroups(c, flagMetas)

		r := runners[path]
		streamed := def.Output != nil && def.Output.JSONArrayStreamedBool()
		c.RunE = func(_ *cobra.Command, args []string) error {
			var cmdFlags cmd.CommandFlags
			if f := flagsVal.FieldByName("CommandFlags"); f.IsValid() {
				cmdFlags = f.Interface().(cmd.CommandFlags)
			}
			ctx := &CommandContext{
				Context:      c.Context(),
				Command:      c,
				Args:         args,
				Stdin:        options.Stdin,
				Stdout:       options.Stdout,
				Stderr:       options.Stderr,
				ExitWithCode: options.ExitWithCode,
				OpenURL:      options.OpenURL,
				strictOutput: options.StrictOutputChecks,
				authInfo:     authInfo{profileFlag: cmdFlags.Profile},
				oauthLogins:  def.OAuthLoginsOverride,
			}
			ctx.authInfo.selectProfile = ctx.selectExplicitProfile

			// Resolve --jq and --output, populating ctx.
			var runErr error
			if cmdFlags.JQ != "" {
				outputChanged := c.Flags().Changed("output")
				if outputChanged && (cmdFlags.Output == "text" || cmdFlags.Output == "none") {
					runErr = cmd.NewErrUsagef("--jq cannot be used with --output %s", cmdFlags.Output)
				} else {
					if !outputChanged {
						if streamed {
							cmdFlags.Output = "jsonl"
						} else {
							cmdFlags.Output = "json"
						}
					}
					q, parseErr := gojq.Parse(cmdFlags.JQ)
					if parseErr != nil {
						runErr = fmt.Errorf("invalid jq expression: %w", parseErr)
					} else {
						ctx.JQQuery = q
					}
				}
			}
			ctx.JSON = cmdFlags.Output == "json" || cmdFlags.Output == "jsonl"
			ctx.JSONCompact = cmdFlags.Output == "jsonl"
			ctx.JSONLines = cmdFlags.Output == "jsonl"
			ctx.verbose = cmdFlags.Verbose
			if cmdFlags.Output == "none" {
				ctx.Stdout = io.Discard
			}

			// Run the leaf. Runner-returned errors win over jqErr.
			if runErr == nil {
				results := reflect.ValueOf(r.fn).Call([]reflect.Value{
					reflect.ValueOf(ctx),
					flagsPtr,
				})
				if !results[0].IsNil() {
					runErr = results[0].Interface().(error)
				}
				if runErr == nil && ctx.jqErr != nil {
					runErr = ctx.jqErr
				}
			}
			if runErr == nil {
				return nil
			}

			// A cancelled command context means the user interrupted the run
			// (Ctrl-C / SIGTERM). Report it plainly and exit with the signal
			// convention rather than classifying the incidental error as a
			// generic failure. Gated on the context, not the error's identity:
			// only an actual interrupt should be treated this way.
			if ctx.Err() != nil {
				var interrupted *cmd.ErrInterrupted
				if !errors.As(runErr, &interrupted) {
					runErr = cmd.NewErrInterrupted(errors.New("Canceled."))
				}
			}

			// Render the error and set exit code.
			ce := normalizeError(runErr)
			c.SilenceErrors = true
			c.SilenceUsage = true
			text := ce.Error()
			if formatted, ok := apiErrorText(ce, ctx.verbose); ok {
				text = formatted
			}
			fmt.Fprintln(options.Stderr, text)
			ctx.writeJSONError(ce, runErr)
			// A subprocess exit code is the child's, not ours. Delegated tools
			// like truss exit 2 for their own validation errors, which collides
			// with ExitUsage, so only dump usage for errors that originated here.
			var subErr *ErrSubprocess
			if ce.ExitCode() == cmd.ExitUsage && !errors.As(runErr, &subErr) {
				// Rendered through UsageString rather than Usage, which writes
				// to cobra's out writer: that is stdout here, where the usage
				// text would corrupt the error envelope and any payload
				// already emitted.
				fmt.Fprint(options.Stderr, c.UsageString())
			}
			ctx.ExitWithCode(int(ce.ExitCode()))
			return nil
		}
	}

	return c
}

// validateOutput panics if a leaf command's Output is malformed: missing
// examples, an example declaring both Command and CommandLines, or a
// JQExample that doesn't actually invoke --jq. Leaves with
// DisableFlagParsing, or whose JSON output is marked unimportant, are exempt
// from the JQExample requirement since --jq is not honored (or not useful)
// for them.
func validateOutput(path string, def cmd.Command) {
	if len(def.Output.ExampleList()) == 0 {
		panic(fmt.Sprintf("command %q Output requires at least one example", path))
	}
	for _, ex := range append(def.Output.ExampleList(), def.Output.JQ()) {
		if ex.Command != "" && len(ex.CommandLines) > 0 {
			panic(fmt.Sprintf("command %q example %q declares both Command and CommandLines", path, ex.Description))
		}
	}
	for _, line := range help.OverlongExampleLines(def.Output) {
		panic(fmt.Sprintf("command %q example line would render truncated in help; shorten it, or "+
			"for a command split it with CommandLines: %q", path, line))
	}
	if def.DisableFlagParsing || def.Output.JSONOutputUnimportantBool() {
		return
	}
	jq := def.Output.JQ().CommandString()
	if jq == "" {
		panic(fmt.Sprintf("command %q Output requires a JQExample", path))
	}
	if !strings.Contains(jq, "--jq") {
		panic(fmt.Sprintf("command %q JQExample must invoke --jq, got %q", path, jq))
	}
}

// VerifyRunners panics if any command with Flags is missing a registered
// runner, or if a runner's flag type doesn't match.
func VerifyRunners() {
	for _, child := range cmd.Root.Children {
		verifyRunners(child, "")
	}
}

func verifyRunners(def cmd.Command, parentPath string) {
	path := def.Name
	if parentPath != "" {
		path = parentPath + " " + def.Name
	}

	if len(def.Children) > 0 {
		for _, child := range def.Children {
			verifyRunners(child, path)
		}
	} else {
		r, ok := runners[path]
		if !ok {
			panic(fmt.Sprintf("no runner registered for command %q", path))
		}
		expected := reflect.TypeOf(def.Flags)
		if r.flagType != expected {
			panic(fmt.Sprintf("runner for %q has flag type %v, expected %v", path, r.flagType, expected))
		}
	}
}

// bindFlags adds cobra flags for each CommandFlag, binding to the struct fields.
func bindFlags(flags *pflag.FlagSet, val reflect.Value, metas []cmd.CommandFlag) {
	for _, meta := range metas {
		desc := meta.Desc
		if len(meta.Enum) > 0 {
			// A nullable flag accepts null on top of its enum, so show it as a
			// choice rather than leaving callers to read the description.
			values := meta.Enum
			if meta.Nullable {
				values = append(slices.Clone(values), cmd.NullFlagValue)
			}
			desc += " {" + strings.Join(values, ",") + "}"
		}

		ptr := val.FieldByName(meta.FieldName).Addr().Interface()
		switch ptr := ptr.(type) {
		case *string:
			if len(meta.Enum) > 0 {
				*ptr = meta.Default
				flags.VarPF(&enumValue{value: ptr, allowed: meta.Enum}, meta.Name, meta.Short, desc)
			} else {
				flags.StringVarP(ptr, meta.Name, meta.Short, meta.Default, desc)
			}
		case *int:
			v := 0
			if meta.Default != "" {
				fmt.Sscanf(meta.Default, "%d", &v)
			}
			flags.IntVarP(ptr, meta.Name, meta.Short, v, desc)
		case *bool:
			flags.BoolVarP(ptr, meta.Name, meta.Short, meta.Default == "true", desc)
		case *[]string:
			if len(meta.Enum) > 0 {
				if meta.Default != "" {
					*ptr = strings.Split(meta.Default, ",")
				}
				flags.VarP(&enumSliceValue{value: ptr, allowed: meta.Enum}, meta.Name, meta.Short, desc)
			} else {
				flags.StringArrayVarP(ptr, meta.Name, meta.Short, nil, desc)
			}
		case *cmd.OptionalFlag[int]:
			flags.VarP(newOptionalFlagValue(ptr, "int", meta, parseFlagInt), meta.Name, meta.Short, desc)
		case *cmd.OptionalFlag[bool]:
			// Deliberately no NoOptDefVal, so a bare --flag is an error rather
			// than an implicit true. These are settings a caller turns off as
			// often as on, and `--rolling-deploy=false` is a poor way to spell
			// that. The note is appended here rather than written into each
			// description because it holds for every flag of this type, and
			// because plain bool flags elsewhere in the CLI do take no value.
			flags.VarP(newOptionalFlagValue(ptr, "bool", meta, strconv.ParseBool),
				meta.Name, meta.Short, desc+" Takes an explicit value. {true,false}")
		case *cmd.OptionalFlag[string]:
			flags.VarP(newOptionalFlagValue(ptr, "string", meta, enumStringParser(meta.Enum)), meta.Name, meta.Short, desc)
		case *time.Time:
			flags.VarP(&friendlyTimeValue{value: ptr}, meta.Name, meta.Short, desc)
		case *time.Duration:
			flags.VarP(&friendlyDurationValue{value: ptr}, meta.Name, meta.Short, desc)
		case *cmd.OptionalFlag[time.Duration]:
			flags.VarP(newOptionalFlagValue(ptr, "duration", meta, parseFriendlyDuration), meta.Name, meta.Short, desc)
		default:
			panic(fmt.Sprintf("unsupported flag type %T for flag %q", ptr, meta.Name))
		}

		if meta.Required {
			cobra.MarkFlagRequired(flags, meta.Name)
		}
		f := flags.Lookup(meta.Name)
		if f != nil {
			f.Hidden = meta.Hidden
			if f.Annotations == nil {
				f.Annotations = map[string][]string{}
			}
			f.Annotations[cmd.FlagAnnotationGroup] = []string{meta.Group}
			if meta.GroupPri != 0 {
				f.Annotations[cmd.FlagAnnotationGroupPri] = []string{strconv.Itoa(meta.GroupPri)}
			}
		}
	}
}

// outputFormatFromArgs returns the --output value read straight out of argv,
// for the failures cobra rejects before it finishes parsing flags. Repeats
// follow pflag: the last value wins, and nothing after a bare -- is a flag.
// Returns "" when the invocation names no format. A typo'd value comes back
// as written, and so matches neither json nor jsonl: the failure gets no
// envelope, since there is no telling what the caller meant by it. --jq counts
// as json only when no --output appears at all. Shorthands combined into one
// arg (-vojson) are not recognized.
func outputFormatFromArgs(args []string) string {
	format, sawOutput, sawJQ := "", false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--output" || arg == "-o":
			sawOutput = true
			// A trailing --output with no value is the parse error cobra is
			// already reporting; it names no format.
			format = ""
			if i+1 < len(args) {
				format = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--output="):
			sawOutput, format = true, strings.TrimPrefix(arg, "--output=")
		case strings.HasPrefix(arg, "-o"):
			sawOutput, format = true, strings.TrimPrefix(strings.TrimPrefix(arg, "-o"), "=")
		case arg == "--jq" || strings.HasPrefix(arg, "--jq=") || strings.HasPrefix(arg, "-q"):
			sawJQ = true
		}
	}
	if !sawOutput && sawJQ {
		return "json"
	}
	return format
}

// optionalFlagValue binds a [cmd.OptionalFlag] to pflag. Only parsing varies by
// type, so parse is supplied per type and the rest is shared. On a flag tagged
// nullable, the literal 'null' is intercepted before parsing, so no parser has
// to know about it.
type optionalFlagValue[T any] struct {
	flag     *cmd.OptionalFlag[T]
	typeName string
	nullable bool
	parse    func(string) (T, error)
}

func newOptionalFlagValue[T any](
	flag *cmd.OptionalFlag[T], typeName string, meta cmd.CommandFlag, parse func(string) (T, error),
) *optionalFlagValue[T] {
	return &optionalFlagValue[T]{
		flag:     flag,
		typeName: typeName,
		nullable: meta.Nullable,
		parse:    parse,
	}
}

func (v *optionalFlagValue[T]) String() string {
	if !v.flag.IsSet() {
		return ""
	}
	if v.flag.IsNull() {
		return cmd.NullFlagValue
	}
	return fmt.Sprint(*v.flag.Pointer())
}

func (v *optionalFlagValue[T]) Type() string { return v.typeName }

func (v *optionalFlagValue[T]) Set(s string) error {
	// Only a flag that opted in treats null specially. On any other flag it is
	// just input: a plain string flag may legitimately be given "null".
	if v.nullable && s == cmd.NullFlagValue {
		v.flag.SetNull()
		return nil
	}
	parsed, err := v.parse(s)
	if err != nil {
		return err
	}
	v.flag.SetValue(parsed)
	return nil
}

func parseFlagInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q", s)
	}
	return n, nil
}

// enumStringParser returns a parser constrained to allowed, or an unconstrained
// one when the flag declares no enum.
func enumStringParser(allowed []string) func(string) (string, error) {
	return func(s string) (string, error) {
		if len(allowed) > 0 && !slices.Contains(allowed, s) {
			return "", fmt.Errorf("must be one of: %s", strings.Join(allowed, ", "))
		}
		return s, nil
	}
}

// enumSliceValue implements pflag.Value for a repeatable, comma-separated
// enum-constrained list. Repeating the flag appends, so
// `--weekdays MONDAY,TUESDAY` and `--weekdays MONDAY --weekdays TUESDAY` agree.
type enumSliceValue struct {
	value   *[]string
	allowed []string
	changed bool
}

func (v *enumSliceValue) String() string { return strings.Join(*v.value, ",") }

func (v *enumSliceValue) Type() string { return "strings" }

func (v *enumSliceValue) Set(s string) error {
	parsed := strings.Split(s, ",")
	for _, item := range parsed {
		if !slices.Contains(v.allowed, item) {
			return fmt.Errorf("%q must be one of: %s", item, strings.Join(v.allowed, ", "))
		}
	}
	// The first Set discards any default so a caller's list replaces it rather
	// than extending it.
	if !v.changed {
		*v.value = nil
		v.changed = true
	}
	*v.value = append(*v.value, parsed...)
	return nil
}

// friendlyTimeValue implements pflag.Value for a time.Time accepting a few
// common ISO 8601 forms. Values without a timezone designator are parsed in
// the local timezone (matches ISO 8601's "no tz = local" rule and other
// CLI conventions like journalctl and docker logs); values with `Z` or an
// offset are parsed as given.
type friendlyTimeValue struct{ value *time.Time }

func (v *friendlyTimeValue) String() string {
	if v.value == nil || v.value.IsZero() {
		return ""
	}
	return v.value.Format(time.RFC3339)
}

func (v *friendlyTimeValue) Type() string { return "time" }

func (v *friendlyTimeValue) Set(s string) error {
	// ParseInLocation only applies the location when the layout has no
	// zone info, so RFC 3339 inputs (which require a designator) still
	// honor their explicit zone.
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		// Minute precision, which is what the autoscaling schedule flags ask
		// for: a schedule window has no use for seconds.
		"2006-01-02T15:04",
		"2006-01-02 15:04",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			*v.value = t
			return nil
		}
	}
	return fmt.Errorf("invalid time %q: expected ISO 8601 (e.g. 2026-05-14, 2026-05-14T12:00, 2026-05-14T12:00:00, 2026-05-14T12:00:00Z)", s)
}

// friendlyDurationValue implements pflag.Value for a time.Duration that also
// accepts "<N>d" forms (Go's time.ParseDuration rejects 'd').
type friendlyDurationValue struct{ value *time.Duration }

func (v *friendlyDurationValue) String() string {
	if v.value == nil {
		return ""
	}
	return v.value.String()
}

func (v *friendlyDurationValue) Type() string { return "duration" }

func (v *friendlyDurationValue) Set(s string) error {
	d, err := parseFriendlyDuration(s)
	if err != nil {
		return err
	}
	*v.value = d
	return nil
}

func parseFriendlyDuration(s string) (time.Duration, error) {
	if d, err := time.ParseDuration(s); err == nil {
		return d, nil
	}
	if strings.HasSuffix(s, "d") && len(s) > 1 {
		if days, err := strconv.ParseInt(s[:len(s)-1], 10, 64); err == nil {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	return 0, fmt.Errorf("invalid duration %q: expected a value like 30m, 1h30m, or 3d", s)
}

// applyOneofGroups wires `oneof:"<group>"`-tagged flags as mutually exclusive
// and one-required via Cobra. Empty group names are ignored.
func applyOneofGroups(c *cobra.Command, metas []cmd.CommandFlag) {
	groups := map[string][]string{}
	for _, m := range metas {
		if m.Oneof != "" {
			groups[m.Oneof] = append(groups[m.Oneof], m.Name)
		}
	}
	for _, names := range groups {
		c.MarkFlagsMutuallyExclusive(names...)
		c.MarkFlagsOneRequired(names...)
	}
}

// enumValue implements pflag.Value for enum-constrained string flags.
type enumValue struct {
	value   *string
	allowed []string
}

func (e *enumValue) String() string { return *e.value }
func (e *enumValue) Type() string   { return "string" }

func (e *enumValue) Set(v string) error {
	for _, a := range e.allowed {
		if v == a {
			*e.value = v
			return nil
		}
	}
	return fmt.Errorf("must be one of: %s", strings.Join(e.allowed, ", "))
}

// sharedEmbeddedTypes returns embedded struct types that appear in all
// children's Flags structs.
func sharedEmbeddedTypes(children []cmd.Command) []reflect.Type {
	if len(children) == 0 {
		return nil
	}

	counts := map[reflect.Type]int{}
	flaggedChildren := 0
	for _, child := range children {
		if child.Flags == nil {
			continue
		}
		flaggedChildren++
		t := reflect.TypeOf(child.Flags)
		for i := range t.NumField() {
			if t.Field(i).Anonymous {
				counts[t.Field(i).Type]++
			}
		}
	}

	if flaggedChildren == 0 {
		return nil
	}

	var shared []reflect.Type
	for t, count := range counts {
		if count == flaggedChildren {
			shared = append(shared, t)
		}
	}
	return shared
}
