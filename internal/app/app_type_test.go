package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestAppType_IsExtensionOnlyAndTemplateKey(t *testing.T) {
	for _, tc := range []struct {
		appType  string
		extOnly  bool
		template string
	}{
		{AppTypeExtensionOnly, true, "app_extension_only"},
		{AppTypeStandard, false, "app"},
		{"", false, "app"}, // an older server sends no app_type
		{"something_else", false, "app"},
	} {
		t.Run(tc.appType, func(t *testing.T) {
			if got := IsExtensionOnly(tc.appType); got != tc.extOnly {
				t.Errorf("IsExtensionOnly(%q) = %v, want %v", tc.appType, got, tc.extOnly)
			}
			if got := TemplateKey(tc.appType); got != tc.template {
				t.Errorf("TemplateKey(%q) = %q, want %q", tc.appType, got, tc.template)
			}
		})
	}
}

func TestDashboard_CreateApp_AppType(t *testing.T) {
	for _, tc := range []struct {
		name     string
		appType  string
		respType string
		wantSent any // nil = app_type absent from the body
	}{
		{"extension-only sends app_type", AppTypeExtensionOnly, AppTypeExtensionOnly, AppTypeExtensionOnly},
		{"standard sends no app_type", AppTypeStandard, AppTypeStandard, nil},
		{"unset sends no app_type", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/cli/v2/partners/p1/apps" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				app := map[string]any{"client_id": "cid", "name": "N", "scopes": []string{"read"}}
				if tc.respType != "" {
					app["app_type"] = tc.respType
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app": app}})
			}))
			defer srv.Close()

			got, err := NewDashboard(client.New(srv.URL), "ptok").CreateApp(context.Background(), "p1", "N", tc.appType)
			if err != nil {
				t.Fatalf("CreateApp: %v", err)
			}
			if body["app_name"] != "N" {
				t.Errorf("app_name = %v, want N", body["app_name"])
			}
			if sent, ok := body["app_type"]; tc.wantSent == nil && ok {
				t.Errorf("app_type = %v, want it absent", sent)
			} else if tc.wantSent != nil && sent != tc.wantSent {
				t.Errorf("app_type = %v, want %v", sent, tc.wantSent)
			}
			if got.ClientID != "cid" || got.AppType != tc.respType {
				t.Errorf("created = %+v, want client_id cid and app_type %q", got, tc.respType)
			}
		})
	}
}

func TestDashboard_CreateApp_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":"INVALID","message":"bad"}`))
	}))
	defer srv.Close()
	if _, err := NewDashboard(client.New(srv.URL), "ptok").CreateApp(context.Background(), "p1", "N", AppTypeExtensionOnly); err == nil {
		t.Fatal("expected an error from a 422")
	}
}

func TestDashboard_GetAppConfig_AppType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
			"app": map[string]any{"client_id": "cid", "secret": "s", "app_type": "extension_only"}}})
	}))
	defer srv.Close()
	cfg, err := NewDashboard(client.New(srv.URL), "ptok").GetAppConfig(context.Background(), "p1", "cid")
	if err != nil {
		t.Fatalf("GetAppConfig: %v", err)
	}
	if !IsExtensionOnly(cfg.AppType) {
		t.Errorf("AppType = %q, want extension_only", cfg.AppType)
	}
}

// devServer serves the dev flow for one new checkout extension and records the
// /dev app payload. devStatus != 200 fails the /dev call.
func devServer(t *testing.T, devStatus int, devBody *map[string]any) *httptest.Server {
	t.Helper()
	var ossURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"e1","id":"v1id"}}}`))
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v1"}})
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/dev", func(w http.ResponseWriter, r *http.Request) {
		if devStatus != http.StatusOK {
			w.WriteHeader(devStatus)
			_, _ = w.Write([]byte(`{"code":"INTERNAL_ERROR","message":"boom"}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		var env map[string]any
		_ = json.Unmarshal(b, &env)
		if a, ok := env["app"].(map[string]any); ok {
			*devBody = a
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ossURL = srv.URL + "/upload"
	return srv
}

func devDeps(t *testing.T, srvURL string, httpc *http.Client) DeployDeps {
	t.Helper()
	dir := t.TempDir()
	store := client.New(srvURL)
	store.SetBearerToken("store-tok")
	return DeployDeps{
		Dashboard: NewDashboard(client.New(srvURL), "ptok"),
		Store:     store, HTTPClient: httpc,
		PartnerID: "p1", ClientID: "cid_1",
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
}

func TestDevExtensionOnly_NoAppURIs(t *testing.T) {
	var body map[string]any
	srv := devServer(t, http.StatusOK, &body)
	res, ex := DevExtensionOnly(context.Background(), devDeps(t, srv.URL, srv.Client()))
	if ex != nil {
		t.Fatalf("DevExtensionOnly: %v", ex)
	}
	if res.AppURL != "" || res.RedirectURL != "" || res.InstallURL != "" {
		t.Errorf("result carries server URLs: %+v", res)
	}
	if res.Version != "v1" || len(res.Extensions) != 1 || res.Extensions[0].ExtensionID != "e1" {
		t.Errorf("result = %+v, want version v1 and extension e1", res)
	}
	for _, k := range []string{"dev_app_uri", "dev_redirect_uri"} {
		if _, ok := body[k]; ok {
			t.Errorf("/dev payload has %s for an extension-only app: %v", k, body)
		}
	}
	if body["version"] != "v1" {
		t.Errorf("/dev payload version = %v, want v1", body["version"])
	}
	// The JSON result leaves the empty URLs out.
	b, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"install_url", "app_url", "redirect_url"} {
		if _, ok := m[k]; ok {
			t.Errorf("JSON result has empty %s: %s", k, b)
		}
	}
}

func TestDevExtensionOnly_DevCallFails(t *testing.T) {
	var body map[string]any
	srv := devServer(t, http.StatusInternalServerError, &body)
	if _, ex := DevExtensionOnly(context.Background(), devDeps(t, srv.URL, srv.Client())); ex == nil {
		t.Fatal("expected an error when /dev fails")
	}
}
