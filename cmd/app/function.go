package appcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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
		Short: "Compile, run locally, release and list app function extensions",
		Long: `Manage function (cart_transform) extensions of the current app.

These commands operate on a function extension under the app project's
extensions/<name>/ directory and use the current app's token.

  Run locally:         shoplazza app function run --name <name> --input cart.json
  Whole-app publish:   shoplazza app deploy
  Single function:     shoplazza app function release --extension <name>`,
	}
	cmd.AddCommand(
		newCmdFunctionCompile(f),
		newCmdFunctionRun(f),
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

// nextPatchVersion bumps the last dotted numeric component of v ("1.0.0" →
// "1.0.1"). The 2025-06 /functions/commit requires a version strictly greater
// than the function's current one; the recorded version (written back from the
// previous create/commit) is the current one, so the next release publishes
// current+1. An empty or non-numeric version falls back to "1.0.0".
func nextPatchVersion(v string) string {
	parts := strings.Split(v, ".")
	if v == "" || len(parts) == 0 {
		return "1.0.0"
	}
	last := parts[len(parts)-1]
	n, err := strconv.Atoi(last)
	if err != nil {
		return "1.0.0"
	}
	parts[len(parts)-1] = strconv.Itoa(n + 1)
	return strings.Join(parts, ".")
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
func newCmdFunctionRelease(f *cmdutil.Factory) *cobra.Command {
	var name, clientID, path string
	var debug, noRelease bool
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Compile, version and release a single function extension (does not touch theme/checkout)",
		Long: `Publishes ONE function extension. It creates a new function version, then a
new app version that keeps every other extension as released and swaps in
this function, and releases it to every store that installed the app. With
--no-release the app version is only registered; release it later with
'shoplazza app release'. For a whole-app publish use 'shoplazza app deploy'.`,
		Example: `  # Release one function extension to the active app
  shoplazza app function release --name my-function

  # Register the new version only
  shoplazza app function release --name my-function --no-release`,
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
			// Live elapsed timer per phase on a TTY (output.Progress) — release does
			// several blocking network calls plus a WASM compile. The deferred Fail
			// marks whichever phase is in flight if we return early, so each error path
			// doesn't need its own Fail(). Progress → stderr; result JSON → stdout.
			prog := output.NewProgress(cmd.ErrOrStderr())
			var step *output.Step
			defer func() {
				if err != nil && step != nil {
					step.Fail()
				}
			}()

			p, err := openProject(path)
			if err != nil {
				return err
			}
			cfg, ex := activeAppConfig(cmd, p)
			if ex != nil {
				return ex
			}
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

			// Locate the target function locally. Its toml `id` decides create vs
			// commit: present → commit THAT function_id (reuses the id, publishes a
			// new version); absent → create.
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

			// Validate the metafield declaration before any remote write; it rides
			// the /deploy payload like a whole-app deploy.
			inputQuery, iqErr := app.BuildInputQuery(target.MetafieldsQuery)
			if iqErr != nil {
				return output.ErrValidation("function %q input_query: %s", target.Name, iqErr.Error())
			}

			step = prog.Begin("[release] resolving app config")
			appCfg, err := d.GetAppConfig(ctx, pid, cid)
			if err != nil {
				return apiError(err)
			}
			partnerClient, err := partnerOpenapiClient(ctx, f, cid, appCfg.ClientSecret, appCfg.PartnerID, f.AuthClient.BaseURL)
			if err != nil {
				return err
			}
			// /deploy and version/generate both need the numeric store id.
			targetStore, err := resolveTargetStore(f.Config.CurrentStoreDomain())
			if err != nil {
				return err
			}
			storeID, err := resolveStoreID(ctx, f, targetStore)
			if err != nil {
				return err
			}
			gen, err := d.GenerateVersion(ctx, pid, cid, "", storeID)
			if err != nil {
				return apiError(err)
			}
			step.Done()

			step = prog.Begin("[release] compiling " + name + " to WASM")
			javyPath, jErr := javy.Ensure(ctx)
			if jErr != nil {
				return jErr
			}
			entry := filepath.Join(p.Root, project.ExtensionsDir, name, "src", "index.js")
			wasm, bErr := javy.Build(ctx, javyPath, entry, filepath.Join(p.Root, "app-deploy"), name)
			if bErr != nil {
				return bErr
			}
			step.Done()

			// Commit when the function_id is already recorded locally; else create.
			// The 2025-06 /functions/commit requires the NEXT version (greater than the
			// function's current one — it 400s "Version not match" otherwise), so bump
			// the patch of the recorded version. The backend returns the authoritative
			// version, which we write back for the next bump.
			ext := app.Extension{ExtensionName: target.Name, ExtensionType: "function"}
			if target.ExtensionID != "" {
				ext.ExtensionID = target.ExtensionID
				ext.ExtensionVersion = nextPatchVersion(target.Version)
			}

			// Registering only (--no-release) leaves installed stores untouched, so
			// only a release asks for confirmation.
			if !noRelease {
				if err := confirmRelease(ctx, f, cmd.ErrOrStderr(), releaseTarget{d: d, pid: pid, cid: cid, storeID: storeID},
					func(live []app.Extension) ([]app.Extension, error) { return withFunction(live, ext), nil },
					fmt.Sprintf("Release function %q to every store that installed this app?", target.Name)); err != nil {
					return err
				}
			}

			step = prog.Begin("[release] publishing " + name + " to app")
			res, uErr := app.UpsertFunction(ctx, ext, partnerClient, entry, wasm)
			if uErr != nil {
				return uErr
			}
			// Write back id/version to the extension toml (cache, NOT truth source).
			if wErr := app.WriteBackExtensionVersion(p.Root, name, res.ExtensionID, res.ExtensionVersion); wErr != nil {
				return output.ErrInternal("release succeeded but failed to update local toml: %v", wErr)
			}
			step.Done()

			step = prog.Begin("[release] registering app version " + gen.AppVersion)
			fn := app.NewFunctionExtension(res.ExtensionID, target.Name, res.ExtensionVersion, res.ExtensionVersionID, inputQuery)
			resp, unavailable, dErr := registerFunctionVersion(ctx, d, pid, cid, storeID, gen.AppVersion, fn, noRelease)
			if dErr != nil {
				return withRegisterHint(dErr, target.Name, res.ExtensionVersion)
			}
			step.Done()
			step = nil // success past the last phase — don't let a print error fail it

			out := map[string]any{
				"extension":  target.Name,
				"id":         res.ExtensionID,
				"version":    res.ExtensionVersion,
				"version_id": res.ExtensionVersionID,
			}
			if unavailable {
				fmt.Fprintln(cmd.ErrOrStderr(), partialReleaseUnavailableNotice)
				out["released"] = false
				return output.PrintAPISuccess(cmd.OutOrStdout(), out, cmdutil.GetFormat(cmd), "")
			}
			if ex := app.CheckDeployRelease(resp, noRelease, cmd.ErrOrStderr()); ex != nil {
				return ex
			}
			out["app_version"] = gen.AppVersion
			if resp.Released != nil {
				out["released"] = *resp.Released
			}
			if resp.Release != nil {
				out["release"] = resp.Release
			}
			return output.PrintAPISuccess(cmd.OutOrStdout(), out, cmdutil.GetFormat(cmd), "")
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function extension name under extensions/ (required)")
	cmd.Flags().StringVar(&clientID, "client-id", "", "App client_id (defaults to active config; partner_id is always read from the active config, so overriding to an app under a different partner will 404)")
	cmd.Flags().StringVar(&path, "path", ".", "Project root")
	cmd.Flags().String("config", "", "App config to release under (name segment; overrides the active config for this run only, not persisted)")
	cmd.Flags().BoolVar(&debug, "debug", false, "(reserved; javy build is not debug-aware)")
	cmd.Flags().BoolVar(&noRelease, "no-release", false, "Register the new app version without releasing it to stores")
	return cmd
}

// codePartialReleaseUnavailable is the /deploy error for a partial deploy on
// an app that has not been switched to versioned releases yet.
const codePartialReleaseUnavailable = "InvalidParameter.PartialReleaseUnavailable"

const partialReleaseUnavailableNotice = "notice: this app does not use versioned releases yet; " +
	"only a draft function version was created (as before) and installed stores are unchanged"

// registerFunctionVersion records the new function version as a partial app
// version through /deploy: the server builds it on the released version,
// replacing (or adding) only this function, and releases it unless noRelease.
// unavailable reports an app without versioned releases: the function version
// exists but no app version was recorded, which is not a failure.
func registerFunctionVersion(ctx context.Context, d *app.Dashboard, pid, cid, storeID, appVersion string,
	fn app.Extension, noRelease bool) (resp app.DeployResp, unavailable bool, ex *output.ExitError) {
	payload := map[string]any{"version": appVersion, "extensions": []app.Extension{fn}}
	resp, err := d.ExtensionDeploy(ctx, pid, cid, storeID, payload, app.DeployOptions{NoRelease: noRelease, Partial: true})
	if err == nil && resp.Released == nil && resp.Release == nil {
		// A server that predates partial releases ignores the switch and
		// answers like a plain deploy: what it recorded is unknown.
		return resp, false, output.ErrWithHint(output.ExitAPI, output.TypeAPI,
			fmt.Sprintf("the server does not support single-function releases; app version %s may hold only this function", appVersion),
			"check the released version with 'shoplazza app release status' and 'shoplazza app versions'; "+
				"roll back with 'shoplazza app release --version <v>' or publish the whole app with 'shoplazza app deploy'")
	}
	if err == nil {
		return resp, false, nil
	}
	if isPartialReleaseUnavailable(err) {
		return app.DeployResp{}, true, nil
	}
	return app.DeployResp{}, false, apiError(err)
}

// withRegisterHint tells the caller that the function version already exists
// when the app version could not be registered: re-running the release would
// bump the function version again.
func withRegisterHint(ex *output.ExitError, name, version string) *output.ExitError {
	if ex.Detail == nil {
		return ex
	}
	hint := fmt.Sprintf("function %q version %s was created; register it with 'shoplazza app deploy' or 'shoplazza app release' "+
		"instead of re-running 'app function release', which creates another function version", name, version)
	if ex.Detail.Hint != "" {
		hint = ex.Detail.Hint + "; " + hint
	}
	ex.Detail.Hint = hint
	return ex
}

func isPartialReleaseUnavailable(err error) bool {
	var he *client.HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusBadRequest {
		return false
	}
	var body struct {
		Code string `json:"code"`
	}
	return json.Unmarshal([]byte(he.Body), &body) == nil && body.Code == codePartialReleaseUnavailable
}

// withFunction is the release-preview target of a single-function release: the
// live extensions with fn swapped in (or added).
func withFunction(live []app.Extension, fn app.Extension) []app.Extension {
	out := make([]app.Extension, 0, len(live)+1)
	replaced := false
	for _, e := range live {
		if e.ExtensionType == fn.ExtensionType && e.ExtensionName == fn.ExtensionName {
			e = fn
			replaced = true
		}
		out = append(out, e)
	}
	if !replaced {
		out = append(out, fn)
	}
	return out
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
