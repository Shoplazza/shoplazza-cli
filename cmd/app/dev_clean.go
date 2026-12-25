package appcmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func newCmdDevClean(f *cmdutil.Factory) *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Undo what app dev put on the current store (or the --profile store)",
		Long: `Take the dev versions of the app's extensions off the current store, so the
store goes back to how it was before 'shoplazza app dev'.

  checkout, checkout_post_purchase  the dev version is taken off the store;
                                    checkout_post_purchase also stops redirecting to the app
  function                          unbound from the store, or rebound to the released
                                    version when the store has a release installed
  theme                             nothing to clean: app dev publishes theme extensions app-wide

The app stays installed, and a released version installed on the store keeps
working. Only stores under your partner account can be cleaned. Running it
again is safe.`,
		Example: `  # Clean the current store
  shoplazza app dev clean

  # Clean another store you ran app dev on
  shoplazza app dev clean --profile other-store

  # Clean for a project at another path
  shoplazza app dev clean --path ./my-app`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			p, err := openProject(path)
			if err != nil {
				return err
			}
			_, cfg, ex := resolveAppConfigNamed(cmd, p)
			if ex != nil {
				return ex
			}
			d, err := dashboardClient(ctx, f, cmd)
			if err != nil {
				return err
			}
			pid, ex := ensurePartnerID(ctx, d, cfg)
			if ex != nil {
				return ex
			}
			targetStore, err := appTargetStore(f, cmd)
			if err != nil {
				return err
			}
			storeID, err := resolveStoreID(ctx, f, targetStore)
			if err != nil {
				return err
			}
			if err := cmdutil.ConfirmDestructive(f,
				"Take the dev versions of this app's extensions off "+targetStore+"?"); err != nil {
				return err
			}

			res, err := d.DevClean(ctx, pid, cfg.ClientID, storeID)
			if err != nil {
				return apiError(err)
			}
			return printDevClean(cmd.OutOrStdout(), res, cmdutil.GetFormat(cmd))
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to clean for (name segment; overrides the active config for this run only, not persisted)")
	return cmd
}

// printDevClean prints the result when every extension was cleaned. When any
// failed it prints nothing and returns an error carrying the whole result, so
// stdout never says ok:true on a non-zero exit.
func printDevClean(w io.Writer, res app.DevCleanResp, format string) error {
	failed := res.Failed()
	if len(failed) == 0 {
		return output.PrintAPISuccess(w, res, format, "")
	}
	// pretty errors show only the message, so it names each reason.
	said := make([]string, 0, len(failed))
	for _, e := range failed {
		s := fmt.Sprintf("%s (%s)", e.ExtensionName, e.ExtensionType)
		if e.Message != "" {
			s += ": " + e.Message
		}
		said = append(said, s)
	}
	return output.ErrWithHint(output.ExitAPI, output.TypeAPI,
		fmt.Sprintf("could not clean %d extension(s): %s", len(failed), strings.Join(said, "; ")),
		"Run 'shoplazza app dev clean' again; it only redoes what is left.").
		WithField("installed", res.Installed).
		WithField("extensions", res.Extensions)
}
