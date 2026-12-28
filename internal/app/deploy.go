package app

import (
	"context"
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
	// ThemePollInterval/MaxRetry drive upsertTheme's task polling. Zero values
	// default to v1's 1s / 10 (tests inject fast values).
	ThemePollInterval time.Duration
	ThemePollMaxRetry int
	// Progress, when non-nil, reports the build/upload/upsert and report steps as
	// live timed lines. nil disables reporting (the default for tests).
	Progress *output.Progress
	// Warn receives warnings; nil discards them.
	Warn io.Writer
}

type DeployedExt struct {
	ExtensionID string `json:"extension_id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	// VersionID is empty for checkout extensions: the platform creates their versions.
	VersionID   string `json:"version_id,omitempty"`
	ResourceURL string `json:"resource_url"`
	// ServerResourceURL is a checkout_post_purchase extension's server bundle,
	// recorded with the app version alongside resource_url. Empty for others.
	ServerResourceURL string `json:"server_resource_url,omitempty"`
	// InputQuery is a function extension's declared metafield reads (input_query
	// JSON string); carried into the deploy payload. Empty for others.
	InputQuery string `json:"input_query,omitempty"`
	// checkout goes into the dev / deploy payload only, not into the result.
	checkout checkoutPayload
	dir      string // of a checkout extension
}

type DeployResult struct {
	Version    string        `json:"version"`
	Extensions []DeployedExt `json:"extensions"`
}

// previewVersion is the version a checkout preview is served with.
const previewVersion = "0.0.0"

// checkoutPayload is what the platform needs to save a checkout extension.
type checkoutPayload struct {
	ExtendsFields string
	TemplateName  string
	ThemeName     string
	Description   string
}

// deployPayload lists the extensions as the dev / deploy endpoints take them.
func deployPayload(deployed []DeployedExt) []Extension {
	exts := make([]Extension, 0, len(deployed))
	for _, d := range deployed {
		exts = append(exts, Extension{
			ExtensionID: d.ExtensionID, ExtensionName: d.Name,
			ExtensionType: d.Type, ExtensionVersion: d.Version,
			ExtensionVersionID: flexStr(d.VersionID), ResourceURL: d.ResourceURL,
			ServerResourceURL: d.ServerResourceURL, InputQuery: d.InputQuery,
			ExtendsFields: d.checkout.ExtendsFields, TemplateName: d.checkout.TemplateName,
			ThemeName: d.checkout.ThemeName, Description: d.checkout.Description,
		})
	}
	return exts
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
	// generated version); theme and function also carry the extension_version_id
	// from their upsert. The platform creates a checkout version itself.
	appPayload := map[string]any{"version": appVersion, "extensions": deployPayload(deployed)}
	depStep := deps.Progress.Begin("Deploying app")
	if _, err := deps.Dashboard.ExtensionDeploy(ctx, deps.PartnerID, deps.ClientID, deps.StoreID, appPayload); err != nil {
		depStep.Fail()
		return DeployResult{}, postPurchaseErr(deps.Locals, apiOrInternal(err))
	}
	depStep.Done()
	if ex := syncExtensionJSONIDs(deps.ProjectRoot, deployed); ex != nil {
		return DeployResult{}, ex
	}
	return DeployResult{Version: appVersion, Extensions: deployed}, nil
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

// warnUnadoptedCheckout names the checkout extensions whose configured id was
// not used; deployed is in the order of locals. An id with a generated version
// belongs to this app and gave way to the registered extension of the same name.
func warnUnadoptedCheckout(w io.Writer, locals []LocalExt, deployed []DeployedExt, newVers map[string]string) {
	if w == nil {
		return
	}
	for i, l := range locals {
		if i >= len(deployed) || !isCheckoutType(l.Type) || l.ExtensionID == "" || deployed[i].ExtensionID == l.ExtensionID {
			continue
		}
		if newVers[l.ExtensionID] != "" {
			fmt.Fprintf(w, "warning: extensions/%s: this app already has an extension named %q (%s); using it instead of %s, and the id in its config will change\n",
				l.Dir, l.Name, deployed[i].ExtensionID, l.ExtensionID)
			continue
		}
		fmt.Fprintf(w, "warning: extensions/%s: extension %s is not available to this app; using %s instead, and the id in its config will change\n",
			l.Dir, l.ExtensionID, deployed[i].ExtensionID)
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

// buildUploadUpsert runs the shared first half of deploy/dev: generate the new
// app+extension versions, fetch remote extension_versions, match locals to
// remotes, then per-type build -> OSS upload (checkout/theme) -> upsert. It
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
		pollInterval = 1 * time.Second
	}
	maxRetry := deps.ThemePollMaxRetry
	if maxRetry == 0 {
		maxRetry = 10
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

	isDevStr := ""
	if deps.IsDev {
		isDevStr = "1"
	}
	genStep := deps.Progress.Begin("Generating version")
	gen, err := deps.Dashboard.GenerateVersion(ctx, deps.PartnerID, deps.ClientID, isDevStr, deps.StoreID,
		localIDs(deps.Locals, func(t string) bool { return t == "function" }), localIDs(deps.Locals, isCheckoutType))
	if err != nil {
		genStep.Fail()
		return nil, "", apiOrInternal(err)
	}
	genStep.Done()
	newVers := make(map[string]string, len(gen.Extensions))
	for _, e := range gen.Extensions {
		newVers[e.ExtensionID] = e.ExtensionVersion
	}

	q := map[string]any{}
	if deps.IsDev {
		q["is_dev"] = "1"
	}
	verStep := deps.Progress.Begin("Fetching extension versions")
	remote, err := deps.Dashboard.GetExtensionVersions(ctx, deps.PartnerID, deps.ClientID, q)
	if err != nil {
		verStep.Fail()
		return nil, "", apiOrInternal(err)
	}
	verStep.Done()
	pairs, dx := matchLocals(deps.Locals, remote.Extensions, newVers)
	if dx != nil {
		return nil, "", dx
	}
	warnUnadopted(deps.Warn, pairs, newVers)

	httpc := deps.HTTPClient
	if httpc == nil {
		httpc = &http.Client{}
	}
	up := &ossupload.Uploader{Client: deps.Store, HTTPClient: httpc}

	deployed := make([]DeployedExt, 0, len(pairs)) // non-nil so a no-extension deploy reports "[]", not null
	for _, p := range pairs {
		// extID is the existing extension id (remote match, else the local toml
		// id). For an update (extID set) the version comes from the generated
		// newVers map; for an add (no extID) it is "1.0.0" (create path).
		extID := p.Local.ExtensionID
		if p.Remote != nil {
			extID = p.Remote.ExtensionID
		}
		version := "1.0.0"
		if extID != "" {
			version = newVers[extID]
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
		// identical for all types — checkout/theme upload their bundle, a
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
			// Nothing is written here: the dev / deploy call carries the content and
			// the platform saves it after checking that the app and the store are
			// the developer's. dev saves the store's preview, which has no version;
			// deploy creates a version.
			//
			// A new extension gets its id here and it is written to the toml before
			// that call, so a retry after a timeout reaches the same extension.
			coID, coVersion, fieldsVersion := extID, "", previewVersion
			if coID == "" {
				coID = newExtensionID()
			}
			if !deps.IsDev {
				coVersion = versionOrDefault(version)
				fieldsVersion = coVersion
			}
			payload, jErr := buildCheckoutPayload(coCfg, fieldsVersion, coID)
			if jErr != nil {
				ups.Fail()
				return nil, "", wrapExtErr(p.Local, jErr)
			}
			deployed = append(deployed, DeployedExt{
				ExtensionID: coID, Name: p.Local.Name, Type: p.Local.Type,
				Version: coVersion, ResourceURL: resourceURL,
				ServerResourceURL: serverURL, checkout: payload, dir: p.Local.Dir,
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
			r, tErr := upsertTheme(ctx, ext, deps.Store, deps.Partner, pollInterval, maxRetry)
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
			if mErr := MigrateV1Extension(deps.ProjectRoot, p.Local.Dir, got, ext.Name, ext.Type, versionOrDefault(ext.Version)); mErr != nil {
				return nil, "", wrapExtErr(p.Local, output.ErrInternal("upsert succeeded but migrating v1 config failed: %v", mErr))
			}
		}
	}
	warnUnadoptedCheckout(deps.Warn, deps.Locals, deployed, newVers)
	return deployed, gen.AppVersion, nil
}
