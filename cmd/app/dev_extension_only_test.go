package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
)

// extOnlyDevServer serves version/generate, extension_versions and /dev for an
// app with no local extensions; devStatus != 200 fails /dev, and a non-empty
// warning is the platform's /dev warning.
func extOnlyDevServer(t *testing.T, devStatus int, warning string, devApp *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ok := func(data map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
		}
		switch r.URL.Path {
		case "/api/cli/v2/partners/p1/apps/cid_1/version/generate":
			ok(map[string]any{"app_version": "v9"})
		case "/api/cli/v2/partners/p1/apps/cid_1/extension_versions":
			ok(map[string]any{"extensions": []any{}})
		case "/api/cli/v2/partners/p1/apps/cid_1/dev":
			if devStatus != http.StatusOK {
				w.WriteHeader(devStatus)
				_, _ = w.Write([]byte(`{"code":"INTERNAL_ERROR","message":"boom"}`))
				return
			}
			b, _ := io.ReadAll(r.Body)
			var env map[string]any
			_ = json.Unmarshal(b, &env)
			*devApp, _ = env["app"].(map[string]any)
			data := map[string]any{}
			if warning != "" {
				data["warning"] = warning
			}
			ok(data)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func extOnlyDeps(srvURL string) app.DeployDeps {
	return app.DeployDeps{
		Dashboard: app.NewDashboard(client.New(srvURL), "ptok"),
		PartnerID: "p1", ClientID: "cid_1", StoreID: "42",
	}
}

func TestRunDevExtensionOnly_PushesOnceWithoutServerURLs(t *testing.T) {
	var devApp map[string]any
	srv := extOnlyDevServer(t, http.StatusOK, "", &devApp)
	var out, errOut bytes.Buffer
	dash := project.Dashboard{Name: "A", AppURL: "https://a.example", RedirectURL: "https://a.example/cb"}
	if err := runDevExtensionOnly(context.Background(), extOnlyDeps(srv.URL), "shoplazza.app.toml", dash, &out, &errOut, "json"); err != nil {
		t.Fatalf("runDevExtensionOnly: %v", err)
	}
	if devApp == nil {
		t.Fatal("/dev was not called")
	}
	for _, k := range []string{"dev_app_uri", "dev_redirect_uri"} {
		if _, ok := devApp[k]; ok {
			t.Errorf("/dev payload has %s: %v", k, devApp)
		}
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	data, _ := env["data"].(map[string]any)
	if data["version"] != "v9" {
		t.Errorf("stdout data = %v, want version v9", data)
	}
	for _, k := range []string{"install_url", "app_url", "redirect_url"} {
		if _, ok := data[k]; ok {
			t.Errorf("stdout has %s for an extension-only app: %v", k, data)
		}
	}
	stderr := errOut.String()
	for _, want := range []string{"[dashboard] app_url", "[dashboard] redirect_url", "pushed to the dev store", "installed there"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "Press Ctrl+C") {
		t.Errorf("extension-only dev must not stay running:\n%s", stderr)
	}
}

func TestRunDevExtensionOnly_DevFails(t *testing.T) {
	var devApp map[string]any
	srv := extOnlyDevServer(t, http.StatusInternalServerError, "", &devApp)
	var out bytes.Buffer
	err := runDevExtensionOnly(context.Background(), extOnlyDeps(srv.URL), "shoplazza.app.toml", project.Dashboard{}, &out, io.Discard, "json")
	if err == nil {
		t.Fatal("expected an error when /dev fails")
	}
	if out.Len() != 0 {
		t.Errorf("stdout must stay empty on failure, got %q", out.String())
	}
}

// A platform warning replaces the "installed there" claim: the app may not be
// set up on the dev store.
func TestRunDevExtensionOnly_WarningReplacesInstalledClaim(t *testing.T) {
	var devApp map[string]any
	srv := extOnlyDevServer(t, http.StatusOK, "post purchase not enabled", &devApp)
	var out, errOut bytes.Buffer
	if err := runDevExtensionOnly(context.Background(), extOnlyDeps(srv.URL), "shoplazza.app.toml", project.Dashboard{}, &out, &errOut, "json"); err != nil {
		t.Fatalf("runDevExtensionOnly: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if data, _ := env["data"].(map[string]any); data["warning"] != "post purchase not enabled" {
		t.Errorf("stdout data = %v, want the warning", data)
	}
	stderr := errOut.String()
	if !strings.Contains(stderr, "warning: post purchase not enabled") {
		t.Errorf("stderr missing the warning:\n%s", stderr)
	}
	if strings.Contains(stderr, "installed there") {
		t.Errorf("stderr must not claim the app is installed when the platform warned:\n%s", stderr)
	}
}
