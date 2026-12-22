package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/ossupload"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// wrapExtErr prefixes the failing extension's identity onto ex's message,
// preserving its error class (Code/Type) and detail context. Satisfies the
// app-commands requirement that deploy failures name the failing extension.
func wrapExtErr(l LocalExt, ex *output.ExitError) *output.ExitError {
	if ex != nil && ex.Detail != nil {
		ex.Detail.Message = fmt.Sprintf("extension %q (%s): %s", l.Name, l.Dir, ex.Detail.Message)
	}
	return ex
}

// DeployDeps are the inputs to Deploy. BuildArtifact is injected so tests don't
// need Node/Vite; the command wires the real buildCheckout/zipExtension.
type DeployDeps struct {
	Dashboard     *Dashboard
	Store         *client.Client
	Partner       *client.Client // partner-openapi client (app token + app-client-id header): theme connection + function create/commit
	HTTPClient    *http.Client   // OSS POST client (nil -> default)
	PartnerID     string
	ClientID      string
	StoreID       string // numeric store id → ?store_id on GenerateVersion (backend resolves the target store)
	ProjectRoot   string // locates a function's src/index.js (source_code)
	Locals        []LocalExt
	BuildArtifact func(ctx context.Context, l LocalExt) (string, *output.ExitError)
	IsDev         bool
	// NoRelease registers the new version without releasing it to stores.
	NoRelease bool
	// ThemePollInterval/MaxRetry drive upsertTheme's task polling. Zero values
	// default to ThemeVersionTaskPollInterval / ThemeVersionTaskMaxPolls
	// (tests inject fast values).
	ThemePollInterval time.Duration
	ThemePollMaxRetry int
	// Warn receives one-line notices (stale local id, …) on stderr. nil drops them.
	Warn io.Writer
	// Progress, when non-nil, reports the build/upload/upsert and report steps as
	// live timed lines. nil disables reporting (the default for tests).
	Progress *output.Progress
}

type DeployedExt struct {
	ExtensionID string `json:"extension_id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	VersionID   string `json:"version_id"`
	ResourceURL string `json:"resource_url"`
	// ServerResourceURL is a checkout_post_purchase extension's server bundle,
	// recorded with the app version alongside resource_url. Empty for others.
	ServerResourceURL string `json:"server_resource_url,omitempty"`
	// InputQuery is a function extension's declared metafield reads (input_query
	// JSON string); carried into the deploy payload. Empty for others.
	InputQuery string `json:"input_query,omitempty"`
}

type DeployResult struct {
	Version    string        `json:"version"`
	Extensions []DeployedExt `json:"extensions"`
	// Released/Release echo the server's release result; both are absent from
	// servers without release orchestration.
	Released *bool    `json:"released,omitempty"`
	Release  *Release `json:"release,omitempty"`
}

// Deploy runs the chain: generate version -> remote extension_versions -> match -> per-type build ->
// OSS upload (checkout/theme only) -> upsert -> Dashboard deploy. checkout,
// theme and function legs are all implemented.
func Deploy(ctx context.Context, deps DeployDeps) (DeployResult, *output.ExitError) {
	deployed, appVersion, ex := buildUploadUpsert(ctx, deps)
	if ex != nil {
		return DeployResult{}, ex
	}

	// Build the deploy payload. The app-level "version" carries the generated
	// app_version (v1 uses generateNewVersion's app_version, not the deploy
	// response). Each extension carries extension_version (the per-extension
	// generated version) + extension_version_id from the upsert results.
	exts := make([]Extension, 0, len(deployed))
	for _, d := range deployed {
		exts = append(exts, Extension{
			ExtensionID: d.ExtensionID, ExtensionName: d.Name,
			ExtensionType: d.Type, ExtensionVersion: d.Version,
			ExtensionVersionID: flexStr(d.VersionID), ResourceURL: d.ResourceURL,
			ServerResourceURL: d.ServerResourceURL, InputQuery: d.InputQuery,
		})
	}
	appPayload := map[string]any{"version": appVersion, "extensions": exts}
	depStep := deps.Progress.Begin("Deploying app")
	resp, err := deps.Dashboard.ExtensionDeploy(ctx, deps.PartnerID, deps.ClientID, deps.StoreID, appPayload,
		DeployOptions{NoRelease: deps.NoRelease})
	if err != nil {
		depStep.Fail()
		return DeployResult{}, apiOrInternal(err)
	}
	depStep.Done()
	res := DeployResult{Version: appVersion, Extensions: deployed, Released: resp.Released, Release: resp.Release}
	return res, CheckDeployRelease(resp, deps.NoRelease, deps.Warn)
}

// CheckDeployRelease applies the release exit-code rule to a /deploy response.
// A server without release orchestration sends no "released" field and always
// releases, so a --no-release request gets a stderr warning that it did.
func CheckDeployRelease(resp DeployResp, noRelease bool, warn io.Writer) *output.ExitError {
	if resp.Released == nil && noRelease && warn != nil {
		fmt.Fprintln(warn, "warning: the server does not support --no-release; this version has been released")
	}
	return ReleaseOutcome(resp.Release, warn)
}

// resolveExtensions pairs each local extension with its server identity through
// extensions/resolve. ok is false when the endpoint answers 404 (an older
// Dashboard without it): the caller then pairs with matchByVersions once the
// new versions are generated (previous behavior).
//
// The extension name format is enforced only on the resolve path, where the
// name is the server identity: a malformed name fails there (the server
// rejects the whole request with a 400 before resolving anything) and is only
// warned about on the fallback path, which never checked it.
func resolveExtensions(ctx context.Context, deps DeployDeps) (pairs []Pair, ok bool, ex *output.ExitError) {
	if len(deps.Locals) == 0 {
		return nil, true, nil
	}
	formatErr := HandleFormatError(deps.Locals)
	items := make([]ResolveItem, 0, len(deps.Locals))
	for _, l := range deps.Locals {
		items = append(items, ResolveItem{Type: l.Type, Handle: l.Name, LocalID: l.ExtensionID})
	}
	if hasPostPurchase(deps.Locals) {
		// extensions/resolve does not take checkout_post_purchase yet (it
		// answers 400), so an app with one keeps the extension_versions + Diff
		// path, as on a Dashboard without resolve.
		if formatErr != nil && deps.Warn != nil {
			fmt.Fprintf(deps.Warn, "warning: %s; newer servers reject these names, rename them before upgrading\n", formatErr.Detail.Message)
		}
		return nil, false, nil
	}
	resStep := deps.Progress.Begin("Resolving extensions")
	res, err := deps.Dashboard.ResolveExtensions(ctx, deps.PartnerID, deps.ClientID, deps.StoreID, deps.IsDev, items)
	var he *client.HTTPError
	isHTTP := errors.As(err, &he)
	switch {
	case formatErr != nil && (err == nil || isHTTP && he.StatusCode == http.StatusBadRequest):
		resStep.Fail()
		return nil, false, formatErr
	case err == nil:
		resStep.Done()
		pairs, ex = pairsFromResolve(deps, res)
		return pairs, ex == nil, ex
	case !isHTTP || he.StatusCode != http.StatusNotFound:
		resStep.Fail()
		return nil, false, apiOrInternal(err)
	}
	resStep.Done()
	if formatErr != nil && deps.Warn != nil {
		fmt.Fprintf(deps.Warn, "warning: %s; newer servers reject these names, rename them before upgrading\n", formatErr.Detail.Message)
	}
	return nil, false, nil
}

// matchByVersions pairs locals with extension_versions for a Dashboard without
// extensions/resolve: an unregistered function id that got a generated version
// is adopted, the rest go through Diff (see matchLocals).
func matchByVersions(ctx context.Context, deps DeployDeps, newVers map[string]string) ([]Pair, *output.ExitError) {
	q := map[string]any{}
	if deps.IsDev {
		q["is_dev"] = "1"
	}
	verStep := deps.Progress.Begin("Fetching extension versions")
	remote, err := deps.Dashboard.GetExtensionVersions(ctx, deps.PartnerID, deps.ClientID, q)
	if err != nil {
		verStep.Fail()
		return nil, apiOrInternal(err)
	}
	verStep.Done()
	pairs, dx := matchLocals(deps.Locals, remote.Extensions, newVers)
	if dx != nil {
		return nil, dx
	}
	warnUnadopted(deps.Warn, pairs, newVers)
	return pairs, nil
}

// pairsFromResolve maps resolve results back onto the locals by (type, handle)
// and reports a stale local id on stderr (the toml is rewritten after upsert).
func pairsFromResolve(deps DeployDeps, res ResolveResp) ([]Pair, *output.ExitError) {
	byKey := make(map[string]ResolvedExt, len(res.Extensions))
	for _, r := range res.Extensions {
		byKey[r.Type+"/"+r.Handle] = r
	}
	pairs := make([]Pair, 0, len(deps.Locals))
	for _, l := range deps.Locals {
		r, ok := byKey[l.Type+"/"+l.Name]
		if !ok {
			return nil, output.Errorf(output.ExitAPI, output.TypeAPI,
				"extension %q (%s): missing from the resolve response", l.Name, l.Dir)
		}
		if r.LocalIDStale {
			warnStaleLocalID(deps.Warn, l, r.ExtensionID)
		}
		if origin := string(r.OriginStoreID); origin != "" && origin != "0" && origin != deps.StoreID {
			warnStoreSwitch(deps.Warn, r, origin)
		}
		pairs = append(pairs, Pair{
			Local:        l,
			Remote:       &Extension{ExtensionID: r.ExtensionID, ExtensionName: r.Handle, ExtensionType: r.Type},
			Resolved:     true,
			NeedsConnect: r.NeedsConnect,
		})
	}
	return pairs, nil
}

func warnStaleLocalID(w io.Writer, l LocalExt, registeredID string) {
	if w == nil {
		return
	}
	if registeredID == "" {
		fmt.Fprintf(w, "warning: extension %q (extensions/%s): local id %s is not registered under this name; a new extension will be created and the toml id replaced\n",
			l.Name, l.Dir, l.ExtensionID)
		return
	}
	fmt.Fprintf(w, "warning: extension %q (extensions/%s): local id %s is stale; using the registered id %s and updating the toml\n",
		l.Name, l.Dir, l.ExtensionID, registeredID)
}

// warnStoreSwitch tells the developer what stays behind on the store the
// extension was first developed on; nothing there is cleaned up automatically.
func warnStoreSwitch(w io.Writer, r ResolvedExt, origin string) {
	if w == nil {
		return
	}
	switch r.Type {
	case "checkout":
		fmt.Fprintf(w, "notice: checkout extension %q was first developed on store %s; that store keeps showing its last dev version (it overrides the published one). "+
			"To remove it, switch to store %s and run: shoplazza checkout-extension undeploy --extension-id %s\n",
			r.Handle, origin, origin, r.ExtensionID)
	case "function":
		fmt.Fprintf(w, "notice: function extension %q was first developed on store %s; that store keeps running its last dev version\n",
			r.Handle, origin)
	}
}

// buildAndUploadShouldRedirect builds a checkout_post_purchase extension's
// server entry and uploads it, returning its URL.
func buildAndUploadShouldRedirect(ctx context.Context, deps DeployDeps, up *ossupload.Uploader, l LocalExt) (string, *output.ExitError) {
	srv := shouldRedirectBuild(l)
	bld := deps.Progress.Begin("Building " + l.Name + " server entry")
	artifact, ex := deps.BuildArtifact(ctx, srv)
	if ex != nil {
		bld.Fail()
		return "", ex
	}
	bld.Done()
	upl := deps.Progress.Begin("Uploading " + l.Name + " server entry")
	url, ex := up.Upload(ctx, artifact)
	if ex != nil {
		upl.Fail()
		return "", ex
	}
	upl.Done()
	return url, nil
}

func warnUnadopted(w io.Writer, pairs []Pair, newVers map[string]string) {
	if w == nil {
		return
	}
	for _, p := range pairs {
		l := p.Local
		if p.Replaces != nil {
			fmt.Fprintf(w, "warning: extensions/%s: function %s is adopted into this app and replaces the registered function %q (%s) of the same name, which leaves the app\n",
				l.Dir, l.ExtensionID, p.Replaces.ExtensionName, p.Replaces.ExtensionID)
			continue
		}
		if l.Type != "function" || l.ExtensionID == "" || newVers[l.ExtensionID] != "" ||
			(p.Remote != nil && p.Remote.ExtensionID == l.ExtensionID) {
			continue
		}
		if p.Remote != nil {
			fmt.Fprintf(w, "warning: extensions/%s: function %s could not be adopted into this app; updating the registered function %q (%s) instead, and the id in its config will change\n",
				l.Dir, l.ExtensionID, p.Remote.ExtensionName, p.Remote.ExtensionID)
			continue
		}
		fmt.Fprintf(w, "warning: extensions/%s: function %s could not be adopted into this app; creating a new function instead, and the id in its config will change\n",
			l.Dir, l.ExtensionID)
	}
}

// versionOrDefault returns "1.0.0" when v is empty. On a first deploy
// GenerateVersion returns no per-extension versions, so update-path extensions
// (theme/function, which already carry an extension_id) end up with an empty
// version. The /deploy backend rejects an empty extension_version with
// InvalidParameter, so default it — checkout already does the same in its upsert
// leg. Later deploys carry the real generated version from newVers.
func versionOrDefault(v string) string {
	if v == "" {
		return "1.0.0"
	}
	return v
}

// buildUploadUpsert runs the shared first half of deploy/dev: resolve the
// extensions' identities, generate the new app+extension versions (on a
// Dashboard without resolve, then fetch extension_versions and match locals to
// remotes), then per-type build -> OSS upload (checkout/theme) -> upsert. It
// returns the deployed extensions and the generated app_version. Both Deploy
// (then ExtensionDeploy) and DevReport (then ExtensionDev) build on this.
//
// Version flow:
//   - GenerateVersion carries the local function ids and builds newVers
//     (extension_id -> extension_version) before matching.
//   - update extensions (extension_id known, from remote or local toml): take
//     their version from newVers[extID] BEFORE build/upsert.
//   - add extensions (no extension_id): use "1.0.0" (the upsert create path).
func buildUploadUpsert(ctx context.Context, deps DeployDeps) ([]DeployedExt, string, *output.ExitError) {
	// No local extensions is valid for both deploy and dev (v1 parity).
	pollInterval := deps.ThemePollInterval
	if pollInterval == 0 {
		pollInterval = ThemeVersionTaskPollInterval
	}
	maxRetry := deps.ThemePollMaxRetry
	if maxRetry == 0 {
		maxRetry = ThemeVersionTaskMaxPolls
	}
	dirByID := make(map[string]string, len(deps.Locals))
	for _, l := range deps.Locals {
		if l.ExtensionID == "" {
			continue
		}
		if first, ok := dirByID[l.ExtensionID]; ok {
			return nil, "", output.ErrWithHint(output.ExitValidation, output.TypeValidation,
				fmt.Sprintf("extensions/%s and extensions/%s have the same extension id %s", first, l.Dir, l.ExtensionID),
				"each extension needs its own id: delete the id from the copied extension's config")
		}
		dirByID[l.ExtensionID] = l.Dir
	}

	inputQueries := make(map[string]string)
	for _, l := range deps.Locals {
		if l.Type != "function" {
			continue
		}
		iq, iqErr := BuildInputQuery(l.MetafieldsQuery)
		if iqErr != nil {
			return nil, "", wrapExtErr(l, output.ErrValidation("input_query: %s", iqErr.Error()))
		}
		inputQueries[l.Dir] = iq
	}

	pairs, resolved, rx := resolveExtensions(ctx, deps)
	if rx != nil {
		return nil, "", rx
	}

	// generateVersion-first: build newVers[extension_id] = extension_version from
	// the freshly generated versions; keep gen.AppVersion for the app payload.
	// The local function ids ride along so the backend can version an
	// unregistered one in place (adoption, see matchLocals).
	isDevStr := ""
	if deps.IsDev {
		isDevStr = "1"
	}
	genStep := deps.Progress.Begin("Generating version")
	gen, err := deps.Dashboard.GenerateVersion(ctx, deps.PartnerID, deps.ClientID, isDevStr, deps.StoreID, localFunctionIDs(deps.Locals))
	if err != nil {
		genStep.Fail()
		return nil, "", apiOrInternal(err)
	}
	genStep.Done()
	newVers := make(map[string]string, len(gen.Extensions))
	// versByName indexes the same versions by (type, handle). After a store
	// switch a theme's id on this store differs from the id version/generate
	// reports (the first private source), or is empty when it must be created
	// here; the name still finds its next version.
	versByName := make(map[string]string, len(gen.Extensions))
	for _, e := range gen.Extensions {
		newVers[e.ExtensionID] = e.ExtensionVersion
		if e.Handle != "" {
			versByName[e.ExtensionType+"/"+e.Handle] = e.ExtensionVersion
		}
	}

	if !resolved {
		var mx *output.ExitError
		if pairs, mx = matchByVersions(ctx, deps, newVers); mx != nil {
			return nil, "", mx
		}
	}

	httpc := deps.HTTPClient
	if httpc == nil {
		httpc = &http.Client{}
	}
	up := &ossupload.Uploader{Client: deps.Store, HTTPClient: httpc}

	deployed := make([]DeployedExt, 0, len(pairs)) // non-nil so a no-extension deploy reports "[]", not null
	for _, p := range pairs {
		// extID is the existing extension id: the resolved id on the resolve
		// path; on the Diff path the remote match, else the local toml id. For an
		// update (extID set) the version comes from the generated newVers map;
		// for an add (no extID) it is "1.0.0" (create path).
		extID := p.Local.ExtensionID
		if p.Remote != nil {
			extID = p.Remote.ExtensionID
		}
		version := "1.0.0"
		byName := versByName[p.Local.Type+"/"+p.Local.Name]
		switch {
		case extID != "":
			version = newVers[extID]
			if version == "" {
				version = byName
			}
		case p.Local.Type == "theme" && byName != "":
			// A theme created on a new store must use the next version of the
			// extension, or copying it to the app's link collides with an
			// existing version.
			version = byName
		}

		// extension.json is deploy input for checkout (extends_fields below);
		// read it before the slow build/upload legs so a bad file fails fast.
		var coCfg map[string]any
		if isCheckoutType(p.Local.Type) {
			var cfgErr *output.ExitError
			if p.Local.Type == TypePostPurchase {
				coCfg, cfgErr = postPurchaseConfig(deps.ProjectRoot, p.Local.Dir)
			} else {
				coCfg, cfgErr = loadCheckoutExtJSON(deps.ProjectRoot, p.Local.Dir)
			}
			if cfgErr != nil {
				return nil, "", wrapExtErr(p.Local, cfgErr)
			}
		}

		// Build the artifact, then OSS-upload it (resource_url). This pair is
		// identical for all three types — checkout/theme upload their bundle, a
		// function uploads its javy wasm (which ALSO rides the multipart
		// functions/create|commit path; v1 parity: deploy.js builds every
		// extension then OSS-uploads its distPath). Build is often the slow leg
		// (vite/esbuild/javy), so build and upload are reported as separate steps.
		bld := deps.Progress.Begin("Building " + p.Local.Name)
		artifact, bErr := deps.BuildArtifact(ctx, p.Local)
		if bErr != nil {
			bld.Fail()
			return nil, "", wrapExtErr(p.Local, bErr)
		}
		bld.Done()

		upl := deps.Progress.Begin("Uploading " + p.Local.Name)
		resourceURL, uErr := up.Upload(ctx, artifact)
		if uErr != nil {
			upl.Fail()
			return nil, "", wrapExtErr(p.Local, uErr)
		}
		upl.Done()

		serverURL := ""
		if p.Local.Type == TypePostPurchase {
			if serverURL, uErr = buildAndUploadShouldRedirect(ctx, deps, up, p.Local); uErr != nil {
				return nil, "", wrapExtErr(p.Local, uErr)
			}
		}

		ups := deps.Progress.Begin("Upserting " + p.Local.Name)
		switch p.Local.Type {
		case "checkout", TypePostPurchase:
			// Base payload is v1's app-module shape {name, version, resource_url}
			// (+extension_id on commit). When extension.json exists it also rides
			// as extends_fields (same as `checkout push`), carrying
			// deleteTarget/placeholder.
			//
			// Commit-gate: mirror theme/function — require BOTH a known id AND a
			// non-empty generated version. A stale local toml id with no remote match
			// yields extID!="" but version=="" (not in newVers); treat it as a create.
			commitID := ""
			coVersion := "1.0.0"
			if extID != "" && version != "" {
				commitID = extID
				coVersion = version
			}
			inner := map[string]any{
				"resource_url": resourceURL,
				"version":      coVersion,
				"name":         p.Local.Name,
			}
			if p.Local.Type == TypePostPurchase {
				// The platform picks the provider app, and its secret for signing,
				// by the app's client_id; the server bundle rides alongside.
				inner["app_id"] = deps.ClientID
				inner[serverResourceField] = serverURL
			}
			if jErr := mergeCheckoutExtJSON(inner, coCfg, coVersion, commitID); jErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, jErr)
			}
			gotID, verID, cErr := upsertCheckout(ctx, deps.Store, inner, commitID)
			if cErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, postPurchaseUpsertErr(p.Local, cErr))
			}
			deployed = append(deployed, DeployedExt{
				ExtensionID: gotID, Name: p.Local.Name, Type: p.Local.Type,
				Version: coVersion, VersionID: verID, ResourceURL: resourceURL,
				ServerResourceURL: serverURL,
			})
		case "theme":
			// extID + the generated version drive upsertTheme's update path; an add
			// (empty extID, version "1.0.0") takes the create path.
			ext := Extension{
				ExtensionID:      extID,
				ExtensionName:    p.Local.Name,
				ExtensionType:    "theme",
				ExtensionVersion: version,
				ResourceURL:      resourceURL,
			}
			// Resolve path: connect when the server says the theme has no app
			// link yet. Diff path (older Dashboard): connect on create, as before.
			needsConnect := !(extID != "" && version != "")
			if p.Resolved {
				needsConnect = p.NeedsConnect
			}
			r, tErr := upsertTheme(ctx, ext, deps.Store, deps.Partner, needsConnect, pollInterval, maxRetry)
			if tErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, tErr)
			}
			deployed = append(deployed, DeployedExt{
				ExtensionID: r.ExtensionID, Name: p.Local.Name, Type: "theme",
				Version: versionOrDefault(version), VersionID: r.ExtensionVersionID, ResourceURL: resourceURL,
			})
		case "function":
			// Upsert the function code via the partner-openapi multipart endpoint.
			// The wasm (artifact) is the multipart `file` on functions/create|commit.
			// NOTE: whether the backend strictly REQUIRES the OSS resource_url for
			// the function leg is unconfirmed — on a dev store, empty resource_url →
			// 404 but a populated one still fails (404/500, non-deterministic), so a
			// dev /deploy never completed a function deploy. We match v1 regardless.
			entry := functionEntryPath(deps.ProjectRoot, p.Local.Dir)
			inputQuery := inputQueries[p.Local.Dir]
			// extID + the generated version drive upsertFunction's commit path; an
			// add (empty extID, version "1.0.0") takes the create path.
			ext := Extension{
				ExtensionID:      extID,
				ExtensionName:    p.Local.Name,
				ExtensionType:    "function",
				ExtensionVersion: version,
			}
			r, fErr := UpsertFunction(ctx, ext, deps.Partner, entry, artifact)
			if fErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, fErr)
			}
			deployed = append(deployed, DeployedExt{
				ExtensionID: r.ExtensionID, Name: p.Local.Name, Type: "function",
				Version: versionOrDefault(version), VersionID: r.ExtensionVersionID, ResourceURL: resourceURL,
				InputQuery: inputQuery,
			})
		default:
			ups.Fail()
			return nil, "", output.ErrValidation("unknown extension type %q in %s", p.Local.Type, p.Local.Dir)
		}
		ups.Done()

		// Persist the server-issued id into the extension toml so the NEXT
		// dev/deploy id-matches instead of re-creating (v1 deploy.js:156 /
		// dev.js:154). Only on change — the common update path stays write-free.
		if got := deployed[len(deployed)-1].ExtensionID; got != "" && deps.ProjectRoot != "" {
			if got != p.Local.ExtensionID {
				if wErr := WriteBackExtensionVersion(deps.ProjectRoot, p.Local.Dir, got, ""); wErr != nil {
					return nil, "", wrapExtErr(p.Local, output.ErrInternal("upsert succeeded but writing back extension id failed: %v", wErr))
				}
			}
			// v1-compat: migrate a legacy extension.config.json to a v2 toml. No-op otherwise.
			ext := deployed[len(deployed)-1]
			if mErr := MigrateV1Extension(deps.ProjectRoot, p.Local.Dir, got, ext.Name, ext.Type, ext.Version); mErr != nil {
				return nil, "", wrapExtErr(p.Local, output.ErrInternal("upsert succeeded but migrating v1 config failed: %v", mErr))
			}
			// Keep extension.json's id in sync too — `checkout push` reads only
			// that file and would re-create the extension on a stale/empty id.
			// A checkout_post_purchase coCfg carries platform fields the CLI adds;
			// its extension.json is not a `checkout push` input, so leave it as is.
			if coCfg != nil && p.Local.Type == "checkout" && strField(coCfg, "extensionId") != got {
				if wErr := writeBackExtensionJSONID(deps.ProjectRoot, p.Local.Dir, got, coCfg); wErr != nil {
					return nil, "", wrapExtErr(p.Local, output.ErrInternal("upsert succeeded but writing back extension.json failed: %v", wErr))
				}
			}
		}
	}
	return deployed, gen.AppVersion, nil
}
