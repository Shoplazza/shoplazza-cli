package checkoutext

import (
	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
)

func newCmdUndeploy(f *cmdutil.Factory) *cobra.Command {
	var extID string
	cmd := &cobra.Command{
		Use:   "undeploy",
		Short: "Withdraw the private dev version on the current store",
		Long:  "Withdraw the private (dev) version of a checkout extension on the current store only; requires --extension-id. Stores that installed the app keep running the published version, and so does this store if it has the app installed. To stop an extension on every store, run 'shoplazza app extension deactivate'.",
		Example: `  # Preview the undeploy request without sending
  shoplazza checkout-extension undeploy --extension-id ext_123 --dry-run

  # Withdraw the private version on the current store
  shoplazza checkout-extension undeploy --extension-id ext_123`,
		PreRunE: authPreRun(f),
		RunE: func(cmd *cobra.Command, _ []string) error {
			// A human picks the extension from the server; non-interactive callers
			// must pass --extension-id.
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "extension-id", Title: "Extension to undeploy", Picker: extensionOptions},
			); err != nil {
				return err
			}
			// Human-only confirmation; agents/pipes/CI proceed unchanged and
			// --dry-run (handled inside fireAndPrint) never reaches here.
			if !cmdutil.IsDryRun(cmd) {
				if err := cmdutil.ConfirmDestructive(f,
					"Withdraw the private version of extension "+extID+" on the current store? Stores that installed the app are not affected."); err != nil {
					return err
				}
			}
			return fireAndPrint(cmd, f, client.RawRequest{
				Method: "POST",
				Path:   "/openapi/checkout_extensions/undeploy",
				Data:   map[string]any{"extension": map[string]any{"extension_id": extID}},
			})
		},
	}
	cmd.Flags().StringVar(&extID, "extension-id", "", "Server-side extension id")
	addDryRunFlag(cmd) // no --store-domain: undeploy acts on the current store
	return cmd
}
