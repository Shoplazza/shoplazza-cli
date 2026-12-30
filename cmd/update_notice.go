package cmd

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/skillsync"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/updatecheck"
)

// EnvNoNotice disables the agent-facing notice when set to "1".
const EnvNoNotice = "SHOPLAZZA_CLI_NO_NOTICE"

// buildNotice assembles the "_notice" block for json envelopes: an
// "update" entry when a newer CLI is available (from the already-computed
// cache, so it costs nothing), and a "skills" entry when the Agent Skills are
// not installed. Returns nil when there is nothing to say or the user opted out.
func buildNotice(update *updatecheck.Info) map[string]any {
	if os.Getenv(EnvNoNotice) == "1" {
		return nil
	}
	n := map[string]any{}
	if update != nil {
		n["update"] = map[string]any{
			"current": update.Current,
			"latest":  update.Latest,
			"message": update.Message(),
		}
	}
	// A missing skills dir reads as (false, nil); an unreadable one errors — in
	// either error case we simply say nothing rather than guess.
	if installed, err := skillsync.Installed(); err == nil && !installed && !skillsync.PluginInstalled() {
		n["skills"] = map[string]any{
			"installed": false,
			"message":   "Agent Skills not installed — install the Shoplazza plugin for your agent (see the README) or run 'npx skills add Shoplazza/shoplazza-cli -g' for CLI-aware guidance.",
		}
	}
	if len(n) == 0 {
		return nil
	}
	return n
}

// updateLine returns the stderr notice printed after a command: always on a
// terminal, otherwise only after a success whose output carried no _notice.
func updateLine(update *updatecheck.Info, err error, stderrTTY bool) string {
	var exitErr *output.ExitError
	if update == nil || (errors.As(err, &exitErr) && exitErr.Code == output.ExitCanceled) {
		return ""
	}
	if stderrTTY {
		return "\n" + update.Message() + "\n"
	}
	if err != nil || output.NoticeShown() || os.Getenv(EnvNoNotice) == "1" {
		return ""
	}
	return update.Message() + "\n"
}

// updateCheckSkippedCommands lists TOP-LEVEL commands that suppress the update
// notice and background metadata refresh (to avoid nagging mid-update and
// avoid corrupting completion output).
var updateCheckSkippedCommands = map[string]bool{
	"update":     true,
	"completion": true,
}

// isUpdateCheckSkippedCommand reports whether the invoked top-level command
// should skip the update checks. It resolves through Cobra's Find, which strips
// flags — so `--format json update` matches, `products update` does not.
func isUpdateCheckSkippedCommand(root *cobra.Command, args []string) bool {
	// Cobra registers __complete only inside Execute, so Find can't see it.
	if len(args) > 0 && (args[0] == "__complete" || args[0] == "__completeNoDesc") {
		return true
	}
	cmd, _, err := root.Find(args)
	if err != nil || cmd == nil {
		return false
	}
	for cmd.HasParent() && cmd.Parent() != root {
		cmd = cmd.Parent()
	}
	return updateCheckSkippedCommands[cmd.Name()]
}

// wantsVersion reports whether this invocation asks for the version. A false
// positive costs one stray directory read — Cobra still gates the template.
func wantsVersion(args []string) bool {
	for _, a := range args {
		switch a {
		case "--version", "-v":
			return true
		case "--":
			return false // past the terminator these are operands, not flags
		}
	}
	return false
}

// wantsHelp reports whether this invocation only prints help: no args, or
// -h / --help before the -- terminator.
func wantsHelp(args []string) bool {
	if len(args) == 0 {
		return true
	}
	for _, a := range args {
		switch a {
		case "--help", "-h":
			return true
		case "--":
			return false // past the terminator these are operands, not flags
		}
	}
	return false
}

// wantsNoInput reports whether --no-input (or --no-input=true) is present before
// the -- terminator. Scanned early in Execute so it can force non-interactive
// mode before any command's interactivity gate is consulted.
func wantsNoInput(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--no-input":
			return true
		case strings.HasPrefix(a, "--no-input="):
			// Accept every truthy form pflag's bool parser does (=1, =t, =TRUE …);
			// an invalid value parses false here and pflag rejects it at parse time.
			b, _ := strconv.ParseBool(a[len("--no-input="):])
			return b
		}
	}
	return false
}

// skillLine describes the Agent Skills state for the --version output.
func skillLine() string {
	installed, err := skillsync.Installed()
	switch {
	case err != nil:
		return "skills unreadable"
	case installed || skillsync.PluginInstalled():
		return "skills installed"
	default:
		return "skills not installed"
	}
}
