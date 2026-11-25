package themeext

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/ossupload"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/watch"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/themedev"
	te "github.com/Shoplazza/shoplazza-cli/v2/internal/themeext"
)

func newCmdServe(f *cmdutil.Factory) *cobra.Command {
	var projectRoot, themeID string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Push a dev build, then live-sync each saved file (create/update/delete)",
		Long:  "Push a dev build of the theme extension and watch theme-app/, syncing each saved file to the current store; --theme-id is required and prints the preview URLs. Long-running until interrupted.",
		Example: `  # Serve the extension against a theme for live preview
  shoplazza theme-extension serve --theme-id 123456`,
		// Long-running watch process.
		Annotations: map[string]string{cmdutil.AnnotationNotScannable: "true"},
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return requireLogin(cmd.Context(), f)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			// A human with no --theme-id picks from the store's themes; non-interactive
			// callers still get the structured missing-flag error (fail-fast). Resolved
			// here, not in PreRunE, because the picker lists themes with the store token
			// that requireLogin just validated.
			if err := cmdutil.ResolveFlags(cmd, f, cmdutil.PromptField{
				Flag: "theme-id", Title: "Theme to preview the extension on", Picker: themeOptions,
			}); err != nil {
				return err
			}
			root := projectRoot
			cfg, err := te.ReadConfig(root)
			if err != nil {
				return te.ConfigReadError(root, err)
			}
			// serve always targets the current store (no --store-domain flag);
			// storeClient("") falls back to the current profile's store.
			store, domain, cErr := storeClient(ctx, f, "")
			if cErr != nil {
				return cErr
			}

			// All human output for this long-running dev loop — push progress, the
			// preview banner, and per-file "synced:" lines — goes to stderr; stdout
			// stays clean (serve emits no structured data).
			prog := output.NewProgress(cmd.ErrOrStderr())

			// Build+upload+(register if first time)+initial dev-doctree push.
			pushFull := func() *output.ExitError {
				zip := prog.Begin("Zipping theme-app")
				zipPath, zErr := te.ZipThemeApp(root)
				if zErr != nil {
					zip.Fail()
					if errors.Is(zErr, te.ErrThemeAppMissing) {
						return output.ErrValidation("zip theme-app/: %v (is there a theme-app/ directory?)", zErr)
					}
					return output.ErrInternal("zip theme-app/: %v", zErr)
				}
				zip.Done()

				upStep := prog.Begin("Uploading theme-app")
				up := &ossupload.Uploader{Client: store, HTTPClient: &http.Client{Timeout: 60 * time.Second}}
				resourceURL, uErr := up.Upload(ctx, zipPath)
				if uErr != nil {
					upStep.Fail()
					return uErr
				}
				upStep.Done()
				// Uploaded — best-effort removal keeps .te-build/ from growing one
				// zip per serve. Kept on failure above for debugging.
				_ = os.Remove(zipPath)

				if cfg.ExtensionID == "" {
					reg := prog.Begin("Registering extension")
					res, rErr := te.Register(ctx, store, root, cfg.Name, resourceURL, "", "", app.ThemeVersionTaskPollInterval, app.ThemeVersionTaskMaxPolls)
					if rErr != nil {
						reg.Fail()
						return rErr
					}
					reg.Done()
					// Use the id Register returns (already persisted to the toml); re-reading
					// risks a zero-value cfg, leaving PushDevDoctree with an empty id.
					cfg.ExtensionID = res.ExtensionID
				}

				push := prog.Begin("Pushing dev doctree")
				if ex := te.PushDevDoctree(ctx, store, cfg.ExtensionID, resourceURL, app.ThemeVersionTaskPollInterval, app.ThemeVersionTaskMaxPolls); ex != nil {
					push.Fail()
					return ex
				}
				push.Done()
				return nil
			}
			if ex := pushFull(); ex != nil {
				return ex
			}
			// Watch theme-app/ and sync each change incrementally via the per-file
			// dev-doc endpoints: create→POST, update→PATCH, delete→DELETE (v1 parity:
			// lib/theme-extension startWatcher). Per-file errors go to stderr and the
			// dev loop continues — a transient push failure shouldn't kill the
			// watcher. assets-manifest.json is build output → ignored, as v1.
			themeApp := filepath.Join(root, "theme-app")

			// Print v1's two preview URLs (Admin + Storefront, keyed on theme_id +
			// ext_debug; --theme-id is required by PreRunE).
			printServeBanner(cmd.ErrOrStderr(), domain, cfg.ExtensionID, themeID)

			filter := themedev.NewFilter(cmd.ErrOrStderr())

			// pushFull just uploaded the whole tree, so seed every file's hash as
			// "already synced". Then metadata-only events whose content is unchanged
			// are skipped instead of re-pushing identical bytes.
			dedup := doc.NewDeduper()
			themedev.Seed(dedup, themeApp, filter)

			onFile := func(op string) func(string) {
				return func(rel string) {
					themedev.SyncFile(ctx, store, cfg.ExtensionID, themeApp, op, rel, dedup,
						cmd.ErrOrStderr(), cmd.ErrOrStderr())
				}
			}
			// Fatal watcher errors (EMFILE, watcher loss, permission revoked) must
			// not be silently ignored — surface them and stop, instead of blocking
			// forever on a dead watcher. Mirrors themes serve's OnError handling.
			watchErrCh := make(chan error, 1)
			stop, wErr := watch.Watch(themeApp, watch.WatchOptions{Filter: filter}, watch.Callback{
				OnCreate: onFile("create"),
				OnUpdate: onFile("update"),
				OnDelete: onFile("delete"),
				OnError: func(werr error) {
					select {
					case watchErrCh <- werr:
					default:
					}
				},
			})
			if wErr != nil {
				return output.ErrInternal("start watcher: %v", wErr)
			}
			defer stop()
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Listening for file changes ...")
			select {
			case <-ctx.Done():
			case werr := <-watchErrCh:
				return output.ErrInternal("watcher stopped: %v", werr)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&themeID, "theme-id", "t", "", "Theme to preview the extension on (required); prints the v1-style Admin + Storefront preview URLs")
	cmd.Flags().StringVar(&projectRoot, "path", ".", "te project root")
	return cmd
}

// printServeBanner prints te serve's two preview URLs in the same plain style as
// `themes serve`. The Admin (/admin/card) and Storefront (?preview_theme_id)
// URLs carry theme_id + ext_debug=<extensionID>. themeID is always present —
// PreRunE requires --theme-id.
func printServeBanner(w io.Writer, domain, extensionID, themeID string) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Admin preview — open in the Theme Editor:")
	fmt.Fprintf(w, "   https://%s/admin/card?theme_id=%s&ext_debug=%s\n", domain, themeID, extensionID)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Storefront preview — open in your browser:")
	fmt.Fprintf(w, "   https://%s?preview_theme_id=%s&ext_debug=%s\n", domain, themeID, extensionID)
	fmt.Fprintln(w)
}
