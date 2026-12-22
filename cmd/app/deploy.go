package appcmd

import (
	"context"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func newCmdDeploy(f *cmdutil.Factory) *cobra.Command {
	var (
		path      string
		debug     bool
		noRelease bool
	)
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Build and deploy extensions",
		Long: `Build the project's extensions, register them as a new app version and
release it to every store that installed the app. It deploys from your current
store (pick another store with --profile). With --no-release the version is
only registered; release it later with 'shoplazza app release'.

Exit code: 0 when the release succeeded or is still processing stores
(see 'app release status'); non-zero when any extension failed.`,
		Example: `  # Build and deploy from the project root
  shoplazza app deploy

  # Deploy a project at a path, building extensions in debug mode
  shoplazza app deploy --path ./my-app --debug

  # Register the new version only; release it later with 'app release'
  shoplazza app deploy --no-release`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()

			p, err := openProject(path)
			if err != nil {
				return err
			}

			cfg, ex := activeAppConfig(cmd, p)
			if ex != nil {
				return ex
			}

			// The target store: --profile, SHOPLAZZA_CLI_PROFILE or the current
			// profile. The human-only confirmation comes once the extensions are
			// scanned (below), so a release can list what goes online and offline.
			targetStore, err := appTargetStore(f, cmd)
			if err != nil {
				return err
			}

			d, err := dashboardClient(ctx, f, cmd)
			if err != nil {
				return err
			}
			cid := cfg.ClientID
			pid, ex := ensurePartnerID(ctx, d, cfg)
			if ex != nil {
				return ex
			}

			store, err := storeClient(ctx, f, targetStore)
			if err != nil {
				return err
			}
			// version/generate needs the numeric store_id; without it the backend
			// defaults to store 0 and 500s. Resolve it here and surface a resolution
			// failure rather than swallowing it (empty store_id → confusing 500).
			storeID, sErr := resolveStoreID(ctx, f, targetStore)
			if sErr != nil {
				return sErr
			}

			// Partner-openapi client (app token + app-client-id header), used by
			// the theme connection + function create/commit legs. GetAppConfig
			// yields the client_secret + partner_id needed for the app-token
			// acquisition chain that partnerOpenapiClient triggers.
			appCfg, err := d.GetAppConfig(ctx, pid, cid)
			if err != nil {
				return apiError(err)
			}
			partner, err := partnerOpenapiClient(ctx, f, cid, appCfg.ClientSecret, appCfg.PartnerID, f.AuthClient.BaseURL)
			if err != nil {
				return err
			}

			locals, scanErr := app.ScanLocalExtensions(p.Root)
			if scanErr != nil {
				return scanErr
			}
			// The extension name is its identity on the server: reject empty or
			// same-type duplicate names before anything is built (the name format
			// is checked once the server is known to enforce it).
			if vErr := app.ValidateLocalHandles(locals); vErr != nil {
				return vErr
			}
			// v1-compat: warn + drop ids for extensions whose legacy config names a
			// different app than the one being deployed to.
			locals = reconcileExtensionApps(warnWriter(f), locals, cid)

			// Human-only confirmation; non-interactive callers proceed unchanged.
			// A release lists the extensions going online and offline first.
			if noRelease {
				if err := cmdutil.ConfirmDestructive(f,
					"Register a new version of this app from "+targetStore+" without releasing it? Installed stores keep the current version."); err != nil {
					return err
				}
			} else if err := confirmRelease(ctx, f, cmd.ErrOrStderr(), releaseTarget{d: d, pid: pid, cid: cid, storeID: storeID},
				func([]app.Extension) ([]app.Extension, error) { return localsAsExtensions(locals), nil },
				"Deploy and release a new version of this app from "+targetStore+" to every store that installed it?"); err != nil {
				return err
			}

			res, ex := app.Deploy(ctx, app.DeployDeps{
				Dashboard:   d,
				Store:       store,
				Partner:     partner,
				HTTPClient:  &http.Client{Timeout: 60 * time.Second},
				PartnerID:   pid,
				ClientID:    cid,
				StoreID:     storeID,
				ProjectRoot: p.Root,
				Locals:      locals,
				NoRelease:   noRelease,
				Warn:        cmd.ErrOrStderr(),
				Progress:    output.NewProgress(cmd.ErrOrStderr()),
				BuildArtifact: func(ctx context.Context, l app.LocalExt) (string, *output.ExitError) {
					return app.BuildArtifactFor(ctx, p.Root, l, debug)
				},
			})
			if ex != nil {
				return ex
			}
			return output.PrintAPISuccess(cmd.OutOrStdout(), res, cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to deploy (name segment; overrides the active config for this run only, not persisted)")
	cmd.Flags().BoolVar(&debug, "debug", false, "Build extensions in debug mode")
	cmd.Flags().BoolVar(&noRelease, "no-release", false, "Register the new version without releasing it to stores")
	return cmd
}

// localsAsExtensions is the release-preview target of a deploy: the local
// extensions by (type, name); their versions are generated later.
func localsAsExtensions(locals []app.LocalExt) []app.Extension {
	out := make([]app.Extension, 0, len(locals))
	for _, l := range locals {
		out = append(out, app.Extension{ExtensionType: l.Type, ExtensionName: l.Name})
	}
	return out
}
