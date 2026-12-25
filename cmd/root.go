package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/Shoplazza/shoplazza-cli/v2/cmd/api"
	appcmd "github.com/Shoplazza/shoplazza-cli/v2/cmd/app"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/checkoutext"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/completion"
	docscmd "github.com/Shoplazza/shoplazza-cli/v2/cmd/docs"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/doctor"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/dynamic"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/profile"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/schema"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/skill"
	themecmd "github.com/Shoplazza/shoplazza-cli/v2/cmd/theme"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/themeext"
	"github.com/Shoplazza/shoplazza-cli/v2/cmd/update"
	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/build"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/fsx"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/metasync"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/registry"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/updatecheck"
	"github.com/Shoplazza/shoplazza-cli/v2/shortcuts"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// NewRootCmd assembles and returns the full root command tree without
// executing it. Used by Execute and by tests that enumerate commands.
func NewRootCmd() *cobra.Command {
	factory := cmdutil.NewDefaultFactory()

	spec := registry.LoadSpec()

	rootCmd := &cobra.Command{
		Use:   "shoplazza",
		Short: "Shoplazza Open Platform command-line interface",
		Long: fmt.Sprintf(`Shoplazza CLI — official command-line interface to the Shoplazza Open Platform (OpenAPI %s).

New here? Run 'shoplazza auth login' to authenticate first.

Tips: 'shoplazza schema <module>.<command>' inspects an endpoint's params/body/response;
add --dry-run to preview any request without sending it.`, spec.Version),
		Version:       build.DisplayVersion(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	rootCmd.SetVersionTemplate(fmt.Sprintf("shoplazza version %s (%s)\n", build.DisplayVersion(), build.DisplayDate()))
	rootCmd.CompletionOptions.DisableDefaultCmd = true
	rootCmd.SetHelpCommand(&cobra.Command{Hidden: true})

	RegisterGlobalFlags(rootCmd.PersistentFlags(), defaultOutputFormat())
	// --profile completes from configured profile names (best-effort: a
	// registration failure here would only affect shell completion, never
	// command execution).
	_ = rootCmd.RegisterFlagCompletionFunc("profile", cmdutil.ProfileNameCompletionFunc(factory))
	rootCmd.AddCommand(auth.NewCmdAuth(factory))
	rootCmd.AddCommand(appcmd.NewCmdApp(factory))
	rootCmd.AddCommand(checkoutext.NewCmdCheckout(factory))
	rootCmd.AddCommand(themeext.NewCmdThemeExtension(factory))
	rootCmd.AddCommand(api.NewCmdAPI(factory))
	rootCmd.AddCommand(profile.NewCmdProfile(factory))
	rootCmd.AddCommand(schema.NewCmdSchema(spec))
	rootCmd.AddCommand(docscmd.NewCmdDocs())
	rootCmd.AddCommand(skill.NewCmdSkill())
	rootCmd.AddCommand(doctor.NewCmdDoctor(factory))
	rootCmd.AddCommand(completion.NewCmdCompletion(factory))
	rootCmd.AddCommand(update.NewCmdUpdate(factory))
	dynamic.RegisterCommands(rootCmd, spec, factory)
	shortcuts.RegisterShortcuts(rootCmd, factory)
	// Plain-cobra theme workflow commands (push/…) mount under `themes` after it
	// and its help groups exist. They own their store client, which is what lets
	// -e select the store/profile locally (see cmd/theme).
	themecmd.RegisterCommands(rootCmd, factory)

	applyRootGroups(rootCmd)

	// The root takes positional args so an unknown one reaches unknownSubcommand like any group's.
	rootCmd.Args = cobra.ArbitraryArgs
	// A group given an unknown subcommand prints nothing here; Execute reports it.
	showHelp := rootCmd.HelpFunc()
	rootCmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		if unknownSubcommand(c) == nil {
			showHelp(c, args)
		}
	})
	rootCmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if e := unknownSubcommand(c); e != nil {
			return e
		}
		return suggestFlag(c, err)
	})

	return rootCmd
}

// maxElsewhere caps the same-named commands suggested from other groups.
const maxElsewhere = 3

// unknownSubcommand reports the first positional arg left on a non-runnable command group.
func unknownSubcommand(c *cobra.Command) *output.ExitError {
	args := c.Flags().Args()
	if c.Runnable() || !c.HasSubCommands() || len(args) == 0 {
		return nil
	}
	return output.ErrValidation("unknown command %q for %q%s", args[0], c.CommandPath(), didYouMean(subcommandSuggestions(c, args))).
		WithSubtype(output.SubtypeUnknownCommand).
		WithHint("run '" + c.CommandPath() + " --help' to list available commands")
}

// subcommandSuggestions returns c's near-named subcommands, else the full paths of
// commands elsewhere in the tree named args[0], followed down args[1:].
func subcommandSuggestions(c *cobra.Command, args []string) []string {
	if c.DisableSuggestions {
		return nil
	}
	if c.SuggestionsMinimumDistance <= 0 {
		c.SuggestionsMinimumDistance = 2
	}
	if s := c.SuggestionsFor(args[0]); len(s) > 0 {
		return s
	}
	var paths []string
	var walk func(*cobra.Command)
	walk = func(parent *cobra.Command) {
		for _, sub := range parent.Commands() {
			if !sub.IsAvailableCommand() {
				continue
			}
			if strings.EqualFold(sub.Name(), args[0]) {
				if found, _, err := sub.Find(args[1:]); err == nil {
					sub = found
				}
				paths = append(paths, sub.CommandPath())
				continue
			}
			walk(sub)
		}
	}
	walk(c.Root())
	if len(paths) > maxElsewhere {
		return nil
	}
	return paths
}

// suggestFlag appends c's near-named flags to an unknown --flag error, ranked by
// cobra's subcommand rules through a throwaway command with one child per flag.
// The flag a snake_case name spells comes first; --id is answered with c's id flags.
func suggestFlag(c *cobra.Command, err error) error {
	var notExist *pflag.NotExistError
	if !errors.As(err, &notExist) || notExist.GetSpecifiedShortnames() != "" {
		return err
	}
	probe := &cobra.Command{SuggestionsMinimumDistance: 2}
	c.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			probe.AddCommand(&cobra.Command{Use: f.Name, Run: func(*cobra.Command, []string) {}})
		}
	})
	given := notExist.GetSpecifiedName()
	near := probe.SuggestionsFor(given)
	if kebab := strings.ReplaceAll(given, "_", "-"); kebab != given {
		if f := c.Flags().Lookup(kebab); f != nil && !f.Hidden {
			near = append([]string{f.Name}, near...)
		}
	}
	if given == "id" {
		var ids []string
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if !f.Hidden && (strings.HasSuffix(f.Name, "-id") || strings.HasPrefix(f.Name, "id")) {
				ids = append(ids, f.Name)
			}
		})
		if len(ids) > 0 {
			near = ids
		}
	}
	var names []string
	for _, name := range near {
		if canonical := c.Flags().Lookup(name).Annotations[cmdutil.AnnotationCanonicalFlag]; len(canonical) > 0 {
			name = canonical[0]
		}
		if !slices.Contains(names, "--"+name) {
			names = append(names, "--"+name)
		}
	}
	return fmt.Errorf("%w%s", err, didYouMean(names))
}

func didYouMean(suggestions []string) string {
	if len(suggestions) == 0 {
		return ""
	}
	return "\n\nDid you mean this?\n\t" + strings.Join(suggestions, "\n\t")
}

// defaultOutputFormat resolves the --format flag's default. Precedence:
// SHOPLAZZA_CLI_FORMAT (explicit override) > auto-pretty for a human at a
// terminal > json (the machine contract). An explicit --format on any command
// still overrides this.
func defaultOutputFormat() string {
	if v := os.Getenv("SHOPLAZZA_CLI_FORMAT"); output.ValidFormat(v) {
		return v
	}
	if autoPretty(output.IsTerminal(os.Stdout), os.LookupEnv, os.Args[1:]) {
		return output.FormatPretty
	}
	return output.FormatJSON
}

// autoPretty decides the human-friendly default: stdout is a real terminal AND
// nothing marks the run as automation (CI / SHOPLAZZA_CLI_NO_INTERACTIVE /
// --no-input). Piped or redirected output, or any of those signals, keeps json —
// the machine contract — so agents that pipe stdout (the common case) or declare
// themselves are unaffected. gh/docker/kubectl behave the same way. Injected
// deps keep it testable without a real terminal.
func autoPretty(stdoutTTY bool, env func(string) (string, bool), args []string) bool {
	if !stdoutTTY {
		return false
	}
	for _, k := range []string{"CI", "SHOPLAZZA_CLI_NO_INTERACTIVE"} {
		if v, ok := env(k); ok && v != "" {
			return false
		}
	}
	return !wantsNoInput(args)
}

// Execute runs the root command and returns the process exit code.
func Execute() (exitCode int) {
	// Last-resort catchall (error_types.md): a panic must still honor the
	// JSON error envelope contract instead of leaking a raw stack trace.
	defer func() {
		if r := recover(); r != nil {
			exitErr := output.Errorf(output.ExitInternal, output.TypeInternal,
				"unexpected internal error: %v", r)
			output.WriteErrorEnvelope(os.Stderr, exitErr)
			exitCode = output.ExitInternal
		}
	}()

	// Fail fast on a bad SHOPLAZZA_CLI_CONFIG_DIR, except --help / --version
	// (no login state). fsx.ConfigDir never falls back to the default dir.
	if _, err := fsx.ConfigDirOverride(); err != nil && !wantsHelp(os.Args[1:]) && !wantsVersion(os.Args[1:]) {
		exitErr := output.ErrValidation("%v", err).
			WithParam(fsx.ConfigDirEnv).
			WithHint("set " + fsx.ConfigDirEnv + " to an absolute path (a leading ~ is expanded), or unset it")
		output.WriteError(os.Stderr, exitErr, defaultOutputFormat())
		return exitErr.Code
	}

	rootCmd := NewRootCmd()

	// --no-input forces non-interactive mode by funneling into the existing
	// interactivity gate's env escape hatch, before any command runs. This gives
	// callers a definite off-switch even when stdin/stderr are a PTY (where TTY
	// detection would otherwise treat the run as human and could block on a prompt).
	if wantsNoInput(os.Args[1:]) {
		_ = os.Setenv("SHOPLAZZA_CLI_NO_INTERACTIVE", "1")
	}

	// Ctrl-C / SIGTERM cancel the command context so in-flight work can unwind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore default signal disposition after the first signal so a second
	// Ctrl-C force-kills even if the command ignores ctx.
	go func() { <-ctx.Done(); stop() }()

	// Auto update check (interactive use only). Read the cache synchronously (zero latency),
	// refresh in a background goroutine for the next run.
	// Skip update/completion commands to avoid nagging mid-update and avoid corrupting completion output.
	var pendingUpdate *updatecheck.Info
	if !isUpdateCheckSkippedCommand(rootCmd, os.Args[1:]) {
		pendingUpdate = updatecheck.CheckCached(build.Version)
		// Fire-and-forget, and genuinely so: a command that exits in tens of
		// milliseconds outruns these entirely, and neither persists partial
		// progress, so nothing carries over to the next run either. Commands
		// that do real I/O leave enough time to finish them, and `shoplazza
		// update` refreshes both in the foreground regardless. The trade is
		// deliberate — no command pays latency for a cache it isn't using.
		go updatecheck.RefreshCache(build.Version)
		go metasync.Refresh(ctx, build.Version)
		// Surface staleness to agents inside the json success envelope's
		// "_notice" block (opt out with SHOPLAZZA_CLI_NO_NOTICE=1).
		output.SetNotice(buildNotice(pendingUpdate))
	}

	// The template is a plain string built up front, so the skills line is
	// appended only here — otherwise every command pays a read it never prints.
	if wantsVersion(os.Args[1:]) {
		rootCmd.SetVersionTemplate(fmt.Sprintf("shoplazza version %s (%s)\n%s\n",
			build.DisplayVersion(), build.DisplayDate(), skillLine()))
	}

	ran, execErr := rootCmd.ExecuteContextC(ctx)
	if execErr == nil {
		if err := unknownSubcommand(ran); err != nil {
			execErr = err
		}
	}

	var exitErr *output.ExitError
	isExitErr := errors.As(execErr, &exitErr)

	// After the command output, print a one-line notice to stderr for interactive use
	// (printed on both success and failure paths — never touches stdout).
	// Skipped on cancel (ExitCanceled): Ctrl-C must leave both streams empty.
	canceled := isExitErr && exitErr.Code == output.ExitCanceled
	if pendingUpdate != nil && !canceled && output.IsTerminal(os.Stderr) {
		fmt.Fprintln(os.Stderr, "\n"+pendingUpdate.Message())
	}

	if execErr != nil {
		// Errors follow the same audience split as stdout data: a human at a
		// pretty/table terminal gets a readable "Error:" line; every machine case
		// (json/ndjson/csv, or a non-terminal stderr) gets the JSON envelope, so
		// agents still parse stderr as JSON. WriteError enforces both conditions.
		format := cmdutil.GetFormat(rootCmd)
		if isExitErr {
			nameMissingScope(exitErr)
			output.WriteError(os.Stderr, exitErr, format)
			return exitErr.Code
		}

		// A non-ExitError here is a cobra/pflag usage error (unknown command,
		// unknown flag, missing required flag, bad argument). Route it through the
		// same renderer with a stable subtype so machine consumers still get JSON.
		usageErr := output.ClassifyUsageError(execErr)
		output.WriteError(os.Stderr, usageErr, format)
		return usageErr.Code
	}

	return output.ExitOK
}

func nameMissingScope(e *output.ExitError) {
	d := e.Detail
	if d == nil || d.Subtype != output.SubtypeMissingScope || d.Detail == nil {
		return
	}
	_, injected := os.LookupEnv(cmdutil.EnvAccessToken)
	if named := e.RequiredScopes(); named != nil {
		if injected {
			d.Hint = fmt.Sprintf("set %s to a token granted %s, then retry", cmdutil.EnvAccessToken, strings.Join(named, ", "))
		} else if internalauth.ValidateScopes(named) == nil {
			d.Hint = fmt.Sprintf("run 'shoplazza auth login --scope %s --merge-scopes', then retry", strings.Join(named, ","))
		}
		return
	}
	// A 403 with no reason: the token lacks one scope of the resource's pair.
	scopes := internalauth.RequestScopes(d.Detail.Method, d.Detail.Path)
	if len(scopes) != 2 {
		if injected {
			d.Hint = "the token in " + cmdutil.EnvAccessToken + " lacks it: use a token granted the scope this endpoint needs"
		}
		return
	}
	d.Message = fmt.Sprintf("the access token lacks %s or %s", scopes[0], scopes[1])
	d.Hint = fmt.Sprintf("run 'shoplazza auth login --scope %s --merge-scopes' to add them", strings.Join(scopes, ","))
	if injected {
		d.Hint = fmt.Sprintf("the token in %s lacks them: use a token granted %s and %s", cmdutil.EnvAccessToken, scopes[0], scopes[1])
	}
	e.WithField("required_scopes", scopes)
}
