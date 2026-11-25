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
	// InputQuery is a function extension's declared metafield reads (input_query
	// JSON string); carried into the deploy payload. Empty for others.
	InputQuery string `json:"input_query,omitempty"`
	// DevOnly marks a theme extension that app dev pushed to its dev documents
	// only: no version was built, Version/VersionID are its existing ones.
	DevOnly bool `json:"dev_only,omitempty"`
}

type DeployResult struct {
	Version    string        `json:"version"`
	Extensions []DeployedExt `json:"extensions"`
	// Released/Release echo the server's release result; both are absent from
	// servers without release orchestration.
	Released *bool    `json:"released,omitempty"`
	Release  *Release `json:"release,omitempty"`
}

// Deploy runs the chain: remote extension_versions -> diff -> per-type build ->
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
			InputQuery: d.InputQuery,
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

// matchExtensions pairs each local extension with its server identity. It asks
// extensions/resolve first; a 404 there means an older Dashboard without the
// endpoint, so it falls back to extension_versions + Diff (previous behavior).
//
// The extension name format is enforced only on the resolve path, where the
// name is the server identity: a malformed name fails there (the server
// rejects the whole request with a 400 before resolving anything) and is only
// warned about on the fallback path, which never checked it.
func matchExtensions(ctx context.Context, deps DeployDeps) ([]Pair, *output.ExitError) {
	if len(deps.Locals) == 0 {
		return nil, nil
	}
	formatErr := HandleFormatError(deps.Locals)
	items := make([]ResolveItem, 0, len(deps.Locals))
	for _, l := range deps.Locals {
		items = append(items, ResolveItem{Type: l.Type, Handle: l.Name, LocalID: l.ExtensionID})
	}
	resStep := deps.Progress.Begin("Resolving extensions")
	res, err := deps.Dashboard.ResolveExtensions(ctx, deps.PartnerID, deps.ClientID, deps.StoreID, deps.IsDev, items)
	var he *client.HTTPError
	isHTTP := errors.As(err, &he)
	switch {
	case formatErr != nil && (err == nil || isHTTP && he.StatusCode == http.StatusBadRequest):
		resStep.Fail()
		return nil, formatErr
	case err == nil:
		resStep.Done()
		return pairsFromResolve(deps, res)
	case !isHTTP || he.StatusCode != http.StatusNotFound:
		resStep.Fail()
		return nil, apiOrInternal(err)
	}
	resStep.Done()
	if formatErr != nil && deps.Warn != nil {
		fmt.Fprintf(deps.Warn, "warning: %s; newer servers reject these names, rename them before upgrading\n", formatErr.Detail.Message)
	}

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
	return Diff(deps.Locals, remote.Extensions)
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

// buildUploadUpsert runs the shared first half of deploy/dev: validate locals,
// fetch remote extension_versions, diff, generate the new app+extension versions,
// then per-type build -> OSS upload (checkout/theme) -> upsert. It returns the
// deployed extensions and the generated app_version. Both Deploy (then
// ExtensionDeploy) and DevReport (then ExtensionDev) build on this.
//
// Version flow (v1 parity, deploy.js/dev.js generateNewVersion):
//   - generateVersion-first: after Diff, call GenerateVersion and build a
//     newVers map (extension_id -> extension_version) from its extensions.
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
	pairs, mx := matchExtensions(ctx, deps)
	if mx != nil {
		return nil, "", mx
	}

	// generateVersion-first: build newVers[extension_id] = extension_version from
	// the freshly generated versions; keep gen.AppVersion for the app payload.
	isDevStr := ""
	if deps.IsDev {
		isDevStr = "1"
	}
	genStep := deps.Progress.Begin("Generating version")
	gen, err := deps.Dashboard.GenerateVersion(ctx, deps.PartnerID, deps.ClientID, isDevStr, deps.StoreID)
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

	httpc := deps.HTTPClient
	if httpc == nil {
		httpc = &http.Client{}
	}
	up := &ossupload.Uploader{Client: deps.Store, HTTPClient: httpc}

	var devVersions devThemeVersions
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
		if p.Local.Type == "checkout" {
			var cfgErr *output.ExitError
			if coCfg, cfgErr = loadCheckoutExtJSON(deps.ProjectRoot, p.Local.Dir); cfgErr != nil {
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

		ups := deps.Progress.Begin("Upserting " + p.Local.Name)
		switch p.Local.Type {
		case "checkout":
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
			if jErr := mergeCheckoutExtJSON(inner, coCfg, coVersion, commitID); jErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, jErr)
			}
			gotID, verID, cErr := upsertCheckout(ctx, deps.Store, inner, commitID)
			if cErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, cErr)
			}
			deployed = append(deployed, DeployedExt{
				ExtensionID: gotID, Name: p.Local.Name, Type: "checkout",
				Version: coVersion, VersionID: verID, ResourceURL: resourceURL,
			})
		case "theme":
			if deps.IsDev && extID != "" {
				// Registered: app dev only pushes the dev documents (read by the
				// ext_debug preview); no version is built or enabled.
				if ex := PushDevDoctree(ctx, deps.Store, extID, resourceURL, pollInterval, maxRetry); ex != nil {
					ups.Fail()
					return nil, "", wrapExtErr(p.Local, ex)
				}
				cur, vErr := devVersions.of(ctx, deps, p, extID)
				if vErr != nil {
					ups.Fail()
					return nil, "", wrapExtErr(p.Local, vErr)
				}
				deployed = append(deployed, DeployedExt{
					ExtensionID: extID, Name: p.Local.Name, Type: "theme",
					Version: cur.ExtensionVersion, VersionID: string(cur.ExtensionVersionID), ResourceURL: resourceURL,
					DevOnly: true,
				})
				break
			}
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
			if deps.IsDev {
				// First app dev run: the extension had to be registered (that
				// builds 1.0.0); the preview still reads the dev documents.
				if ex := PushDevDoctree(ctx, deps.Store, r.ExtensionID, resourceURL, pollInterval, maxRetry); ex != nil {
					ups.Fail()
					return nil, "", wrapExtErr(p.Local, ex)
				}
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
			// Validate + serialize the declared metafield reads up front so a bad
			// toml fails before any upload. The declaration travels in the deploy
			// payload below.
			inputQuery, iqErr := BuildInputQuery(p.Local.MetafieldsQuery)
			if iqErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, output.ErrValidation("function %q input_query: %s", p.Local.Name, iqErr.Error()))
			}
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
			if coCfg != nil && strField(coCfg, "extensionId") != got {
				if wErr := writeBackExtensionJSONID(deps.ProjectRoot, p.Local.Dir, got, coCfg); wErr != nil {
					return nil, "", wrapExtErr(p.Local, output.ErrInternal("upsert succeeded but writing back extension.json failed: %v", wErr))
				}
			}
		}
	}
	return deployed, gen.AppVersion, nil
}

// devThemeVersions looks up the existing dev version of registered theme
// extensions, which app dev reports to /dev without building a new one. The
// Diff path already carries it; the resolve path does not, so the dev
// extension_versions list is fetched once, on first need.
type devThemeVersions struct {
	byID map[string]Extension
}

func (v *devThemeVersions) of(ctx context.Context, deps DeployDeps, p Pair, extID string) (Extension, *output.ExitError) {
	if p.Remote != nil && p.Remote.ExtensionVersion != "" {
		return *p.Remote, nil
	}
	if v.byID == nil {
		resp, err := deps.Dashboard.GetExtensionVersions(ctx, deps.PartnerID, deps.ClientID, map[string]any{"is_dev": "1"})
		if err != nil {
			return Extension{}, apiOrInternal(err)
		}
		v.byID = make(map[string]Extension, len(resp.Extensions))
		for _, e := range resp.Extensions {
			v.byID[e.ExtensionID] = e
		}
	}
	e, ok := v.byID[extID]
	if !ok {
		return Extension{}, output.Errorf(output.ExitAPI, output.TypeAPI,
			"theme extension %s has no dev version on the server", extID)
	}
	return e, nil
}
