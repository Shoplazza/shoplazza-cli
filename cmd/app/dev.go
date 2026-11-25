package appcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/devserver"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/fsx"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/tunnel"
)

const (
	devBasePort     = 3457
	devAppPath      = "/auth"
	devCallbackPath = "/auth/callback"
)

func newCmdDev(f *cmdutil.Factory) *cobra.Command {
	var (
		path           string
		debug          bool
		ngrokAuthToken string
		writeURLs      bool
		themeID        string
		livereloadPort int
	)
	cmd := &cobra.Command{
		Use:   "dev",
		Short: "Run the app in development mode",
		Long: `Run the app locally against your current store, opening a public tunnel and serving the OAuth install flow until you stop it.

Checkout and function extensions are published privately to the current store:
its real buyers see them at once, so use a development store. Theme extensions
are pushed to their dev documents only (no version) and then watched: each
save is synced and the preview (printed URL, ext_debug + ext_livereload)
reloads through a local livereload server on --livereload-port.`,
		Example: `  # Start the dev server from the project root
  shoplazza app dev

  # Run from a path and record the tunnel URLs into the config
  shoplazza app dev --path ./my-app --write-urls`,
		Args: cobra.NoArgs,
		// Long-running local dev server.
		Annotations: map[string]string{cmdutil.AnnotationNotScannable: "true"},
		PreRunE:     func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if ex := validateLiveReloadPort(livereloadPort); ex != nil {
				return ex
			}

			p, err := openProject(path)
			if err != nil {
				return err
			}

			configName, cfg, ex := resolveAppConfigNamed(cmd, p)
			if ex != nil {
				return ex
			}

			d, err := dashboardClient(ctx, f)
			if err != nil {
				return err
			}
			cid := cfg.ClientID
			pid, ex := ensurePartnerID(ctx, d, cfg)
			if ex != nil {
				return ex
			}

			targetStore, err := resolveTargetStore(f.Config.CurrentStoreDomain())
			if err != nil {
				return err
			}
			store, err := storeClient(ctx, f, targetStore)
			if err != nil {
				return err
			}
			// version/generate needs the numeric store_id; surface a resolution
			// failure instead of swallowing it (empty store_id → backend 500). See deploy.go.
			storeID, sErr := resolveStoreID(ctx, f, targetStore)
			if sErr != nil {
				return sErr
			}

			// GetAppConfig yields client_secret + partner_id. The secret feeds
			// BOTH the app-token chain (partnerOpenapiClient) and the OAuth
			// handler's token exchange. It is never persisted.
			appCfg, err := d.GetAppConfig(ctx, pid, cid)
			if err != nil {
				return apiError(err)
			}

			// App-info header (stderr, so the stdout JSON envelope stays clean):
			// name/client-id/partner-id are all in hand before the tunnel comes up.
			fmt.Fprintf(cmd.ErrOrStderr(), "App:        %s\nClient ID:  %s\nPartner ID: %s\n\n",
				appCfg.Name, cid, pid)

			// Progress reporter for the tunnel/binary-download steps. Writes to
			// stderr; on a TTY it shows a live elapsed timer per step, otherwise
			// one static line per step.
			prog := output.NewProgress(cmd.ErrOrStderr())
			partnerClient, err := partnerOpenapiClient(ctx, f, cid, appCfg.ClientSecret, appCfg.PartnerID, f.AuthClient.BaseURL)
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
			fmt.Fprint(cmd.ErrOrStderr(), devStoreRiskNotice(locals, targetStore))

			// Load <root>/.env so NGROK_AUTHTOKEN / NGROK_DOMAIN are available to
			// the ngrok tunnel fallback. Best-effort: never overrides real env, and
			// a missing file is not an error.
			loadDotEnv(filepath.Join(p.Root, ".env"))

			// Resolve the ngrok authtoken: --ngrok-authtoken wins, else the
			// env/.env value. When the flag is given, persist it to <root>/.env
			// (key NGROK_AUTHTOKEN) so later runs reuse it without re-passing the
			// flag (v1 parity: v1 prompts then writes .env). It is only consumed if
			// the primary cloudflared tunnel fails and the ngrok fallback runs.
			ngrokToken := ngrokAuthToken
			if ngrokToken == "" {
				ngrokToken = os.Getenv("NGROK_AUTHTOKEN")
			}
			if ngrokAuthToken != "" {
				envPath := filepath.Join(p.Root, ".env")
				if werr := upsertDotEnv(envPath, "NGROK_AUTHTOKEN", ngrokAuthToken); werr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not save ngrok authtoken to %s: %v\n", envPath, werr)
				} else {
					fmt.Fprintf(cmd.ErrOrStderr(), "saved ngrok authtoken to %s — keep this file out of version control\n", envPath)
				}
			}

			// Ordering: the OAuth redirect_uri needs the tunnel URL, which needs the
			// port. So: bind the port FIRST, open the tunnel, build the handler with
			// the tunnel-derived redirect_uri, THEN serve.
			srv := devserver.New()
			port, lErr := srv.Listen(devBasePort)
			if lErr != nil {
				return output.ErrInternal("failed to bind dev server port: %v", lErr)
			}
			// From here on the listener is live: shut it down on EVERY exit path.
			// On the success path this defer runs only after the signal wait below
			// ends, so it never kills a running dev server early.
			defer func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := srv.Shutdown(shutdownCtx); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "dev server shutdown: %v\n", err)
				}
			}()

			// cloudflared primary, ngrok fallback (mirrors tunnel.Default()), but
			// with the resolved authtoken injected so ngrok can run without an
			// ambient env var.
			tun, tErr := tunnel.Open(ctx, port, &tunnel.Cloudflared{Progress: prog}, &tunnel.Ngrok{Token: ngrokToken, Progress: prog})
			if tErr != nil {
				return tErr
			}
			// Same discipline for the tunnel process.
			defer func() {
				if tun.Close != nil {
					_ = tun.Close()
				}
			}()

			// Config.Scopes is already the v1-format space-separated string the
			// OAuth handler forwards verbatim (template default:
			// "read_customer write_cart_transform").
			scopes := cfg.Scopes
			handler := app.NewOAuthHandler(app.OAuthConfig{
				ClientID:     cid,
				ClientSecret: appCfg.ClientSecret,
				RedirectURI:  tun.URL + devCallbackPath,
				Scopes:       scopes,
				InstallPath:  devAppPath,
				CallbackPath: devCallbackPath,
			})
			srv.Serve(handler)

			res, dErr := app.DevReport(ctx, app.DeployDeps{
				Dashboard:   d,
				Store:       store,
				Partner:     partnerClient,
				HTTPClient:  &http.Client{Timeout: 60 * time.Second},
				PartnerID:   pid,
				ClientID:    cid,
				StoreID:     storeID,
				ProjectRoot: p.Root,
				Locals:      locals,
				Warn:        cmd.ErrOrStderr(),
				IsDev:       true,
				Progress:    prog,
				BuildArtifact: func(ctx context.Context, l app.LocalExt) (string, *output.ExitError) {
					return app.BuildArtifactFor(ctx, p.Root, l, debug)
				},
			}, tun.URL, devAppPath, devCallbackPath)
			if dErr != nil {
				return dErr
			}

			// --write-urls is local-only and best-effort, like the .env write.
			var writtenConfig string
			if writeURLs {
				if wErr := writeDevURLs(p, configName, res.AppURL, res.RedirectURL); wErr != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not write tunnel URLs to %s: %v\n", configName, wErr)
				} else {
					writtenConfig = configName
				}
			}

			if err := output.PrintAPISuccess(cmd.OutOrStdout(), res, cmdutil.GetFormat(cmd), ""); err != nil {
				return err
			}
			// The URLs must be registered before the install link can complete OAuth.
			fmt.Fprint(cmd.ErrOrStderr(), devNextSteps(res, p.Root, writtenConfig))

			// Block until SIGINT/SIGTERM; the deferred cleanup above then closes
			// the tunnel and gracefully shuts the dev server down.
			waitCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()

			// Theme extensions hot-reload: watch, push changes to the dev
			// documents, reload the preview.
			targets := themeDevTargets(p.Root, locals, res.Extensions, store, cmd.ErrOrStderr())
			session, tdErr := startThemeDev(waitCtx, targets, livereloadPort, cmd.ErrOrStderr())
			if tdErr != nil {
				return tdErr
			}
			defer session.Stop()
			printThemeDevBanner(cmd.ErrOrStderr(), targetStore, themeID, targets, livereloadPort)
			fmt.Fprintf(cmd.ErrOrStderr(), "\nDev server running on port %d. Press Ctrl+C to stop.\n", port)
			select {
			case <-waitCtx.Done():
			case werr := <-session.errs:
				return theme.ErrWatcherFatal(werr)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to run against (name segment; overrides the active config for this run only, not persisted)")
	cmd.Flags().BoolVar(&debug, "debug", false, "Build extensions in debug mode")
	cmd.Flags().StringVar(&themeID, "theme-id", "", "Theme to put in the theme extensions' preview URL (see 'shoplazza themes list')")
	cmd.Flags().IntVar(&livereloadPort, "livereload-port", devLiveReloadPort, "Local port of the livereload server the theme extension preview connects to")
	cmd.Flags().BoolVar(&writeURLs, "write-urls", false,
		"Write this session's tunnel App URL / Redirect URL into the active config's [dashboard] section "+
			"(local file only — run 'shoplazza app config push' to sync them to the Partner dashboard)")
	cmd.Flags().StringVar(&ngrokAuthToken, "ngrok-authtoken", "",
		"Your personal ngrok authtoken (get it at https://dashboard.ngrok.com/get-started/your-authtoken). "+
			"Saved to <project>/.env as NGROK_AUTHTOKEN and reused on later runs, so you only pass it once. "+
			"Used ONLY as a fallback when the primary cloudflared tunnel can't start.")
	return cmd
}

// devStoreRiskNotice warns that checkout and function extensions are published
// to the store for real (they have no dev-only channel): its buyers see the
// change at once. Theme extensions only reach the preview, so a theme-only
// project gets no notice.
func devStoreRiskNotice(locals []app.LocalExt, store string) string {
	for _, l := range locals {
		if l.Type == "checkout" || l.Type == "function" {
			return fmt.Sprintf("notice: checkout and function extension changes are published to store %s; "+
				"real buyers on that store see them at once. Use a development store.\n\n", store)
		}
	}
	return ""
}

// writeDevURLs merges the tunnel URLs into configName's [dashboard].
func writeDevURLs(p *project.Project, configName, appURL, redirectURL string) error {
	set := map[string]any{project.DashboardKey: map[string]any{"app_url": appURL, "redirect_url": redirectURL}}
	return p.UpdateConfig(configName, set)
}

// devNextSteps renders the post-tunnel guidance; writtenConfig is "" unless
// --write-urls succeeded.
func devNextSteps(res app.DevResult, root, writtenConfig string) string {
	step1 := fmt.Sprintf(
		"  1. Register the tunnel URLs on the Partner dashboard. Either set them manually:\n"+
			"       App URL:      %s\n"+
			"       Redirect URL: %s\n"+
			"     or re-run with --write-urls to record them in [dashboard], then sync\n"+
			"     (two lines so it works in every shell, incl. PowerShell):\n"+
			"       cd %s\n"+
			"       shoplazza app config push\n",
		res.AppURL, res.RedirectURL, root)
	if writtenConfig != "" {
		step1 = fmt.Sprintf(
			"  1. Tunnel URLs written to %s. Sync them to the Partner dashboard:\n"+
				"       cd %s\n"+
				"       shoplazza app config push\n",
			writtenConfig, root)
	}
	// Extension changes are pushed to the dev store by the /dev call above,
	// independent of the OAuth install — so iterating on extensions needs only a
	// refresh, NOT a reinstall. The install URL is first-install / app-auth only;
	// re-clicking it against an already-installed app is what misled developers
	// into thinking dev was "stuck". Lead with the refresh; demote the install.
	return "\nYour extension changes are already pushed to the dev store — just refresh\n" +
		"the checkout or storefront to see checkout and function changes. Theme\n" +
		"extensions sync on every save to the preview URLs below. Nothing else is\n" +
		"needed to iterate on extensions.\n" +
		"\nOnly for the app's own admin UI / OAuth (first install, or after the tunnel\n" +
		"URL changed):\n" + step1 +
		"  2. Open the install URL — skip this if the app is already installed:\n" +
		"       " + res.InstallURL + "\n"
}

// upsertDotEnv sets key=value in the .env file at path, preserving every other
// line (other keys, comments, blanks). An existing key is replaced in place;
// otherwise the pair is appended. A missing file is created with 0600 perms
// (the file holds a secret). The value is written verbatim to match
// loadDotEnv's parser, atomically — a crash mid-write must not truncate the
// user's .env. Mirrors v1's writeEnvWithDotenv.
func upsertDotEnv(path, key, value string) error {
	var lines []string
	replaced := false
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if k, _, ok := strings.Cut(trimmed, "="); ok && !strings.HasPrefix(trimmed, "#") && strings.TrimSpace(k) == key {
				lines = append(lines, key+"="+value)
				replaced = true
			} else {
				lines = append(lines, line)
			}
		}
	case errors.Is(err, os.ErrNotExist):
		// create below
	default:
		return err
	}
	if !replaced {
		// Trim trailing blank lines so appends don't accumulate gaps.
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, key+"="+value)
	}
	return fsx.WriteFileAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// loadDotEnv reads simple KEY=VALUE lines from path into the process env,
// setting only keys not already present (never overriding the real env). A
// missing file is not an error. Blank lines and '#' comments are skipped, and
// surrounding single/double quotes on the value are stripped.
func loadDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return // best-effort: absent .env is fine
	}
	defer file.Close()

	sc := bufio.NewScanner(file)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 {
			if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
				v = v[1 : len(v)-1]
			}
		}
		if k == "" {
			continue
		}
		if _, present := os.LookupEnv(k); !present {
			_ = os.Setenv(k, v)
		}
	}
}
