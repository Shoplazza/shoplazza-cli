package app

import (
	"context"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// DevResult is the printable outcome of a dev session: the install URL plus the
// tunnel-derived OAuth URIs (mirrors v1's "Your App/Redirect/Install URL"). An
// extension-only app has no tunnel, so its URIs are omitted.
type DevResult struct {
	InstallURL  string        `json:"install_url,omitempty"`
	AppURL      string        `json:"app_url,omitempty"`
	RedirectURL string        `json:"redirect_url,omitempty"`
	Version     string        `json:"version"`
	Extensions  []DeployedExt `json:"extensions"`
	// Warning is the platform's note on something it could not set up for this
	// store, e.g. why a post-purchase page was not enabled. The session still runs.
	Warning string `json:"warning,omitempty"`
}

// DevReport runs the dev half: build/upload/upsert the locals (is_dev), then
// report the dev session to the Dashboard /dev endpoint with the tunnel-derived
// URIs, and return the install URL. publicURL is the tunnel base; appPath and
// callbackPath are the OAuth routes (e.g. "/auth", "/auth/callback").
func DevReport(ctx context.Context, deps DeployDeps, publicURL, appPath, callbackPath string) (DevResult, *output.ExitError) {
	appURL := publicURL + appPath
	redirectURL := publicURL + callbackPath
	res, ex := devPush(ctx, deps, map[string]any{
		"dev_app_uri":      appURL,
		"dev_redirect_uri": redirectURL,
	})
	if ex != nil {
		return DevResult{}, ex
	}
	res.AppURL, res.RedirectURL = appURL, redirectURL
	return res, nil
}

// DevExtensionOnly is DevReport for an extension-only app: the same build,
// upload and /dev call, but with no app URIs since there is no app server. The
// platform installs the app on the dev store itself.
func DevExtensionOnly(ctx context.Context, deps DeployDeps) (DevResult, *output.ExitError) {
	return devPush(ctx, deps, nil)
}

// devPush builds/uploads/upserts the locals as dev versions and reports them to
// /dev; extra is merged into the /dev app payload.
func devPush(ctx context.Context, deps DeployDeps, extra map[string]any) (DevResult, *output.ExitError) {
	deps.IsDev = true // dev always lists/builds against is_dev extension_versions.

	// buildUploadUpsert runs the generateVersion-first flow (is_dev) and returns
	// the generated app_version used in the /dev payload (v1 parity: dev.js uses
	// generateNewVersion's app_version).
	deployed, appVersion, ex := buildUploadUpsert(ctx, deps)
	if ex != nil {
		return DevResult{}, ex
	}

	// extension_version and extension_version_id now populated from upsert results
	// (v1 parity: completeExtensions includes these fields in the /dev body).
	exts := make([]Extension, 0, len(deployed))
	for _, d := range deployed {
		exts = append(exts, Extension{
			ExtensionID: d.ExtensionID, ExtensionName: d.Name,
			ExtensionType: d.Type, ExtensionVersion: d.Version,
			ExtensionVersionID: flexStr(d.VersionID), ResourceURL: d.ResourceURL,
			ServerResourceURL: d.ServerResourceURL, InputQuery: d.InputQuery,
		})
	}
	appPayload := map[string]any{
		"version":    appVersion,
		"extensions": exts,
	}
	for k, v := range extra {
		appPayload[k] = v
	}
	devStep := deps.Progress.Begin("Reporting dev session")
	m, err := deps.Dashboard.ExtensionDev(ctx, deps.PartnerID, deps.ClientID, deps.StoreID, appPayload)
	if err != nil {
		devStep.Fail()
		return DevResult{}, apiOrInternal(err)
	}
	devStep.Done()
	installURL, _ := m["install_url"].(string)
	warning, _ := m["warning"].(string)

	return DevResult{
		InstallURL: installURL,
		Version:    appVersion,
		Extensions: deployed,
		Warning:    warning,
	}, nil
}
