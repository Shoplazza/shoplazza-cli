package appcmd

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/javy"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// newCmdFunction is the `app function` subgroup: the v1 `function` module lands
// here (NOT as a top-level command) under the app-extension model. Operates on
// function extensions in the current app project's extensions/<name>/.
func newCmdFunction(f *cmdutil.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "function",
		Short: "Compile, run locally and list app function extensions",
		Long: `Manage function (cart_transform) extensions of the current app.

These commands operate on a function extension under the app project's
extensions/<name>/ directory and use the current app's token.

  Run locally:  shoplazza app function run --name <name> --input cart.json
  Publish:      shoplazza app deploy`,
	}
	cmd.AddCommand(
		newCmdFunctionCompile(f),
		newCmdFunctionRun(f),
		newCmdFunctionRelease(f),
		newCmdFunctionList(f),
	)
	return cmd
}

// requireExtensionName gates the --name flag of compile: required, and
// a bare directory name — it is joined under extensions/, so a path like "../x"
// would escape the project tree.
func requireExtensionName(name string) error {
	if name == "" {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"--name is required",
			"the function extension's directory name under extensions/ (see 'shoplazza app info')")
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return output.ErrValidation("invalid --name %q: must be a bare directory name under extensions/, without path separators", name)
	}
	return nil
}

// compileFunction compiles extensions/<name>/src/index.js under the project at
// path to WASM in app-deploy/, reporting progress on errW. Shared by compile
// and run.
func compileFunction(ctx context.Context, path, name string, errW io.Writer) (string, error) {
	p, err := openProject(path)
	if err != nil {
		return "", err
	}
	entry := filepath.Join(p.Root, project.ExtensionsDir, name, "src", "index.js")
	if _, statErr := os.Stat(entry); statErr != nil {
		return "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"function entry not found: "+entry,
			"check --name matches a directory under extensions/, or scaffold it with 'shoplazza app extension create --type function --name "+name+"'")
	}
	// Per-step progress on stderr (javy toolchain fetch + WASM compile
	// both block) so the result JSON on stdout stays pipe-clean.
	prog := output.NewProgress(errW)
	ensureStep := prog.Begin("[compile] preparing javy toolchain")
	javyPath, jErr := javy.Ensure(ctx)
	if jErr != nil {
		ensureStep.Fail()
		return "", jErr
	}
	ensureStep.Done()
	outDir := filepath.Join(p.Root, "app-deploy")
	buildStep := prog.Begin("[compile] compiling " + name + " to WASM")
	outPath, bErr := javy.Build(ctx, javyPath, entry, outDir, name)
	if bErr != nil {
		buildStep.Fail()
		return "", bErr
	}
	buildStep.Done()
	return outPath, nil
}

func newCmdFunctionCompile(f *cmdutil.Factory) *cobra.Command {
	var name, path string
	cmd := &cobra.Command{
		Use:   "compile",
		Short: "Compile a single function extension's src/index.js to WASM (javy)",
		Long:  "Compile one function extension's src/index.js to WASM with javy, writing the artifact under app-deploy/; local-only, no publish.",
		Example: `  # Compile a function extension to WASM
  shoplazza app function compile --name my-function`,
		Args: cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			return nil // local-only: no auth gate; --name resolved in RunE
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "name", Title: "Function extension (directory under extensions/)", Picker: localFunctionOptions},
			); err != nil {
				return err
			}
			if err := requireExtensionName(name); err != nil {
				return err
			}
			outPath, err := compileFunction(cmd.Context(), path, name, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			return output.PrintBody(cmd.OutOrStdout(), map[string]any{
				"extension": name,
				"wasm":      outPath,
			}, cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function extension name under extensions/ (required)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	return cmd
}
func newCmdFunctionRelease(_ *cmdutil.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "release",
		Short: "Removed: publish function extensions with `shoplazza app deploy`",
		Long: `This command no longer publishes. Function extensions are published together
with the rest of the app by ` + "`shoplazza app deploy`" + `, which also takes over a function
created under this app by an older CLI.`,
		Args:               cobra.ArbitraryArgs,
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE: func(*cobra.Command, []string) error {
			return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				"'shoplazza app function release' has been removed",
				"run 'shoplazza app deploy' to publish the function together with the rest of the app")
		},
	}
}

// extractFunctions drills the GET /openapi/2024-07/functions envelope. The
// primary shape is {code,message,data:{functions:[...],total:N}}; it also
// tolerates {data:[...]}, {data:{data:[...]}} or a bare [...] defensively.
// source_code is stripped (it can be large/sensitive).
func extractFunctions(body any) []map[string]any {
	arr := digToArray(body)
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		delete(m, "source_code")
		out = append(out, m)
	}
	return out
}

// digToArray returns the first []any found at body, body.functions (the shape
// left after unmarshalUnwrapped strips a code:"Success" envelope), body.data,
// body.data.functions (the real 2024-07 shape) or body.data.data (legacy
// double-data fallback).
func digToArray(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	if a, ok := m["functions"].([]any); ok {
		return a
	}
	switch d := m["data"].(type) {
	case []any:
		return d
	case map[string]any:
		if a, ok := d["functions"].([]any); ok {
			return a
		}
		if a, ok := d["data"].([]any); ok {
			return a
		}
	}
	return nil
}

func newCmdFunctionList(f *cmdutil.Factory) *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the current app's function extensions",
		Long:  "List the current app's function extensions (single page, capped at 1000); source_code is stripped from the output.",
		Example: `  # List the active app's function extensions
  shoplazza app function list`,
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
			d, err := dashboardClient(ctx, f, cmd)
			if err != nil {
				return err
			}
			cid := cfg.ClientID
			pid, ex := ensurePartnerID(ctx, d, cfg)
			if ex != nil {
				return ex
			}
			appCfg, err := d.GetAppConfig(ctx, pid, cid)
			if err != nil {
				return apiError(err)
			}
			partnerClient, err := partnerOpenapiClient(ctx, f, cid, appCfg.ClientSecret, appCfg.PartnerID, f.AuthClient.BaseURL)
			if err != nil {
				return err
			}
			var body any
			// Single page capped at 1000 functions — no pagination loop; apps with
			// more functions than that would be truncated here.
			if gErr := partnerClient.GetJSONWithQuery(ctx, "/openapi/2024-07/functions",
				map[string]any{"page": 1, "limit": 1000}, &body); gErr != nil {
				return apiError(gErr)
			}
			return output.PrintAPISuccess(cmd.OutOrStdout(), map[string]any{"functions": extractFunctions(body)}, cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	return cmd
}
