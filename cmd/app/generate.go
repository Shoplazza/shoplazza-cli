package appcmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/scaffold"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// templateTypeFor maps the user-facing extension type to the Dashboard
// template_type identifier downloaded via GetTemplate.
func templateTypeFor(extType string) (string, bool) {
	switch extType {
	case "theme":
		return "ext_thm", true
	case "checkout":
		return "ext_co", true
	case "function":
		return "ext_func", true
	case app.TypePostPurchase:
		return "ext_post_purchase", true
	default:
		return "", false
	}
}

// extensionNamePattern is the conservative shape an extension name must match
// (same alphabet as sanitizeConfigName's slugs). The name becomes both a
// directory under extensions/ and a remote identifier, so rather than silently
// sanitizing we REJECT anything else — in particular path-traversal values
// like "../../x".
var extensionNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// runGenerateExtension scaffolds a new extension into <projectRoot>/extensions/<name>.
// It validates inputs, ensures the target dir is absent, fetches + clones the
// template, then applies the deterministic rewrite (theme: basic/embed; others:
// name/type only). Pure logic lives in internal/app/scaffold so this stays thin
// and testable with a local template repo.
func runGenerateExtension(ctx context.Context, d *app.Dashboard, projectRoot, extType, name, themeType string, w, errW io.Writer, format, jq string) (err error) {
	if name == "" {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"--name is required",
			"the extension's directory name under extensions/ (e.g. --name my-extension)")
	}
	if !extensionNamePattern.MatchString(name) {
		return output.ErrValidation("invalid --name %q: use lowercase letters, digits, '-' or '_', starting with a letter or digit", name)
	}
	templateType, ok := templateTypeFor(extType)
	if !ok {
		return output.ErrValidation("invalid --type %q: must be theme, checkout, function, or checkout_post_purchase", extType)
	}
	if extType == app.TypePostPurchase {
		// Fail before cloning: an app has at most one checkout_post_purchase extension,
		// and a broken extensions/ dir would fail the next dev or deploy anyway.
		locals, scanErr := app.ScanLocalExtensions(projectRoot)
		if scanErr != nil {
			return scanErr
		}
		for _, l := range locals {
			if l.Type == app.TypePostPurchase {
				return output.ErrValidation("an app can have only one checkout_post_purchase extension: extensions/%s already is one", l.Dir)
			}
		}
	}
	if extType == "theme" && themeType != "basic" && themeType != "embed" {
		return output.ErrValidation("--theme-type is required for theme extensions and must be basic or embed")
	}

	extDir := filepath.Join(projectRoot, project.ExtensionsDir, name)
	if _, statErr := os.Stat(extDir); statErr == nil {
		return output.ErrValidation("extension %q already exists at %s", name, extDir)
	} else if !os.IsNotExist(statErr) {
		return output.ErrInternal("failed to check target dir: %v", statErr)
	}

	// Live elapsed timer per phase on a TTY (output.Progress) — the template fetch
	// and git clone block. The deferred Fail marks the in-flight phase on early
	// return; progress → errW (stderr), result → w.
	prog := output.NewProgress(errW)
	var step *output.Step
	defer func() {
		if err != nil && step != nil {
			step.Fail()
		}
	}()

	step = prog.Begin("[create] fetching template")
	tmpl, err := d.GetTemplate(ctx, templateType)
	if err != nil {
		return apiError(err)
	}
	if tmpl.HTTPS == "" {
		return output.ErrInternal("template URL is empty")
	}
	step.Done()
	step = nil

	step = prog.Begin("[create] cloning template into extensions/" + name)
	tmpDir, err := os.MkdirTemp("", "shoplazza-ext-*")
	if err != nil {
		return output.ErrInternal("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)
	cloneDir := filepath.Join(tmpDir, "tmpl")
	if cErr := cloneTemplate(ctx, tmpl.HTTPS, cloneDir); cErr != nil {
		return cErr
	}
	if extType == "theme" {
		if sErr := scaffold.ScaffoldTheme(cloneDir, extDir, name, themeType); sErr != nil {
			return output.ErrInternal("failed to scaffold theme extension: %v", sErr)
		}
	} else {
		if sErr := scaffold.ScaffoldSimple(cloneDir, extDir, name, extType); sErr != nil {
			return output.ErrInternal("failed to scaffold extension: %v", sErr)
		}
	}
	step.Done()
	step = nil

	return output.PrintBody(w, map[string]any{
		"extension": name,
		"type":      extType,
		"path":      extDir,
	}, format, jq)
}

func newCmdExtensionCreate(f *cmdutil.Factory) *cobra.Command {
	var extType, name, themeType, path string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Scaffold a new extension (theme / checkout / function / checkout_post_purchase)",
		Long: `Scaffold a new extension under the current app project's extensions/ directory; --type selects theme, checkout, function, or checkout_post_purchase (theme also needs --theme-type).

A checkout_post_purchase extension shows a page between payment and the thank-you page. It has two entries: src/index.js renders the page, and src/should-redirect.js exports shouldRedirect, which runs on the server after payment and decides whether to show it. An app can have one.`,
		Example: `  # Scaffold a checkout extension
  shoplazza app extension create --type checkout --name my-checkout

  # Scaffold a post-purchase upsell page
  shoplazza app extension create --type checkout_post_purchase --name upsell

  # Scaffold a theme extension
  shoplazza app extension create --type theme --theme-type basic --name my-theme`,
		Args:    cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error { return requireLogin(cmd.Context(), f) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			// A human picks the type/subtype and names the extension; non-
			// interactive callers must pass the flags. --theme-type applies only
			// to theme extensions.
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "type", Title: "Extension type", Choices: []string{"theme", "checkout", "function", app.TypePostPurchase}},
				cmdutil.PromptField{Flag: "theme-type", Title: "Theme subtype", Choices: []string{"basic", "embed"},
					When: func(c *cobra.Command) bool { t, _ := c.Flags().GetString("type"); return t == "theme" }},
				cmdutil.PromptField{Flag: "name", Title: "Extension name (directory under extensions/)"},
			); err != nil {
				return err
			}
			p, err := openProject(path)
			if err != nil {
				return err
			}
			d, err := dashboardClient(cmd.Context(), f, cmd)
			if err != nil {
				return err
			}
			return runGenerateExtension(cmd.Context(), d, p.Root, extType, name, themeType, cmd.OutOrStdout(), cmd.ErrOrStderr(), cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&extType, "type", "", "Extension type: theme, checkout, function, or checkout_post_purchase (required)")
	cmd.Flags().StringVar(&name, "name", "", "Extension name / target directory (required)")
	cmd.Flags().StringVar(&themeType, "theme-type", "", "Theme subtype: basic or embed (required when --type theme)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	return cmd
}

func newCmdExtension(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "extension",
		Short: "Create and manage app extensions",
		Long: `Create and manage the current app's extensions (theme, checkout, function,
checkout_post_purchase): create one, take one offline on every store
(deactivate), or delete one.

Run a subcommand with --help for its options and examples.`,
	}
	cmd.AddCommand(newCmdExtensionCreate(f), newCmdExtensionDeactivate(f), newCmdExtensionDelete(f))
	return cmd
}
