package appcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const (
	// deactivatePollInterval / deactivatePollTimeout bound how long deactivate
	// follows its release (function unbinding runs in the background).
	deactivatePollInterval = 3 * time.Second
	deactivatePollTimeout  = 10 * time.Minute
	// maxPollErrors is how many transient errors in a row the release poll
	// rides out before giving up.
	maxPollErrors = 3

	codeExtensionNotDeactivated = "Conflict.ExtensionNotDeactivated"
)

// extensionTypes are the extension types the lifecycle endpoints accept.
var extensionTypes = []string{"checkout", app.TypePostPurchase, "theme", "function"}

// lifecycleTarget is one extension the lifecycle commands act on.
type lifecycleTarget struct {
	Type string
	Name string
	// Dir is the local extensions/<dir> holding it; empty when not local.
	Dir string
}

// resolveLifecycleTarget picks the extension type: --type when given, else the
// type of the local extension with that name. Without either it is an error,
// since (type, name) is what identifies an extension on the server.
func resolveLifecycleTarget(locals []app.LocalExt, name, typ string) (lifecycleTarget, *output.ExitError) {
	name = strings.TrimSpace(name)
	if name == "" {
		return lifecycleTarget{}, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"--name is required", "pass the extension name from its shoplazza.extension.toml").WithParam("name")
	}
	// The name is a URL path segment: refuse anything off the server's rule
	// (such as "..") before a request is built.
	if !app.ValidHandle(name) {
		return lifecycleTarget{}, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("invalid --name %q", name),
			"use the name from its shoplazza.extension.toml: letters, digits, '_' and '-', starting with a letter or digit, at most 128 characters").WithParam("name")
	}
	if typ != "" && !validExtensionType(typ) {
		return lifecycleTarget{}, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("invalid --type %q", typ), "use one of: "+strings.Join(extensionTypes, ", ")).WithParam("type")
	}
	var matches []app.LocalExt
	for _, l := range locals {
		if l.Name == name && (typ == "" || l.Type == typ) {
			matches = append(matches, l)
		}
	}
	switch {
	case len(matches) == 1:
		return lifecycleTarget{Type: matches[0].Type, Name: name, Dir: matches[0].Dir}, nil
	case typ != "":
		return lifecycleTarget{Type: typ, Name: name}, nil
	case len(matches) == 0:
		return lifecycleTarget{}, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("no local extension named %q", name),
			"pass --type "+strings.Join(extensionTypes, "|")+" for an extension that is not in extensions/").WithParam("type")
	default:
		return lifecycleTarget{}, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("several local extensions are named %q", name),
			"pass --type "+strings.Join(extensionTypes, "|")+" to pick one").WithParam("type")
	}
}

func validExtensionType(t string) bool {
	for _, v := range extensionTypes {
		if v == t {
			return true
		}
	}
	return false
}

// localExtensionOptions lists the project's local extensions for the --name
// picker (value = configured name). Any error degrades to manual entry.
func localExtensionOptions(_ context.Context, cmd *cobra.Command, _ *cmdutil.Factory) ([]interact.Option, error) {
	locals, err := lifecycleLocals(cmd)
	if err != nil {
		return nil, err
	}
	opts := make([]interact.Option, 0, len(locals))
	for _, l := range locals {
		opts = append(opts, interact.Option{Label: l.Type + " · " + l.Name, Value: l.Name})
	}
	return opts, nil
}

func lifecycleLocals(cmd *cobra.Command) ([]app.LocalExt, error) {
	path, _ := cmd.Flags().GetString("path")
	p, err := openProject(path)
	if err != nil {
		return nil, err
	}
	locals, sErr := app.ScanLocalExtensions(p.Root)
	if sErr != nil {
		return nil, sErr
	}
	return locals, nil
}

// confirmLifecycle gates a lifecycle write: --yes skips it; a human confirms
// inline; a non-interactive caller without --yes is refused, since the change
// reaches every store that installed the app.
func confirmLifecycle(f *cmdutil.Factory, yes bool, question string) error {
	if yes {
		return nil
	}
	if !cmdutil.Interactive(f) {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"this changes every store that installed the app and needs confirmation", "re-run with --yes to confirm")
	}
	return cmdutil.ConfirmDestructive(f, question)
}

// lifecycleAPIError maps a lifecycle call failure: 401 is a login problem;
// everything else keeps the server's code and hint.
func lifecycleAPIError(err error) *output.ExitError {
	ex := apiError(err)
	var he *client.HTTPError
	if errors.As(err, &he) && he.StatusCode == http.StatusUnauthorized {
		ex.Code = output.ExitAuth
		ex.Detail.Type = output.TypeAuth
		ex.Detail.Hint = "run 'shoplazza auth login' to re-authenticate"
	}
	return ex
}

func newCmdExtensionDeactivate(f *cmdutil.Factory) *cobra.Command {
	var name, typ, path string
	var yes, noWait bool
	cmd := &cobra.Command{
		Use:   "deactivate",
		Short: "Take an extension offline on every store that installed the app",
		Long: `Take an extension offline on every store that installed the app, including
the development store.

The server builds a new app version without the extension and releases it, so
the change shows up in 'app versions' and 'app release status'. Releasing a
version that contains the extension (for example 'app deploy' while it is
still in extensions/) brings it back online.

By default the command follows the release until it ends (function extensions
are unbound store by store in the background); --no-wait returns right after
the release starts.

Non-interactive callers must pass --yes.`,
		Example: `  # Take the checkout extension "upsell-banner" offline
  shoplazza app extension deactivate --name upsell-banner --yes

  # An extension no longer in extensions/ needs its type
  shoplazza app extension deactivate --name old-discount --type function --yes --no-wait`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "name", Title: "Extension to deactivate", Picker: localExtensionOptions}); err != nil {
				return err
			}
			// Outside a project there are no locals (a missing project fails in
			// resolveReleaseTarget below); a malformed toml is a real error.
			locals, err := lifecycleLocals(cmd)
			if err != nil {
				return err
			}
			ext, ex := resolveLifecycleTarget(locals, name, typ)
			if ex != nil {
				return ex
			}
			t, err := resolveReleaseTarget(cmd, f, path)
			if err != nil {
				return err
			}
			question := fmt.Sprintf("Deactivate %s extension %q? It stops running on every store that installed this app, immediately. Run `shoplazza app deploy` to bring it back.", ext.Type, ext.Name)
			if err := confirmLifecycle(f, yes, question); err != nil {
				return err
			}
			opts := pollOptions{Wait: !noWait, Interval: deactivatePollInterval, Timeout: deactivatePollTimeout}
			return runExtensionDeactivate(cmd.Context(), t, ext, opts, cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd))
		},
	}
	addLifecycleFlags(cmd, &name, &typ, &path, &yes)
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return once the release starts instead of following it to the end")
	return cmd
}

func newCmdExtensionDelete(f *cmdutil.Factory) *cobra.Command {
	var name, typ, path string
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete a deactivated extension",
		Long: `Delete an extension that was taken offline with 'app extension deactivate'.

Deletion cannot be undone. The name can be used again only as a new
extension. The local extensions/<dir> is not removed; delete it yourself,
otherwise the next 'app deploy' creates the extension again.

Non-interactive callers must pass --yes.`,
		Example: `  # Delete the deactivated checkout extension "upsell-banner"
  shoplazza app extension delete --name upsell-banner --yes

  # An extension no longer in extensions/ needs its type
  shoplazza app extension delete --name old-discount --type function --yes`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "name", Title: "Extension to delete", Picker: localExtensionOptions}); err != nil {
				return err
			}
			locals, err := lifecycleLocals(cmd)
			if err != nil {
				return err
			}
			ext, ex := resolveLifecycleTarget(locals, name, typ)
			if ex != nil {
				return ex
			}
			t, err := resolveReleaseTarget(cmd, f, path)
			if err != nil {
				return err
			}
			question := fmt.Sprintf("Delete %s extension %q? This cannot be undone; the name can be reused only as a new extension.", ext.Type, ext.Name)
			if err := confirmLifecycle(f, yes, question); err != nil {
				return err
			}
			return runExtensionDelete(cmd.Context(), t, ext, cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd))
		},
	}
	addLifecycleFlags(cmd, &name, &typ, &path, &yes)
	return cmd
}

func addLifecycleFlags(cmd *cobra.Command, name, typ, path *string, yes *bool) {
	cmd.Flags().StringVar(name, "name", "", "Extension name (the name in its shoplazza.extension.toml)")
	cmd.Flags().StringVar(typ, "type", "", "Extension type: checkout, checkout_post_purchase, theme or function (needed when it is not in extensions/)")
	cmd.Flags().BoolVar(yes, "yes", false, "Confirm without prompting (required when non-interactive)")
	cmd.Flags().StringVar(path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to use (name segment; overrides the active config for this run only, not persisted)")
}

// pollOptions controls how deactivate follows its release.
type pollOptions struct {
	Wait     bool
	Interval time.Duration
	Timeout  time.Duration
}

func runExtensionDeactivate(ctx context.Context, t releaseTarget, ext lifecycleTarget, opts pollOptions, w, errW io.Writer, format string) error {
	resp, err := t.d.DeactivateExtension(ctx, t.pid, t.cid, ext.Type, ext.Name)
	if err != nil {
		return lifecycleAPIError(err)
	}
	data := map[string]any{
		"extension":   map[string]any{"type": ext.Type, "name": ext.Name},
		"release_id":  string(resp.ReleaseID),
		"app_version": resp.AppVersion,
		"status":      resp.Status,
	}
	var rel *app.Release
	switch {
	case resp.ReleaseID != "" && releaseFailed(resp.Status):
		// Failed at once: no wait, but the exit code must say so (--no-wait too).
		rel = failedRelease(ctx, t, resp, errW)
	case resp.ReleaseID == "" || !opts.Wait || !releaseInFlight(resp.Status):
		if releaseInFlight(resp.Status) && resp.ReleaseID != "" {
			fmt.Fprintf(errW, "notice: release %s is still processing installed stores; check progress with: shoplazza app release status %s\n",
				resp.ReleaseID, resp.ReleaseID)
		}
		return output.PrintAPISuccess(w, data, format, "")
	default:
		var ex *output.ExitError
		if rel, ex = waitRelease(ctx, t, string(resp.ReleaseID), opts, errW); ex != nil {
			return ex
		}
	}
	if ex := app.ReleaseOutcome(rel, errW); ex != nil {
		return ex
	}
	data["status"] = rel.Status
	data["release"] = rel
	return output.PrintAPISuccess(w, data, format, "")
}

func releaseInFlight(status string) bool {
	return status == app.ReleasePending || status == app.ReleaseRunning
}

func releaseFailed(status string) bool {
	return status == app.ReleaseFailed || status == app.ReleasePartialFailed
}

// failedRelease fetches a release the deactivate response reported as
// failed, for its items (the response carries none). When the fetch fails the
// release is rebuilt from the response, so the failure is still reported.
func failedRelease(ctx context.Context, t releaseTarget, resp app.DeactivateResp, errW io.Writer) *app.Release {
	rel, err := t.d.GetRelease(ctx, t.pid, t.cid, string(resp.ReleaseID))
	if err != nil {
		fmt.Fprintf(errW, "warning: cannot fetch release %s for its failed extensions: %v\n", resp.ReleaseID, err)
		rel = app.Release{ID: resp.ReleaseID, Version: resp.AppVersion, Status: resp.Status}
	}
	return &rel
}

// waitRelease polls a release until it leaves pending/running or the timeout
// passes, printing progress on errW. On timeout the last state is returned
// (ReleaseOutcome then points at 'app release status'). Up to maxPollErrors
// transient errors in a row are ridden out; a final failure names the release
// so its progress can still be checked.
func waitRelease(ctx context.Context, t releaseTarget, id string, opts pollOptions, errW io.Writer) (*app.Release, *output.ExitError) {
	deadline := time.Now().Add(opts.Timeout)
	errs := 0
	for {
		rel, err := t.d.GetRelease(ctx, t.pid, t.cid, id)
		switch {
		case err == nil:
			errs = 0
			if !releaseInFlight(rel.Status) || time.Now().After(deadline) {
				return &rel, nil
			}
			fmt.Fprintf(errW, "release %s: %s%s\n", id, rel.Status, storeProgress(rel))
		case transientPollError(err) && errs+1 < maxPollErrors:
			errs++
			fmt.Fprintf(errW, "warning: checking release %s failed (%d/%d), retrying: %v\n", id, errs, maxPollErrors, err)
		default:
			ex := lifecycleAPIError(err)
			if ex.Detail != nil {
				hint := fmt.Sprintf("release %s was started; check its progress with: shoplazza app release status %s", id, id)
				if ex.Detail.Hint != "" {
					hint = ex.Detail.Hint + "; " + hint
				}
				ex.Detail.Hint = hint
			}
			return nil, ex
		}
		select {
		case <-ctx.Done():
			return nil, output.ErrCanceled()
		case <-time.After(opts.Interval):
		}
	}
}

// transientPollError reports a poll failure worth retrying: a network error,
// a 429 or a 5xx.
func transientPollError(err error) bool {
	var he *client.HTTPError
	if errors.As(err, &he) {
		return he.StatusCode == http.StatusTooManyRequests || he.StatusCode >= http.StatusInternalServerError
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// storeProgress summarizes the installed-store progress of a release's items.
func storeProgress(rel app.Release) string {
	var total, done, failed int
	for _, it := range rel.Items {
		if it.Stores == nil {
			continue
		}
		total += it.Stores.Total
		done += it.Stores.Succeeded
		failed += it.Stores.Failed
	}
	if total == 0 {
		return ""
	}
	return fmt.Sprintf(" (stores %d/%d done, %d failed)", done, total, failed)
}

func runExtensionDelete(ctx context.Context, t releaseTarget, ext lifecycleTarget, w, errW io.Writer, format string) error {
	resp, err := t.d.DeleteExtension(ctx, t.pid, t.cid, ext.Type, ext.Name)
	if err != nil {
		ex := lifecycleAPIError(err)
		if ex.Detail != nil && ex.Detail.Code == codeExtensionNotDeactivated {
			ex.Detail.Hint = fmt.Sprintf("run `shoplazza app extension deactivate --name %s` first", ext.Name)
		}
		return ex
	}
	if ext.Dir != "" {
		fmt.Fprintf(errW, "notice: extensions/%s is still in the project; delete it, otherwise the next 'shoplazza app deploy' creates %q again as a new extension\n",
			ext.Dir, ext.Name)
	}
	return output.PrintAPISuccess(w, map[string]any{
		"extension": map[string]any{"type": ext.Type, "name": ext.Name},
		"status":    resp.Status,
	}, format, "")
}
