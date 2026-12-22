package appcmd

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const (
	// versionsPageSize / versionsMaxPages bound the scan for the current
	// version in the release preview.
	versionsPageSize = 50
	versionsMaxPages = 10
)

// releaseTarget resolves the app this release command acts on.
type releaseTarget struct {
	d   *app.Dashboard
	pid string
	cid string
	// storeID rides the preview's extensions/resolve call when known.
	storeID string
}

func resolveReleaseTarget(cmd *cobra.Command, f *cmdutil.Factory, path string) (releaseTarget, error) {
	ctx := cmd.Context()
	p, err := openProject(path)
	if err != nil {
		return releaseTarget{}, err
	}
	cfg, ex := activeAppConfig(cmd, p)
	if ex != nil {
		return releaseTarget{}, ex
	}
	d, err := dashboardClient(ctx, f, cmd)
	if err != nil {
		return releaseTarget{}, err
	}
	pid, ex := ensurePartnerID(ctx, d, cfg)
	if ex != nil {
		return releaseTarget{}, ex
	}
	return releaseTarget{d: d, pid: pid, cid: cfg.ClientID}, nil
}

func newCmdRelease(f *cmdutil.Factory) *cobra.Command {
	var version, path string
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Release or roll back to an app version, and track releases",
		Long: `Release an existing app version to every store that installed the app.

Releasing an older version is a rollback. The stores end up exactly on that
version: extensions it lacks go offline. A release with failed extensions or
stores can be retried; only the failed parts are redone.

Exit code: 0 when the release succeeded or is still processing stores
(see 'app release status'); non-zero when any extension failed.`,
		Example: `  # Release (or roll back to) version 1.3.0
  shoplazza app release --version 1.3.0

  # Show the latest release's progress
  shoplazza app release status

  # Redo the failed extensions and stores of a release
  shoplazza app release retry 742`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			if version == "" {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"--version is required", "run 'shoplazza app versions' to list the app's versions").WithParam("version")
			}
			t, err := resolveReleaseTarget(cmd, f, path)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if cmdutil.Interactive(f) {
				// Only the preview needs the store: extensions/resolve requires it.
				t.storeID = previewStoreID(ctx, f, cmd, cmd.ErrOrStderr())
			}
			target := func([]app.Extension) ([]app.Extension, error) {
				resp, err := t.d.GetExtensionVersions(ctx, t.pid, t.cid, map[string]any{"app_version": version})
				return resp.Extensions, err
			}
			if err := confirmRelease(ctx, f, cmd.ErrOrStderr(), t, target,
				fmt.Sprintf("Release version %s to every store that installed this app?", version)); err != nil {
				return err
			}
			return runReleaseCreate(ctx, t, version, cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd))
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "App version to release or roll back to (required)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to release under (name segment; overrides the active config for this run only, not persisted)")
	cmd.AddCommand(newCmdReleaseStatus(f), newCmdReleaseRetry(f))
	return cmd
}

func newCmdReleaseStatus(f *cmdutil.Factory) *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "status [<release_id>]",
		Short: "Show a release's progress (default: the latest release)",
		Long:  "Show each extension's result in a release; function extensions report processed and failed store counts. Always exits 0 when the release is found.",
		Example: `  # Latest release
  shoplazza app release status

  # A specific release
  shoplazza app release status 742`,
		Args:    cobra.MaximumNArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReleaseTarget(cmd, f, path)
			if err != nil {
				return err
			}
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			return runReleaseStatus(cmd.Context(), t, id, cmd.OutOrStdout(), cmdutil.GetFormat(cmd))
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to use (name segment; overrides the active config for this run only, not persisted)")
	return cmd
}

func runReleaseStatus(ctx context.Context, t releaseTarget, id string, w io.Writer, format string) error {
	if id == "" {
		// The server lists releases newest first (by id), so the first is the latest.
		list, err := t.d.GetReleases(ctx, t.pid, t.cid, 0, 1)
		if err != nil {
			return apiError(err)
		}
		if len(list.Releases) == 0 {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				"this app has no releases yet", "run 'shoplazza app deploy' or 'shoplazza app release --version <v>'")
		}
		return output.PrintAPISuccess(w, map[string]any{"release": list.Releases[0]}, format, "")
	}
	rel, err := t.d.GetRelease(ctx, t.pid, t.cid, id)
	if err != nil {
		return apiError(err)
	}
	return output.PrintAPISuccess(w, map[string]any{"release": rel}, format, "")
}

func newCmdReleaseRetry(f *cmdutil.Factory) *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "retry <release_id>",
		Short: "Redo only the failed extensions and stores of a release",
		Long:  "Retry a partially failed or failed release. Only the latest release of the app can be retried; succeeded extensions and stores are not touched.",
		Example: `  # Retry release 742
  shoplazza app release retry 742`,
		Args:    cobra.ExactArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := resolveReleaseTarget(cmd, f, path)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if cmdutil.Interactive(f) {
				if cur, gErr := t.d.GetRelease(ctx, t.pid, t.cid, args[0]); gErr == nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "Release %s (version %s, %s)\n", cur.ID, cur.Version, cur.Status)
				}
			}
			if err := cmdutil.ConfirmDestructive(f,
				fmt.Sprintf("Retry the failed extensions and stores of release %s?", args[0])); err != nil {
				return err
			}
			return runReleaseRetry(ctx, t, args[0], cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd))
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to use (name segment; overrides the active config for this run only, not persisted)")
	return cmd
}

func runReleaseCreate(ctx context.Context, t releaseTarget, version string, w, errW io.Writer, format string) error {
	rel, err := t.d.CreateRelease(ctx, t.pid, t.cid, version)
	if err != nil {
		return apiError(err)
	}
	return printReleaseResult(&rel, w, errW, format)
}

func runReleaseRetry(ctx context.Context, t releaseTarget, id string, w, errW io.Writer, format string) error {
	rel, err := t.d.RetryRelease(ctx, t.pid, t.cid, id)
	if err != nil {
		return apiError(err)
	}
	return printReleaseResult(&rel, w, errW, format)
}

// printReleaseResult applies the release exit-code rule, printing the release
// on stdout unless it failed (the failure envelope carries it then).
func printReleaseResult(rel *app.Release, w, errW io.Writer, format string) error {
	if ex := app.ReleaseOutcome(rel, errW); ex != nil {
		return ex
	}
	return output.PrintAPISuccess(w, map[string]any{"release": rel}, format, "")
}

// previewStoreID resolves the target store's id the way deploy does (--profile,
// SHOPLAZZA_CLI_PROFILE or the current profile; cmd may be nil). It only feeds
// the release preview, so a failure is a warning, not a stop.
func previewStoreID(ctx context.Context, f *cmdutil.Factory, cmd *cobra.Command, warn io.Writer) string {
	targetStore, err := appTargetStore(f, cmd)
	if err == nil {
		var id string
		if id, err = resolveStoreID(ctx, f, targetStore); err == nil {
			return id
		}
	}
	fmt.Fprintf(warn, "warning: cannot resolve the current store, so the preview cannot tell which extensions come back online: %v\n", err)
	return ""
}

// confirmRelease shows which extensions go online and offline, then asks for
// confirmation. Non-interactive runs skip both. A preview that cannot be built
// does not block the release; the plain question is asked instead.
func confirmRelease(ctx context.Context, f *cmdutil.Factory, w io.Writer, t releaseTarget,
	target func(live []app.Extension) ([]app.Extension, error), title string) error {
	if !cmdutil.Interactive(f) {
		return nil
	}
	plan, err := previewRelease(ctx, t, target, w)
	if err != nil {
		fmt.Fprintf(w, "notice: cannot preview the extensions this release changes: %v\n", err)
	} else {
		plan.Render(w)
	}
	return cmdutil.ConfirmDestructive(f, title)
}

// previewRelease diffs the target extensions against the released version.
// Sources: GET /versions (is_current) for the released version,
// GET /extension_versions?app_version= for its extensions, then for the target
// extensions that are not live: POST extensions/resolve (identity_status
// deactivated = back online), and only when some lack a status (older server
// or failed resolve) GET /extension_versions (no version) as the fallback.
func previewRelease(ctx context.Context, t releaseTarget,
	target func(live []app.Extension) ([]app.Extension, error), warn io.Writer) (app.ReleasePlan, error) {
	cur, err := currentVersion(ctx, t)
	if err != nil {
		return app.ReleasePlan{}, err
	}
	liveResp, err := t.d.GetExtensionVersions(ctx, t.pid, t.cid, map[string]any{"app_version": cur})
	if err != nil {
		return app.ReleasePlan{}, err
	}
	live := liveResp.Extensions
	tgt, err := target(live)
	if err != nil {
		return app.ReleasePlan{}, err
	}
	candidates := app.NotLive(tgt, live)
	identity := resolveIdentity(ctx, t, candidates, warn)
	var known []app.Extension
	for _, e := range candidates {
		if identity[app.PlanKey(e)] == "" {
			resp, err := t.d.GetExtensionVersions(ctx, t.pid, t.cid, map[string]any{})
			if err != nil {
				return app.ReleasePlan{}, err
			}
			known = resp.Extensions
			break
		}
	}
	return app.PlanRelease(tgt, live, known, identity), nil
}

// resolveIdentity asks extensions/resolve for the identity status of exts,
// keyed by app.PlanKey. It is best effort: a failed call is warned about on
// warn, and it (or an older server without identity_status) leaves statuses
// empty so the caller falls back. No local_id is sent: a preview must not
// trigger the server's registration of a local id.
func resolveIdentity(ctx context.Context, t releaseTarget, exts []app.Extension, warn io.Writer) map[string]string {
	out := map[string]string{}
	if len(exts) == 0 {
		return out
	}
	items := make([]app.ResolveItem, 0, len(exts))
	for _, e := range exts {
		items = append(items, app.ResolveItem{Type: e.ExtensionType, Handle: e.ExtensionName})
	}
	resp, err := t.d.ResolveExtensions(ctx, t.pid, t.cid, t.storeID, false, items)
	if err != nil {
		fmt.Fprintf(warn, "warning: cannot check which extensions were taken offline: %v\n", err)
		return out
	}
	for _, r := range resp.Extensions {
		out[r.Type+"/"+r.Handle] = r.IdentityStatus
	}
	return out
}

// currentVersion returns the version marked is_current. The list is newest
// first, so the scan stops at versionsMaxPages pages: a current version older
// than that, or none at all, is an error naming which case it is.
func currentVersion(ctx context.Context, t releaseTarget) (string, error) {
	for page := 0; page < versionsMaxPages; page++ {
		resp, err := t.d.GetVersions(ctx, t.pid, t.cid, page*versionsPageSize, versionsPageSize)
		if err != nil {
			return "", err
		}
		for _, v := range resp.Versions {
			if v.IsCurrent {
				return v.Version, nil
			}
		}
		if !resp.HasMore {
			return "", fmt.Errorf("the server reports no released version")
		}
	}
	return "", fmt.Errorf("no released version found among the latest %d versions", versionsPageSize*versionsMaxPages)
}
