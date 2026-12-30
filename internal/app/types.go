package app

import (
	"encoding/json"
	"strings"
)

// flexStr decodes a JSON string OR number into a string. The Dashboard returns
// some ids (e.g. partner id) as JSON numbers though the v1-derived contract
// assumed strings — tolerate both (real shape ≠ assumed shape).
type flexStr string

func (s *flexStr) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*s = flexStr(str)
		return nil
	}
	*s = flexStr(strings.TrimSpace(string(b))) // raw JSON number token
	return nil
}

type Partner struct {
	ID flexStr `json:"id"`
	// The Dashboard returns the partner's display name as "business_name" on both
	// /partners and /info (the app name uses "name", but the partner name does
	// not). Use the raw field the API actually sends, in and out.
	BusinessName string `json:"business_name"`
}
type App struct {
	ID       flexStr  `json:"id"` // internal numeric app id (apps-list endpoint)
	ClientID string   `json:"client_id"`
	Name     string   `json:"name"`
	Scopes   []string `json:"scopes"`
	// Dashboard settings; omitted when the response lacks them.
	AppURL      string `json:"app_url,omitempty"`
	RedirectURL string `json:"redirect_url,omitempty"`
	Embed       *bool  `json:"embed,omitempty"`
	Status      string `json:"status,omitempty"`
	// AppType is "standard" or "extension_only"; empty when the server predates it.
	AppType string `json:"app_type,omitempty"`
}
type AppConfig struct {
	ClientID     string   `json:"client_id"`
	Name         string   `json:"name"`
	Scopes       []string `json:"scopes"`
	ClientSecret string   `json:"client_secret"` // endpoint 5 only — never persisted
	PartnerID    string   `json:"partner_id"`    // endpoint 5 only
	AppURL       string   `json:"app_url"`
	RedirectURL  string   `json:"redirect_url"`
	Embed        *bool    `json:"embed"`
	Status       string   `json:"status"` // draft|submitted|in-review|rejected|published|unpublished
	AppType      string   `json:"app_type,omitempty"`
}

// App types. An extension-only app has no server, app URL or OAuth flow.
const (
	AppTypeStandard      = "standard"
	AppTypeExtensionOnly = "extension_only"
)

const (
	templateApp              = "app"
	templateAppExtensionOnly = "app_extension_only"
)

// IsExtensionOnly reports whether appType is extension-only; "" and unknown values are standard.
func IsExtensionOnly(appType string) bool { return appType == AppTypeExtensionOnly }

func TemplateKey(appType string) string {
	if IsExtensionOnly(appType) {
		return templateAppExtensionOnly
	}
	return templateApp
}

type Extension struct {
	ExtensionID      string `json:"extension_id"`
	ExtensionName    string `json:"extension_name"`
	ExtensionType    string `json:"extension_type"` // theme|checkout|function|checkout_post_purchase
	ExtensionVersion string `json:"extension_version"`
	// ExtensionVersionID is flexStr: the Dashboard's extension_versions /
	// version/generate responses return it as a JSON NUMBER, while functions/
	// create returns it as a string. flexStr decodes either and re-marshals as a
	// quoted string for the deploy body (the shape that /deploy accepts).
	ExtensionVersionID flexStr `json:"extension_version_id"`
	ResourceURL        string  `json:"resource_url"`
	// ServerResourceURL is a checkout_post_purchase extension's server bundle,
	// recorded with the app version; omitted for other types.
	ServerResourceURL string `json:"server_resource_url,omitempty"`
	// Exts is the version description sent to the version-task body as `exts`
	// (v1 field name). json:"-" — the version-task/PUT bodies are hand-built maps,
	// so this is a pure internal carrier and never marshals into any request body.
	Exts string `json:"-"`
	// InputQuery is a function extension's declared metafield reads (input_query
	// JSON string). It is sent in the deploy payload and stored on the extension
	// version, then read back at install time to bind the cart-transform function.
	InputQuery string `json:"input_query,omitempty"`
	// Handle is the extension name as version/generate reports it (newer
	// Dashboards only). Never sent: deploy payloads carry extension_name.
	Handle string `json:"handle,omitempty"`
}

type PartnersResp struct {
	Partners []Partner `json:"partners"`
}
type AppsResp struct {
	Apps  []App `json:"apps"`
	Total int   `json:"total"`
}
type TemplateResp struct {
	TemplateType string `json:"template_type"`
	HTTPS        string `json:"https"`
}
type CompleteInfo struct {
	User    map[string]any `json:"user"`
	Partner Partner        `json:"partner"`
	App     App            `json:"app"`
}
type ExtensionsResp struct {
	Extensions []Extension `json:"extensions"`
}
type DeployResp struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	// Released is nil when the server predates release orchestration (it then
	// always releases and sends neither field).
	Released *bool    `json:"released"`
	Release  *Release `json:"release"`
}

// Release statuses reported by the releases endpoints.
const (
	ReleasePending       = "pending"
	ReleaseRunning       = "running"
	ReleaseSucceeded     = "succeeded"
	ReleasePartialFailed = "partial_failed"
	ReleaseFailed        = "failed"
)

// Release is one release of an app version: every extension the release
// activates or deactivates, with its own result.
type Release struct {
	ID      flexStr `json:"id"`
	Version string  `json:"version"`
	Status  string  `json:"status"`
	Source  string  `json:"source,omitempty"`
	Attempt int     `json:"attempt,omitempty"`
	// ErrorCode/ErrorMessage say why the release as a whole failed.
	ErrorCode    string        `json:"error_code,omitempty"`
	ErrorMessage string        `json:"error_message,omitempty"`
	Items        []ReleaseItem `json:"items"`
}

type ReleaseItem struct {
	Type        string         `json:"type"`
	Handle      string         `json:"handle"`
	ExtensionID string         `json:"extension_id"`
	Version     string         `json:"version"`
	Action      string         `json:"action,omitempty"` // activate | deactivate
	Status      string         `json:"status"`           // pending|running|binding|succeeded|failed
	Error       *ReleaseError  `json:"error,omitempty"`
	Stores      *ReleaseStores `json:"stores,omitempty"` // installed-store progress (function, new checkout)
}

type ReleaseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ReleaseStores struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

type ReleaseResp struct {
	Release Release `json:"release"`
}

type ReleasesResp struct {
	Releases []Release `json:"releases"`
	HasMore  bool      `json:"has_more"`
}

// ResolveItem is one local extension sent to extensions/resolve.
type ResolveItem struct {
	Type    string `json:"type"`
	Handle  string `json:"handle"`
	LocalID string `json:"local_id"`
}

// ResolvedExt is one extensions/resolve result. ExtensionID is the id to use
// for this run; empty means "create it here" (status "new", or a theme whose
// private source does not exist on the current store yet).
type ResolvedExt struct {
	Type         string `json:"type"`
	Handle       string `json:"handle"`
	Status       string `json:"status"` // registered | new
	ExtensionID  string `json:"extension_id"`
	NeedsConnect bool   `json:"needs_connect"`
	LocalIDStale bool   `json:"local_id_stale"`
	// IdentityStatus is active | deactivated | deleted; empty from servers
	// that predate it.
	IdentityStatus string `json:"identity_status"`
	// OriginStoreID is the store the extension was first created on; a
	// different current store means the developer switched stores.
	OriginStoreID flexStr `json:"origin_store_id"`
}

type ResolveResp struct {
	Extensions []ResolvedExt `json:"extensions"`
}

type GenerateVersionResp struct {
	AppVersion string      `json:"app_version"`
	Extensions []Extension `json:"extensions"`
}
type VersionItem struct {
	ID        int    `json:"id"`
	Version   string `json:"version"`
	IsCurrent bool   `json:"is_current"` // the version currently released to stores
}
type VersionsResp struct {
	Versions []VersionItem `json:"versions"`
	HasMore  bool          `json:"has_more"`
}

// DeactivateResp is the deactivate result: the release of the app version
// built without the extension. ReleaseID is empty when nothing had to be
// released (the extension was already offline, or not in the live version).
type DeactivateResp struct {
	ReleaseID  flexStr `json:"release_id"`
	AppVersion string  `json:"app_version"`
	Status     string  `json:"status"`
}

type DeleteExtensionResp struct {
	Status string `json:"status"`
}
