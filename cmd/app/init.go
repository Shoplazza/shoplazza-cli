package appcmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/interact"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

type initOpts struct {
	ClientID string
	Create   bool
	Name     string
	Partner  string
	// AppType is the type of the app to create (app.AppType*); create mode only.
	AppType string
}

// cloneTemplate shallow-clones gitURL into dest then removes .git.
func cloneTemplate(ctx context.Context, gitURL, dest string) error {
	c := exec.CommandContext(ctx, "git", "clone", "--depth", "1", gitURL, dest)
	if out, err := c.CombinedOutput(); err != nil {
		// Keep both the exec error (exit status / not-found) and git's own
		// output — either alone can be empty or uninformative.
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return output.ErrInternal("git clone failed: %v: %s", err, msg)
		}
		return output.ErrInternal("git clone failed: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dest, ".git")); err != nil {
		return output.ErrInternal("failed to remove .git from cloned template: %v", err)
	}
	return nil
}

// ensureGitignore appends entry to <root>/.gitignore if not already present.
func ensureGitignore(root, entry string) error {
	path := filepath.Join(root, ".gitignore")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) == entry {
			return nil
		}
	}
	body := string(data)
	if len(body) > 0 && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	body += entry + "\n"
	return os.WriteFile(path, []byte(body), 0o644)
}

// targetDirFor slugifies base into a sub-directory of root and fails when that
// directory already exists — init clones the app template into it.
func targetDirFor(root, base string) (dirName, targetDir string, err error) {
	dirName = sanitizeConfigName(base) // slugify (lowercase, hyphenate) — mirrors v1 slugify
	targetDir = filepath.Join(root, dirName)
	if _, statErr := os.Stat(targetDir); statErr == nil {
		return dirName, targetDir, output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"a directory named '"+dirName+"' already exists at "+targetDir,
			"choose a different --name, or remove the existing directory")
	} else if !os.IsNotExist(statErr) {
		return dirName, targetDir, output.ErrInternal("failed to check target dir: %v", statErr)
	}
	return dirName, targetDir, nil
}

func runInit(ctx context.Context, d *app.Dashboard, p *project.Project, o initOpts, w, errW io.Writer, format, jq string) (err error) {
	// Link mode derives the owning partner FROM the app via /info (see
	// resolveAppRef) — a --partner flag is never consulted there. Warn instead
	// of silently ignoring it (mirrors `app config link`, where --partner is
	// likewise only used by create mode).
	if !o.Create && o.Partner != "" {
		fmt.Fprintln(errW, "warning: --partner is ignored when linking an existing app (the partner is derived from the app info)")
	}
	if !o.Create && o.AppType != "" {
		fmt.Fprintln(errW, "warning: --type is ignored when linking an existing app (the type is the app's own)")
	}

	// Create mode really creates the app server-side, so check the target dir
	// first: failing later would leave an orphaned remote app.
	if o.Create && o.Name != "" {
		if _, _, dErr := targetDirFor(p.Root, o.Name); dErr != nil {
			return dErr
		}
	}

	// Live elapsed timer per phase on a TTY (output.Progress) — resolving/creating
	// the app, fetching the template, and the git clone all block. The deferred Fail
	// marks the in-flight phase on early return; progress → errW (stderr), result → w.
	prog := output.NewProgress(errW)
	var step *output.Step
	defer func() {
		if err != nil && step != nil {
			step.Fail()
		}
	}()

	// Create mode fetches the template before creating the app: a template the
	// platform cannot serve must not leave an app behind, or rerunning with the
	// same name stops on "app already exists".
	var tmplURL string
	if o.Create {
		step = prog.Begin("[init] fetching app template")
		if tmplURL, err = fetchTemplateURL(ctx, d, o.AppType); err != nil {
			return err
		}
		step.Done()
		step = nil
	}

	// Resolve the app first — its name decides the project sub-directory name.
	resolveLabel := "[init] linking app"
	if o.Create {
		resolveLabel = "[init] creating app"
	}
	step = prog.Begin(resolveLabel)
	appType := ""
	if o.Create {
		appType = o.AppType
	}
	ref, err := resolveAppRef(ctx, d, o.ClientID, o.Create, o.Name, o.Partner, appType)
	if err != nil {
		return err
	}
	step.Done()
	step = nil
	// After Done: on a TTY the step line is still being redrawn until then.
	ref.AppType = confirmCreatedType(errW, appType, ref.AppType)
	clientID, scopes := ref.ClientID, ref.Scopes
	partnerID := ref.PartnerID

	base := ref.Name
	if base == "" {
		base = o.Name
	}
	if base == "" {
		base = clientID
	}
	// Backstop: base is the server-returned name in create mode, which can slugify
	// differently than the --name already checked above.
	dirName, targetDir, dErr := targetDirFor(p.Root, base)
	if dErr != nil {
		return dErr
	}

	// Link mode learns the type only now; create mode refetches only when the
	// server created a standard app instead of the requested type.
	if tmplURL == "" || app.TemplateKey(ref.AppType) != app.TemplateKey(o.AppType) {
		step = prog.Begin("[init] fetching app template")
		if tmplURL, err = fetchTemplateURL(ctx, d, ref.AppType); err != nil {
			return err
		}
		step.Done()
		step = nil
	}

	step = prog.Begin("[init] cloning template into " + dirName)
	if cErr := cloneTemplate(ctx, tmplURL, targetDir); cErr != nil {
		return cErr
	}
	step.Done()
	step = nil

	sub, err := project.Open(targetDir)
	if err != nil {
		return output.ErrInternal("open new project: %v", err)
	}
	// Merge into the template's toml instead of overwriting it: the template
	// ships default scopes (v1 string format) the first authorization depends
	// on. Real configured scopes from the API still take precedence.
	set := map[string]any{"client_id": clientID, "partner_id": partnerID}
	if len(scopes) > 0 {
		set["scopes"] = strings.Join(scopes, " ")
	}
	if dash := projectDashboard(ref); dash != nil {
		set[project.DashboardKey] = dash
	}
	if err := sub.UpdateConfig("shoplazza.app.toml", set); err != nil {
		return output.ErrInternal("failed to write shoplazza.app.toml: %v", err)
	}
	if err := sub.SetActiveConfig("shoplazza.app.toml", clientID); err != nil {
		return output.ErrInternal("failed to set active config: %v", err)
	}
	if err := ensureGitignore(targetDir, ".shoplazza/"); err != nil {
		return output.ErrInternal("failed to update .gitignore: %v", err)
	}
	body := map[string]any{"project": targetDir, "client_id": clientID, "partner_id": partnerID,
		"active_config": "shoplazza.app.toml", "app_type": appTypeOrStandard(ref.AppType)}
	if err := output.PrintBody(w, body, format, jq); err != nil {
		return err
	}
	// Human next-steps go to STDERR so stdout stays clean machine JSON (mirrors v1's
	// successTips). dirName is the freshly-created sub-directory.
	fmt.Fprintf(errW, "\nNext steps:\n  • Run `cd %s`\n  • For extensions, run `shoplazza app extension create`\n  • To see your app, run `shoplazza app deploy`\n", dirName)
	return nil
}

// fetchTemplateURL returns the clone URL of the project template for appType.
func fetchTemplateURL(ctx context.Context, d *app.Dashboard, appType string) (string, error) {
	tmpl, err := d.GetTemplate(ctx, app.TemplateKey(appType))
	if err != nil {
		return "", apiError(err)
	}
	if tmpl.HTTPS == "" {
		return "", output.ErrInternal("template URL is empty")
	}
	return tmpl.HTTPS, nil
}

// confirmCreatedType settles the type of a newly created app on what the server
// answered. A server without extension-only support ignores the requested type
// and creates a standard app (answering no app_type, or "standard"); the project
// is then set up as a standard app, with a warning so the developer knows.
func confirmCreatedType(errW io.Writer, requested, got string) string {
	if !app.IsExtensionOnly(requested) || app.IsExtensionOnly(got) {
		return got
	}
	fmt.Fprintln(errW, "warning: the server does not support extension-only apps, so the app was created as a standard app (an app with a server); upgrade to a server version with extension-only support, or contact the platform")
	return app.AppTypeStandard
}

// projectDashboard is the [dashboard] section init and config link write. An
// extension-only app has no server, so its URL and embed settings are dropped:
// the project toml must not carry them.
func projectDashboard(ref appRef) map[string]any {
	dash := dashboardSet(ref)
	if dash == nil || !app.IsExtensionOnly(ref.AppType) {
		return dash
	}
	for _, k := range serverOnlyDashboardKeys {
		delete(dash, k)
	}
	if len(dash) == 0 {
		return nil
	}
	return dash
}

func newCmdInit(f *cmdutil.Factory) *cobra.Command {
	var clientID, name, partner, typeFlag string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create or link an app project (creates a sub-dir named after the app)",
		Example: `  # Create a new app
  shoplazza app init --name "My App"

  # Create an extension-only app (no app server)
  shoplazza app init --name "My App" --type extension-only

  # Link an existing app by client_id
  shoplazza app init --client-id abc123`,
		Long: `Scaffold an app project into a new sub-directory of the current directory.

Two mutually-exclusive modes:

  Create a NEW app:    shoplazza app init --name "My App" [--partner <id>] [--type <type>]
  Link an EXISTING:    shoplazza app init --client-id <client_id>

--name, --partner and --type belong to create mode (--partner is only needed
when your account has more than one partner). --client-id is link mode, used on
its own — the owning partner and the app type are derived from the app.

--type picks the app type: "standard" (default) is an app with its own server
that installs through OAuth; "extension-only" is made of extensions alone and
needs no server, app URL or redirect URL.`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Structured error (not a bare error) so the non-TTY/agent path stays
			// JSON-parseable; keyed on Changed, not value.
			gateOpen := cmdutil.Interactive(f)
			if !gateOpen && !cmd.Flags().Changed("client-id") && !cmd.Flags().Changed("name") {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"at least one of --client-id or --name is required",
					"pass --client-id <id> to link an existing app, or --name <name> to create one")
			}
			appType, err := parseAppType(typeFlag)
			if err != nil {
				return err
			}
			// The project is created as a sub-dir under the current working directory.
			p, err := openProject(".")
			if err != nil {
				return err
			}
			d, err := dashboardClient(cmd.Context(), f, cmd)
			if err != nil {
				return err
			}
			// Ask only what the flags left unanswered; a no-op when they left nothing.
			fl := initFlags{clientID: clientID, name: name, partner: partner}
			if gateOpen {
				var card []string
				if fl, card, err = wizardInit(cmd.Context(), d, p.Root, fl); err != nil {
					return err
				}
				var row string
				if appType, row, err = askTypeIfUnset(fl, appType, cmd.Flags().Changed("type"), len(card) > 0, promptAppType); err != nil {
					return err
				}
				if row != "" {
					card = append(card, row)
				}
				// Echo the answers before anything is created.
				if len(card) > 0 {
					interact.Summary(cmd.ErrOrStderr(), card...)
				}
			}
			// --name's VALUE is the new app's name; its presence flips to create-mode.
			o := initOpts{ClientID: fl.clientID, Create: fl.name != "", Name: fl.name, Partner: fl.partner, AppType: appType}
			return runInit(cmd.Context(), d, p, o, cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Create mode: name for the NEW app (pair with --partner). Mutually exclusive with --client-id")
	cmd.Flags().StringVar(&partner, "partner", "", "Create mode: partner (org) id to create the app under; needed only when your account has multiple partners (ignored in link mode)")
	cmd.Flags().StringVar(&clientID, "client-id", "", "Link mode: link an EXISTING app by client_id (the project dir is named after it). Mutually exclusive with --name")
	cmd.Flags().StringVar(&typeFlag, "type", "", `Create mode: app type, "standard" (default; an app with its own server) or "extension-only" (extensions only, no server)`)
	// The two modes cannot be combined; "at least one" is checked in RunE instead.
	cmd.MarkFlagsMutuallyExclusive("client-id", "name")
	return cmd
}
