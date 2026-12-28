package appcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func newCmdConfig(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage app config files and the active config",
		Long: `Manage the project's app config files (shoplazza.app.*.toml): switch the active
config, link/create an app, and push dashboard settings.

Run a subcommand with --help for its options and examples.`,
	}
	cmd.AddCommand(newCmdConfigUse(f))
	cmd.AddCommand(newCmdConfigLink(f))
	cmd.AddCommand(newCmdConfigPush(f))
	return cmd
}

func newCmdConfigUse(f *cmdutil.Factory) *cobra.Command {
	var configName, path string
	cmd := &cobra.Command{
		Use:   "use",
		Short: "Switch the active app config (validated online)",
		Long:  "Switch the project's active app config to another shoplazza.app.<name>.toml, validating its client_id online before activating; omit --config for the base shoplazza.app.toml.",
		Example: `  # Switch to the base config
  shoplazza app config use

  # Switch to a named config (shoplazza.app.prod.toml)
  shoplazza app config use --config prod`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			// --config is a name segment → shoplazza.app.<name>.toml; empty = base config.
			fileName := "shoplazza.app.toml"
			if configName != "" {
				fileName = configFileForName(configName)
			}
			p, err := openProject(path)
			if err != nil {
				return err
			}
			d, err := dashboardClient(cmd.Context(), f, cmd)
			if err != nil {
				return err
			}
			return runConfigUse(cmd.Context(), d, p, fileName, cmd.OutOrStdout(), cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&configName, "config", "", "The name of the app configuration to switch to (default: the base shoplazza.app.toml)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	return cmd
}

func runConfigUse(ctx context.Context, d *app.Dashboard, p *project.Project, configName string, w io.Writer, format, jq string) error {
	cfg, err := p.ReadConfig(configName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				fmt.Sprintf("config %s not found in this project", configName),
				"run 'shoplazza app config link' to create it, or 'shoplazza app config use' without --config for the base config")
		}
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("cannot read %s: %v", configName, err),
			fmt.Sprintf("check the TOML syntax of %s", configName))
	}
	if cfg.ClientID == "" {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("%s has no client_id", configName),
			"run 'shoplazza app config link --client-id <id>' to populate it")
	}
	if _, err := d.GetCompleteInfo(ctx, cfg.ClientID); err != nil {
		return apiError(err).WithHint("check the client_id in " + configName + " and ensure you have access")
	}
	if err := p.SetActiveConfig(configName, cfg.ClientID); err != nil {
		return output.ErrInternal("failed to write app-state: %v", err)
	}
	return output.PrintBody(w, map[string]any{"active_config": configName, "client_id": cfg.ClientID}, format, jq)
}

// linkOpts holds the resolved flag values for `app config link`.
type linkOpts struct {
	ClientID   string
	Create     bool
	Name       string
	Partner    string
	ConfigName string
}

func runConfigLink(ctx context.Context, d *app.Dashboard, p *project.Project, o linkOpts, w io.Writer, format, jq string) error {
	ref, err := resolveAppRef(ctx, d, o.ClientID, o.Create, o.Name, o.Partner, "")
	if err != nil {
		return err
	}

	configName := linkTargetConfig(p, o.ConfigName, ref)
	// Merge semantics (same as init): relinking must not blank out hand-filled
	// scopes when the dashboard has none configured.
	set := map[string]any{"client_id": ref.ClientID, "partner_id": ref.PartnerID}
	extensionOnly := app.IsExtensionOnly(ref.AppType)
	if len(ref.Scopes) > 0 {
		set["scopes"] = strings.Join(ref.Scopes, " ")
	} else if existing, _ := p.ReadConfig(configName); existing.Scopes == "" && !extensionOnly {
		// No scopes from the dashboard or the target config: write the template
		// default. An extension-only app has no OAuth flow, so it gets none.
		set["scopes"] = project.DefaultScopes
	}
	// Merged into [dashboard]; other local keys survive.
	if dash := projectDashboard(ref); dash != nil {
		set[project.DashboardKey] = dash
	}
	// An extension-only app has no server: drop the server-only keys the file
	// may still hold from the app it linked before, or 'app config push' would
	// send that app's URLs to this one.
	var drop []string
	if extensionOnly {
		drop = serverOnlyDashboardKeys
	}
	if err := p.UpdateConfigDropping(configName, set, drop); err != nil {
		// An invalid --config name surfaces as the validation error it is;
		// anything else (encode/write) is an internal fault.
		var ee *output.ExitError
		if errors.As(err, &ee) {
			return ee
		}
		return output.ErrInternal("failed to write %s: %v", configName, err)
	}
	// Linking implies "use this app now" — activate it (client_id already validated).
	if err := p.SetActiveConfig(configName, ref.ClientID); err != nil {
		return output.ErrInternal("failed to write app-state: %v", err)
	}
	return output.PrintBody(w, map[string]any{"config": configName, "active_config": configName, "client_id": ref.ClientID, "partner_id": ref.PartnerID}, format, jq)
}

// linkTargetConfig: --config wins; else the active config when it already
// points at this app; else shoplazza.app.<name>.toml.
func linkTargetConfig(p *project.Project, configFlag string, ref appRef) string {
	if configFlag == "" {
		if activeName, err := p.ActiveConfigName(); err == nil {
			if activeCfg, err := p.ReadConfig(activeName); err == nil && activeCfg.ClientID == ref.ClientID {
				return activeName
			}
		}
	}
	nameSeg := configFlag
	if nameSeg == "" {
		nameSeg = ref.Name
		if nameSeg == "" {
			nameSeg = ref.ClientID
		}
	}
	return configFileForName(nameSeg)
}

// configFileForName maps a config name segment to its toml filename
// ("prod" -> shoplazza.app.prod.toml), slugified.
func configFileForName(name string) string {
	return "shoplazza.app." + sanitizeConfigName(name) + ".toml"
}

// sanitizeConfigName lowercases and replaces non [a-z0-9-_] runs with '-'.
func sanitizeConfigName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "app"
	}
	return out
}

func newCmdConfigLink(f *cmdutil.Factory) *cobra.Command {
	var o linkOpts
	var path string
	cmd := &cobra.Command{
		Use:   "link",
		Short: "Write an app config into the current project — link an existing app or create a new one (no scaffold)",
		Long: `Write an app configuration file into the current project. Unlike 'app init' it
does NOT scaffold a template — it only adds a shoplazza.app.<name>.toml.

Two mutually-exclusive modes:

  Link an EXISTING app:  shoplazza app config link --client-id <client_id>
  Create a NEW app:      shoplazza app config link --create --name "My App" [--partner <id>]

Link mode pulls the app's client_id / partner / scopes from the Dashboard. Create
mode first creates a new app in the backend, then writes its config. Afterwards run
'shoplazza app config use' to make this config the active one.`,
		Example: `  # Link an existing app by client_id
  shoplazza app config link --client-id abc123

  # Create a new app and write its config
  shoplazza app config link --create --name "My App"`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			gateOpen := cmdutil.Interactive(f)
			clientIDSet := cmd.Flags().Changed("client-id")
			createSet := cmd.Flags().Changed("create")
			// Exactly one mode is required (cobra enforces they aren't both set).
			// Non-interactively neither is a structured error; a human picks in the
			// wizard below. Keyed on Changed so an explicit empty flag still counts.
			if !clientIDSet && !createSet && !gateOpen {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"one of --client-id or --create is required",
					"pass --client-id <id> to link an existing app, or --create --name <name> to create one")
			}
			p, err := openProject(path)
			if err != nil {
				return err
			}
			d, err := dashboardClient(cmd.Context(), f, cmd)
			if err != nil {
				return err
			}
			switch {
			case !clientIDSet && !createSet:
				// No mode named: full partner→app wizard (link existing or create new).
				var card []string
				if o, card, err = wizardLink(cmd.Context(), d, o); err != nil {
					return err
				}
				if len(card) > 0 {
					interact.Summary(cmd.ErrOrStderr(), card...)
				}
			case createSet:
				// Explicit create mode: prompt for the name if the human left it off
				// (non-interactively an unset --name stays the structured missing error).
				if err := cmdutil.ResolveFlags(cmd, f, cmdutil.PromptField{Flag: "name", Title: "App name"}); err != nil {
					return err
				}
			}
			return runConfigLink(cmd.Context(), d, p, o, cmd.OutOrStdout(), cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&o.ClientID, "client-id", "", "Link mode: pull an EXISTING app's config by client_id. Mutually exclusive with --create")
	cmd.Flags().BoolVar(&o.Create, "create", false, "Create mode: create a NEW app in the backend, then write its config (pair with --name). Mutually exclusive with --client-id")
	cmd.Flags().StringVar(&o.Name, "name", "", "Create mode: name for the NEW app (required with --create)")
	cmd.Flags().StringVar(&o.Partner, "partner", "", "Create mode: partner (org) to create the app under; auto-selected when you belong to only one")
	cmd.Flags().StringVar(&o.ConfigName, "config", "", "The name of the app configuration (default: the app's name) — written to shoplazza.app.<name>.toml, merged if it exists")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	// The two modes can't be combined; "exactly one required" is enforced in RunE
	// (a human with neither is offered the wizard instead of a bare cobra error).
	cmd.MarkFlagsMutuallyExclusive("client-id", "create")
	return cmd
}

// safeStatuses push writes without --yes; anything else, unknown included, needs it.
var safeStatuses = map[string]bool{"draft": true, "rejected": true}

// validateDashboardURL requires an absolute http(s) URL with a host.
func validateDashboardURL(key, raw string) *output.ExitError {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("dashboard.%s is not a valid http(s) URL: %q", key, raw),
			fmt.Sprintf("set dashboard.%s to an absolute http(s) URL (e.g. https://example.com) in the active config", key))
	}
	return nil
}

// pushAPIError maps push failures: 401 is auth-class, 404 hints at client_id.
func pushAPIError(err error, configName string) *output.ExitError {
	var he *client.HTTPError
	if !errors.As(err, &he) {
		return apiError(err)
	}
	switch he.StatusCode {
	case 401:
		return output.ErrAPIAuthHint(he.StatusCode, he.Body, he.RequestID, "run 'shoplazza auth login' to re-authenticate").WithEndpoint(he.Method, he.Path)
	case 404:
		return apiError(err).WithHint("check client_id in " + configName + " and that the app belongs to the logged-in account ('shoplazza auth status')")
	}
	return apiError(err)
}

func runConfigPush(ctx context.Context, f *cmdutil.Factory, d *app.Dashboard, p *project.Project, yes bool, w io.Writer, format, jq string) error {
	configName, cfg, ex := activeAppConfigNamed(p)
	if ex != nil {
		return ex
	}
	patch := cfg.Dashboard.Fields()
	if len(patch) == 0 {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"nothing to push: the [dashboard] section of "+configName+" is empty",
			"fill in dashboard.name / app_url / redirect_url / embed, or run 'shoplazza app config link --client-id "+cfg.ClientID+"' to pull the current values")
	}
	if cfg.Dashboard.AppURL != "" {
		if ex := validateDashboardURL("app_url", cfg.Dashboard.AppURL); ex != nil {
			return ex
		}
	}
	if cfg.Dashboard.RedirectURL != "" {
		if ex := validateDashboardURL("redirect_url", cfg.Dashboard.RedirectURL); ex != nil {
			return ex
		}
	}
	pid, ex := ensurePartnerID(ctx, d, cfg)
	if ex != nil {
		return ex
	}
	// The status read only feeds the gate; --yes skips it.
	if !yes {
		current, err := d.GetAppConfig(ctx, pid, cfg.ClientID)
		if err != nil {
			return pushAPIError(err, configName)
		}
		if !safeStatuses[current.Status] {
			status := current.Status
			if status == "" {
				status = "unknown"
			}
			msg := fmt.Sprintf("app %q has status %s; pushing config will update the live app settings and refresh its review checks", current.Name, status)
			// A human on a TTY confirms inline (like every other destructive op);
			// a non-interactive caller (agent, pipe, CI) keeps the explicit --yes
			// gate — a review-affecting write to a live app is not done silently on
			// automation's behalf.
			if !cmdutil.Interactive(f) {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					msg, "re-run with --yes to confirm")
			}
			if err := cmdutil.ConfirmDestructive(f, msg+". Push anyway?"); err != nil {
				return err
			}
		}
	}
	updated, err := d.UpdateApp(ctx, pid, cfg.ClientID, patch)
	if err != nil {
		return pushAPIError(err, configName)
	}
	// Echo the stored values, not the local file.
	return output.PrintAPISuccess(w, map[string]any{"app": map[string]any{
		"client_id":    updated.ClientID,
		"name":         updated.Name,
		"app_url":      updated.AppURL,
		"redirect_url": updated.RedirectURL,
		"embed":        updated.Embed,
		"status":       updated.Status,
	}}, format, jq)
}

func newCmdConfigPush(f *cmdutil.Factory) *cobra.Command {
	var path string
	var yes bool
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Push the [dashboard] section of the active app config to the Partner dashboard",
		Long: `Push the [dashboard] section of the ACTIVE app config (see 'app config use') to
the Partner dashboard: name, app_url, redirect_url and embed.

Only fields with a value are pushed. Leaving a field empty (or removing the
line) does NOT clear the value on the dashboard — clear it in the Partner
dashboard instead. 'embed' is the one exception: 'embed = false' is a value and
is pushed; remove the line to leave the dashboard setting alone.

Every field with a value is pushed, including 'name' (written by 'app config
link' / 'app init'). If someone changed a setting in the Partner dashboard
since, run 'app config link' first so the local file catches up — otherwise the
push puts the local value back.

Only draft and rejected apps are pushed without --yes; any other status
(submitted, in review, published, unpublished) requires it, because the write
also refreshes the app's review checks.

The output is the app as stored by the backend after the write — check it
rather than the local file.`,
		Example: `  # Push the active config's [dashboard] settings
  shoplazza app config push

  # Push for an app in review/published (requires confirmation)
  shoplazza app config push --yes`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := openProject(path)
			if err != nil {
				return err
			}
			d, err := dashboardClient(cmd.Context(), f, cmd)
			if err != nil {
				return err
			}
			return runConfigPush(cmd.Context(), f, d, p, yes, cmd.OutOrStdout(), cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm pushing to an app that is submitted, in review, published or unpublished")
	return cmd
}
