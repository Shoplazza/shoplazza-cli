package appcmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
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
		Short: "Create, compile, release and list app function extensions",
		Long: `Manage function (cart_transform) extensions of the current app.

These commands operate on a function extension under the app project's
extensions/<name>/ directory and use the current app's token.

  Whole-app publish:   shoplazza app deploy
  Single function:     shoplazza app function release --name <name>`,
	}
	cmd.AddCommand(
		newCmdFunctionCompile(f),
		newCmdFunctionRelease(f),
		newCmdFunctionList(f),
	)
	return cmd
}

// requireExtensionName gates the --name flag (compile and release): required, and
// a bare directory name — it is joined under extensions/, so a path like "../x"
// would escape the project tree.
func requireExtensionName(name string) error {
	if name == "" {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			"--name is required",
			"the function extension's directory name under extensions/ (see 'shoplazza app info')")
	}
	if filepath.Base(name) != name {
		return output.ErrValidation("invalid --name %q: must be a bare directory name under extensions/, without path separators", name)
	}
	return nil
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
			ctx := cmd.Context()
			p, err := openProject(path)
			if err != nil {
				return err
			}
			entry := filepath.Join(p.Root, project.ExtensionsDir, name, "src", "index.js")
			if _, statErr := os.Stat(entry); statErr != nil {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					"function entry not found: "+entry,
					"check --name matches a directory under extensions/, or scaffold it with 'shoplazza app extension create --type function --name "+name+"'")
			}
			// Per-step progress on stderr (javy toolchain fetch + WASM compile
			// both block) so the result JSON on stdout stays pipe-clean.
			prog := output.NewProgress(cmd.ErrOrStderr())
			ensureStep := prog.Begin("[compile] preparing javy toolchain")
			javyPath, jErr := javy.Ensure(ctx)
			if jErr != nil {
				ensureStep.Fail()
				return jErr
			}
			ensureStep.Done()
			outDir := filepath.Join(p.Root, "app-deploy")
			buildStep := prog.Begin("[compile] compiling " + name + " to WASM")
			outPath, bErr := javy.Build(ctx, javyPath, entry, outDir, name)
			if bErr != nil {
				buildStep.Fail()
				return bErr
			}
			buildStep.Done()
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
func newCmdFunctionRelease(f *cmdutil.Factory) *cobra.Command {
	var name, clientID, path string
	var debug bool
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Release a single function extension as a new public version (does not touch theme/checkout)",
		Long: `Releases ONE function extension as a new public version: commits the compiled
code under the next version and publishes it, so every store that has the app
installed runs it right away. For a whole-app publish use ` + "`shoplazza app deploy`" + `.`,
		Example: `  # Release one function extension to the active app
  shoplazza app function release --name my-function`,
		Args: cobra.NoArgs,
		// Login is checked in RunE, AFTER --name, so a missing/invalid name fails
		// with a validation error regardless of auth state (and a human can be
		// prompted for it) rather than being forced through the login gate first.
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if err := cmdutil.ResolveFlags(cmd, f,
				cmdutil.PromptField{Flag: "name", Title: "Function extension (directory under extensions/)", Picker: localFunctionOptions},
			); err != nil {
				return err
			}
			if err := requireExtensionName(name); err != nil {
				return err
			}
			if err := requireLogin(cmd.Context(), f); err != nil {
				return err
			}
			ctx := cmd.Context()

			p, err := openProject(path)
			if err != nil {
				return err
			}
			cfg, ex := activeAppConfig(cmd, p)
			if ex != nil {
				return ex
			}
			locals, scanErr := app.ScanLocalExtensions(p.Root)
			if scanErr != nil {
				return scanErr
			}
			var target *app.LocalExt
			for i := range locals {
				if locals[i].Dir == name {
					target = &locals[i]
					break
				}
			}
			if target == nil || target.Type != "function" {
				return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
					fmt.Sprintf("no function extension %q under extensions/", name),
					"run 'shoplazza app function list' to see function extensions, or 'shoplazza app extension create --type function --name "+name+"' to scaffold one")
			}

			if err := confirmRelease(f,
				"Release function "+name+" as a new public version? It goes live right away on every store that has the app installed."); err != nil {
				return err
			}

			prog := output.NewProgress(cmd.ErrOrStderr())
			step := prog.Begin("[release] resolving app config")
			defer func() {
				if err != nil && step != nil {
					step.Fail()
				}
			}()
			// Build the Dashboard client up front: ensurePartnerID resolves the
			// partner live from /info for v1-created projects that don't persist it.
			d, err := dashboardClient(ctx, f)
			if err != nil {
				return err
			}
			// partner_id comes from the active config; --client-id may override the
			// app this release targets (partner still read from config).
			cid := cfg.ClientID
			if clientID != "" {
				cid = clientID
			}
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
			step.Done()
			step = nil

			res, err := runFunctionRelease(ctx, functionReleaseDeps{
				Dashboard: d,
				Partner:   partnerClient,
				PartnerID: pid,
				ClientID:  cid,
				Root:      p.Root,
				Target:    *target,
				Progress:  prog,
				Compile: func(ctx context.Context) (string, error) {
					javyPath, jErr := javy.Ensure(ctx)
					if jErr != nil {
						return "", jErr
					}
					entry := filepath.Join(p.Root, project.ExtensionsDir, name, "src", "index.js")
					wasm, bErr := javy.Build(ctx, javyPath, entry, filepath.Join(p.Root, "app-deploy"), name)
					if bErr != nil {
						return "", bErr
					}
					return wasm, nil
				},
			})
			if err != nil {
				return err
			}
			return output.PrintAPISuccess(cmd.OutOrStdout(), res, cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function extension name under extensions/ (required)")
	cmd.Flags().StringVar(&clientID, "client-id", "", "App client_id (defaults to active config; partner_id is always read from the active config, so overriding to an app under a different partner will 404)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to release under (name segment; overrides the active config for this run only, not persisted)")
	cmd.Flags().BoolVar(&debug, "debug", false, "(reserved; javy build is not debug-aware)")
	return cmd
}

var confirmRelease = cmdutil.ConfirmDestructive

type functionReleaseDeps struct {
	Dashboard *app.Dashboard
	Partner   *client.Client
	PartnerID string
	ClientID  string
	Root      string
	Target    app.LocalExt
	Compile   func(ctx context.Context) (string, error)
	Progress  *output.Progress
}

type functionReleaseResult struct {
	Extension  string `json:"extension"`
	ID         string `json:"id"`
	Version    string `json:"version"`
	VersionID  string `json:"version_id"`
	AppVersion string `json:"app_version"`
}

// runFunctionRelease commits the next version, writes back id/version, then publishes it.
func runFunctionRelease(ctx context.Context, deps functionReleaseDeps) (_ functionReleaseResult, err error) {
	t := deps.Target
	var step *output.Step
	defer func() {
		if err != nil && step != nil {
			step.Fail()
		}
	}()

	inputQuery, iqErr := app.BuildInputQuery(t.MetafieldsQuery)
	if iqErr != nil {
		return functionReleaseResult{}, output.ErrValidation("function %q input_query: %s", t.Dir, iqErr.Error())
	}

	ext := app.Extension{ExtensionName: t.Name, ExtensionType: "function"}
	if t.ExtensionID != "" {
		step = deps.Progress.Begin("[release] generating version")
		gen, gErr := deps.Dashboard.GenerateVersion(ctx, deps.PartnerID, deps.ClientID, "", "", []string{t.ExtensionID}, true)
		if gErr != nil {
			return functionReleaseResult{}, app.GenerateVersionError(gErr, []app.LocalExt{t})
		}
		for _, e := range gen.Extensions {
			if e.ExtensionID == t.ExtensionID {
				ext.ExtensionVersion = e.ExtensionVersion
			}
		}
		if ext.ExtensionVersion == "" {
			return functionReleaseResult{}, output.Errorf(output.ExitAPI, output.TypeAPI,
				"version/generate returned no version for function %s", t.ExtensionID)
		}
		ext.ExtensionID = t.ExtensionID
		step.Done()
	}

	step = deps.Progress.Begin("[release] compiling " + t.Dir + " to WASM")
	wasm, cErr := deps.Compile(ctx)
	if cErr != nil {
		return functionReleaseResult{}, cErr
	}
	step.Done()

	step = deps.Progress.Begin("[release] committing " + t.Dir)
	entry := filepath.Join(deps.Root, project.ExtensionsDir, t.Dir, "src", "index.js")
	res, uErr := app.UpsertFunction(ctx, ext, deps.Partner, entry, wasm)
	if uErr != nil {
		return functionReleaseResult{}, uErr
	}
	if wErr := app.WriteBackExtensionVersion(deps.Root, t.Dir, res.ExtensionID, res.ExtensionVersion); wErr != nil {
		return functionReleaseResult{}, output.ErrInternal("commit succeeded but failed to update local toml: %v", wErr)
	}
	step.Done()

	step = deps.Progress.Begin("[release] publishing " + t.Dir)
	pub, pErr := deps.Dashboard.PublishFunction(ctx, deps.PartnerID, deps.ClientID, res.ExtensionID, app.PublishFunctionReq{
		VersionID:  res.ExtensionVersionID,
		Version:    res.ExtensionVersion,
		Name:       t.Name,
		InputQuery: inputQuery,
	})
	if pErr != nil {
		return functionReleaseResult{}, apiError(pErr).WithHint(fmt.Sprintf(
			"version %s was committed but not published: re-run 'shoplazza app function release --name %s' to commit and publish the next version",
			res.ExtensionVersion, t.Dir))
	}
	step.Done()
	step = nil

	return functionReleaseResult{
		Extension:  t.Name,
		ID:         res.ExtensionID,
		Version:    res.ExtensionVersion,
		VersionID:  res.ExtensionVersionID,
		AppVersion: pub.AppVersion,
	}, nil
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
			d, err := dashboardClient(ctx, f)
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
