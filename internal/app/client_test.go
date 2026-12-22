package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
)

func TestDashboard_GetPartners(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/v2/partners" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		// Real shape: the partner display name is "business_name", not "name".
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "Success",
			"data": map[string]any{"partners": []map[string]any{{"id": "p1", "business_name": "Acme"}}},
		})
	}))
	defer srv.Close()

	d := NewDashboard(client.New(srv.URL), "partner_tok")
	out, err := d.GetPartners(context.Background())
	if err != nil {
		t.Fatalf("GetPartners: %v", err)
	}
	if len(out.Partners) != 1 || out.Partners[0].ID != "p1" || out.Partners[0].BusinessName != "Acme" {
		t.Fatalf("partners = %+v (BusinessName should decode from business_name)", out)
	}
}

func TestDashboard_GetAppConfig_ReturnsSecretAndPartnerID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/v2/partners/p1/apps/cid_1" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		// Real shape: app nested under "app"; secret field is "secret"; no
		// partner_id in the body (the caller's is carried through).
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "Success",
			"data": map[string]any{"app": map[string]any{"client_id": "cid_1", "id": 9799759, "secret": "sec", "scopes": []string{"read"}}},
		})
	}))
	defer srv.Close()

	d := NewDashboard(client.New(srv.URL), "partner_tok")
	cfg, err := d.GetAppConfig(context.Background(), "p1", "cid_1")
	if err != nil {
		t.Fatalf("GetAppConfig: %v", err)
	}
	if cfg.ClientID != "cid_1" || cfg.ClientSecret != "sec" || cfg.PartnerID != "p1" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestDeployBody_StoreID(t *testing.T) {
	app := map[string]any{"version": "1.0.0"}

	// numeric store id -> present as a uint64 (the backend's store_id is uint64;
	// a string yields a 400, an absent value a 404 — v1 sends it as a number).
	b := deployBody(app, "365580")
	if got, ok := b["store_id"].(uint64); !ok || got != 365580 {
		t.Fatalf("store_id = %#v, want uint64(365580)", b["store_id"])
	}
	if _, ok := b["app"]; !ok {
		t.Fatal("deployBody must wrap the payload under \"app\"")
	}

	// empty / non-numeric store id -> store_id omitted entirely.
	for _, sid := range []string{"", "abc", "x365580"} {
		if _, present := deployBody(app, sid)["store_id"]; present {
			t.Fatalf("store_id must be omitted for %q", sid)
		}
	}
}

// TestExtensionDeploy_StoreIDIsJSONNumber wires a numeric store id through
// ExtensionDeploy and asserts the on-the-wire body carries store_id as a JSON
// number (not a string) — the backend's AppDeployForm.store_id is uint64 and
// rejects a string with a 400 (verified live; v1 parity).
func TestExtensionDeploy_StoreIDIsJSONNumber(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{}})
	}))
	defer srv.Close()

	d := NewDashboard(client.New(srv.URL), "ptok")
	if _, err := d.ExtensionDeploy(context.Background(), "p1", "cid_1", "365580",
		map[string]any{"version": "1.0.0", "extensions": []any{}}, DeployOptions{}); err != nil {
		t.Fatalf("ExtensionDeploy: %v", err)
	}
	// encoding/json decodes a JSON number into float64; a string would decode to
	// string and fail this assertion (catching the regression).
	if got, ok := gotBody["store_id"].(float64); !ok || got != 365580 {
		t.Fatalf("store_id on the wire = %#v, want JSON number 365580", gotBody["store_id"])
	}
}

// Dashboard fields decode; embed false stays distinct from absent.
func TestDashboard_GetAppConfig_DashboardFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "Success",
			"data": map[string]any{"app": map[string]any{"client_id": "cid_1", "name": "A",
				"app_url": "https://a.dev/auth", "redirect_url": "https://a.dev/cb", "embed": false, "status": "draft"}},
		})
	}))
	defer srv.Close()

	d := NewDashboard(client.New(srv.URL), "partner_tok")
	cfg, err := d.GetAppConfig(context.Background(), "p1", "cid_1")
	if err != nil {
		t.Fatalf("GetAppConfig: %v", err)
	}
	if cfg.AppURL != "https://a.dev/auth" || cfg.RedirectURL != "https://a.dev/cb" || cfg.Status != "draft" {
		t.Fatalf("config = %+v", cfg)
	}
	if cfg.Embed == nil || *cfg.Embed {
		t.Fatalf("embed should decode to &false, got %v", cfg.Embed)
	}
}

// UpdateApp PATCHes exactly the given keys and returns the stored app.
func TestDashboard_UpdateApp_PatchesGivenKeysOnly(t *testing.T) {
	var gotMethod string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		if r.URL.Path != "/api/cli/v2/partners/p1/apps/cid_1" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "Success",
			"data": map[string]any{"app": map[string]any{"client_id": "cid_1", "name": "A",
				"app_url": "https://n.dev/auth", "redirect_url": "https://old.dev/cb", "embed": false, "status": "draft"}},
		})
	}))
	defer srv.Close()

	d := NewDashboard(client.New(srv.URL), "partner_tok")
	out, err := d.UpdateApp(context.Background(), "p1", "cid_1", map[string]any{"app_url": "https://n.dev/auth", "embed": false})
	if err != nil {
		t.Fatalf("UpdateApp: %v", err)
	}
	if gotMethod != http.MethodPatch {
		t.Fatalf("method = %s, want PATCH", gotMethod)
	}
	if len(gotBody) != 2 || gotBody["app_url"] != "https://n.dev/auth" || gotBody["embed"] != false {
		t.Fatalf("body = %v, want exactly app_url + embed", gotBody)
	}
	if out.AppURL != "https://n.dev/auth" || out.RedirectURL != "https://old.dev/cb" || out.PartnerID != "p1" {
		t.Fatalf("out = %+v", out)
	}
}

func TestDeployRequestBody_ReleaseSwitches(t *testing.T) {
	cases := []struct {
		name        string
		opts        DeployOptions
		wantRelease any // nil = key absent
	}{
		{"default body unchanged", DeployOptions{}, nil},
		{"no-release", DeployOptions{NoRelease: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := deployRequestBody(map[string]any{"version": "1.0.0"}, "1", tc.opts)
			for key, want := range map[string]any{"release": tc.wantRelease, "partial": nil} {
				got, present := b[key]
				if want == nil && present {
					t.Fatalf("%s must be absent, body = %v", key, b)
				}
				if want != nil && got != want {
					t.Fatalf("%s = %#v, want %#v", key, got, want)
				}
			}
		})
	}
}

func TestDashboard_ExtensionLifecyclePaths(t *testing.T) {
	cases := []struct {
		name, handle, wantURI string
		del                   bool
	}{
		{name: "deactivate", handle: "upsell-banner", wantURI: "POST /api/cli/v2/partners/p1/apps/c1/extensions/checkout/upsell-banner/deactivate"},
		{name: "deactivate escapes handle", handle: "a/b c", wantURI: "POST /api/cli/v2/partners/p1/apps/c1/extensions/checkout/a%2Fb%20c/deactivate"},
		{name: "delete", handle: "upsell-banner", del: true, wantURI: "DELETE /api/cli/v2/partners/p1/apps/c1/extensions/checkout/upsell-banner"},
		{name: "delete escapes handle", handle: "a/b", del: true, wantURI: "DELETE /api/cli/v2/partners/p1/apps/c1/extensions/checkout/a%2Fb"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Method + " " + r.RequestURI
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success",
					"data": map[string]any{"release_id": 742, "status": "succeeded"}})
			}))
			defer srv.Close()
			d := NewDashboard(client.New(srv.URL), "tok")
			var err error
			if c.del {
				_, err = d.DeleteExtension(context.Background(), "p1", "c1", "checkout", c.handle)
			} else {
				var resp DeactivateResp
				resp, err = d.DeactivateExtension(context.Background(), "p1", "c1", "checkout", c.handle)
				if resp.ReleaseID != "742" {
					t.Errorf("release_id = %q, want 742 (numeric id decoded as string)", resp.ReleaseID)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != c.wantURI {
				t.Errorf("request = %q, want %q", got, c.wantURI)
			}
		})
	}
}

func TestDashboard_GenerateVersion_Query(t *testing.T) {
	cases := []struct {
		name        string
		isDev       string
		storeID     string
		functionIDs []string
		want        map[string][]string
	}{
		{"deploy", "", "365580", []string{"fn1", "fn2"},
			map[string][]string{"store_id": {"365580"}, "function_ids": {"fn1", "fn2"}}},
		{"dev", "1", "365580", nil,
			map[string][]string{"is_dev": {"1"}, "store_id": {"365580"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string][]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/cli/v2/partners/p1/apps/cid_1/version/generate" {
					t.Errorf("path = %s", r.URL.Path)
				}
				got = r.URL.Query()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
					"app_version": "", "extensions": []any{map[string]any{"extension_id": "fn1", "extension_version": "1.0.6"}}}})
			}))
			defer srv.Close()

			d := NewDashboard(client.New(srv.URL), "ptok")
			out, err := d.GenerateVersion(context.Background(), "p1", "cid_1", tc.isDev, tc.storeID, tc.functionIDs)
			if err != nil {
				t.Fatalf("GenerateVersion: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("query = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if strings.Join(got[k], ",") != strings.Join(v, ",") {
					t.Fatalf("query[%s] = %v, want %v (full %v)", k, got[k], v, got)
				}
			}
			if len(out.Extensions) != 1 || out.Extensions[0].ExtensionVersion != "1.0.6" {
				t.Fatalf("extensions = %+v", out.Extensions)
			}
		})
	}
}

func TestDashboard_DevClean(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/cli/v2/partners/p1/apps/cid_1/dev/clean" {
			t.Fatalf("%s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
			"installed": true,
			"extensions": []map[string]any{
				{"extension_id": "e1", "extension_name": "upsell", "extension_type": "checkout_post_purchase", "result": "removed"},
				{"extension_id": "e2", "extension_name": "bundle", "extension_type": "function", "result": "failed", "message": "down"},
			},
		}})
	}))
	defer srv.Close()

	out, err := NewDashboard(client.New(srv.URL), "ptok").DevClean(context.Background(), "p1", "cid_1", "42")
	if err != nil {
		t.Fatalf("DevClean: %v", err)
	}
	// store_id goes as a JSON number and nothing else is sent.
	if len(gotBody) != 1 || gotBody["store_id"] != float64(42) {
		t.Errorf("body = %v, want only store_id 42", gotBody)
	}
	if !out.Installed || len(out.Extensions) != 2 {
		t.Fatalf("resp = %+v", out)
	}
	if f := out.Failed(); len(f) != 1 || f[0].ExtensionName != "bundle" {
		t.Errorf("Failed() = %+v, want only bundle", f)
	}
}
