package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestNewExtensionID(t *testing.T) {
	uuidV4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, b := newExtensionID(), newExtensionID()
	if !uuidV4.MatchString(a) || !uuidV4.MatchString(b) || a == b {
		t.Fatalf("ids = %q, %q, want two different v4 UUIDs", a, b)
	}
}

// Tests for loadCheckoutExtJSON / buildCheckoutPayload / writeBackExtensionJSONID
// and their wiring into the deploy checkout leg.

func writeExtJSON(t *testing.T, root, dir, content string) {
	t.Helper()
	d := filepath.Join(root, "extensions", dir)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "extension.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadCheckoutExtJSON_MissingFileReturnsNil(t *testing.T) {
	cfg, err := loadCheckoutExtJSON(t.TempDir(), "co")
	if err != nil || cfg != nil {
		t.Fatalf("missing file: cfg=%v err=%v, want nil/nil", cfg, err)
	}
}

func TestLoadCheckoutExtJSON_EmptyProjectRootIsNoop(t *testing.T) {
	cfg, err := loadCheckoutExtJSON("", "co")
	if err != nil || cfg != nil {
		t.Fatalf("empty projectRoot: cfg=%v err=%v, want nil/nil", cfg, err)
	}
}

func TestLoadCheckoutExtJSON_MalformedIsValidationError(t *testing.T) {
	for _, content := range []string{"{not json", "null", "[1,2]", `"str"`} {
		root := t.TempDir()
		writeExtJSON(t, root, "co", content)
		_, err := loadCheckoutExtJSON(root, "co")
		if err == nil || err.Detail.Type != output.TypeValidation {
			t.Errorf("content %q: want validation error, got %v", content, err)
		}
	}
}

func TestLoadCheckoutExtJSON_PreservesIntegerPrecision(t *testing.T) {
	root := t.TempDir()
	writeExtJSON(t, root, "co", `{"placeholder":{"ts":1755158400123456789}}`)
	cfg, err := loadCheckoutExtJSON(root, "co")
	if err != nil {
		t.Fatal(err)
	}
	got, mErr := buildCheckoutPayload(cfg, "1.0.0", "e1")
	if mErr != nil {
		t.Fatal(mErr)
	}
	if ef := got.ExtendsFields; !strings.Contains(ef, "1755158400123456789") {
		t.Errorf("large integer lost precision: %s", ef)
	}
}

func TestBuildCheckoutPayload_NilCfgIsEmpty(t *testing.T) {
	got, err := buildCheckoutPayload(nil, "1.0.0", "e1")
	if err != nil || got != (checkoutPayload{}) {
		t.Fatalf("payload = %+v, err = %v, want empty", got, err)
	}
}

func TestBuildCheckoutPayload_OverridesVersionAndID(t *testing.T) {
	cfg := map[string]any{
		"version": "9.9.9", "deleteTarget": []any{"navigate"}, "placeholder": map[string]any{},
		"templateName": "checkout", "themeName": "", "extensionId": "stale-id", "extensionDescription": "desc",
	}
	got, err := buildCheckoutPayload(cfg, "2.0.0", "real-id")
	if err != nil {
		t.Fatal(err)
	}
	var ef map[string]any
	if err := json.Unmarshal([]byte(got.ExtendsFields), &ef); err != nil {
		t.Fatalf("extends_fields is not JSON: %v", err)
	}
	if ef["version"] != "2.0.0" || ef["extensionId"] != "real-id" {
		t.Errorf("version/extensionId not overridden: %v", ef)
	}
	if dt, _ := ef["deleteTarget"].([]any); len(dt) != 1 || dt[0] != "navigate" {
		t.Errorf("deleteTarget lost: %v", ef["deleteTarget"])
	}
	if got.TemplateName != "checkout" || got.ThemeName != "" || got.Description != "desc" {
		t.Errorf("promoted fields wrong: %+v", got)
	}
	// cfg itself must stay pristine (it is reused for the file write-back).
	if cfg["version"] != "9.9.9" || cfg["extensionId"] != "stale-id" {
		t.Errorf("caller's cfg was mutated: %v", cfg)
	}
}

func TestWriteBackExtensionJSONID(t *testing.T) {
	root := t.TempDir()
	writeExtJSON(t, root, "co", `{"version":"1.0","deleteTarget":["navigate"],"extensionId":""}`)
	cfg, _ := loadCheckoutExtJSON(root, "co")
	if err := writeBackExtensionJSONID(root, "co", "new-id", cfg); err != nil {
		t.Fatal(err)
	}
	got, _ := loadCheckoutExtJSON(root, "co")
	if got["extensionId"] != "new-id" || got["version"] != "1.0" {
		t.Fatalf("write-back result: %v", got)
	}
}

// checkoutFlow mocks an app flow with no direct store write: any call to the
// store's create / commit endpoints fails the test.
type checkoutFlow struct {
	remotes  []any             // registered extensions
	versions map[string]string // generated versions
	status   int               // of /deploy and /dev; 0 means 200
	message  string

	mu       sync.Mutex
	genQuery map[string][]string
	path     string
	exts     []Extension
	raw      []map[string]any
}

func (f *checkoutFlow) serve(t *testing.T) *httptest.Server {
	t.Helper()
	const base = "/api/cli/v2/partners/p1/apps/cid_1"
	reply := func(w http.ResponseWriter, data map[string]any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
	}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc(base+"/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"extensions": append([]any{}, f.remotes...)})
	})
	mux.HandleFunc(base+"/version/generate", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.genQuery = r.URL.Query()
		f.mu.Unlock()
		exts := []any{}
		for id, v := range f.versions {
			exts = append(exts, map[string]any{"extension_id": id, "extension_version": v})
		}
		reply(w, map[string]any{"app_version": "v-gen-1", "extensions": exts})
	})
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": srv.URL + "/upload", "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, p := range []string{"create", "commit", "deploy"} {
		mux.HandleFunc("/openapi/checkout_extensions/"+p, func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected direct store write: %s", r.URL.Path)
		})
	}
	final := func(w http.ResponseWriter, r *http.Request) {
		if f.status != 0 {
			w.WriteHeader(f.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "INVALID_PARAMETER", "message": f.message})
			return
		}
		b, _ := io.ReadAll(r.Body)
		var typed struct {
			App struct {
				Extensions []Extension `json:"extensions"`
			} `json:"app"`
		}
		var raw struct {
			App struct {
				Extensions []map[string]any `json:"extensions"`
			} `json:"app"`
		}
		if err := errors.Join(json.Unmarshal(b, &typed), json.Unmarshal(b, &raw)); err != nil {
			t.Errorf("decode %s: %v", r.URL.Path, err)
		}
		f.mu.Lock()
		f.path, f.exts, f.raw = r.URL.Path, typed.App.Extensions, raw.App.Extensions
		f.mu.Unlock()
		reply(w, map[string]any{"version": "v-gen-1"})
	}
	mux.HandleFunc(base+"/deploy", final)
	mux.HandleFunc(base+"/dev", final)
	return srv
}

// writeCheckoutExt writes a checkout extension; id "" leaves the toml without one.
func writeCheckoutExt(t *testing.T, root, dir, id, extJSON string) LocalExt {
	t.Helper()
	writeExtJSON(t, root, dir, extJSON)
	cfg := "name = \"" + dir + "\"\ntype = \"checkout\"\nversion = \"1.0.0\"\n"
	if id != "" {
		cfg = "id = \"" + id + "\"\n" + cfg
	}
	if err := os.WriteFile(filepath.Join(root, "extensions", dir, "shoplazza.extension.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return LocalExt{Dir: dir, Name: dir, Type: "checkout", Version: "1.0.0", ExtensionID: id}
}

func tomlID(t *testing.T, root, dir string) string {
	t.Helper()
	var et struct {
		ID string `toml:"id"`
	}
	if _, err := toml.DecodeFile(filepath.Join(root, "extensions", dir, "shoplazza.extension.toml"), &et); err != nil {
		t.Fatal(err)
	}
	return et.ID
}

func checkoutDeployDeps(srv *httptest.Server, root string) DeployDeps {
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	return DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"), Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root,
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(root, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
}

func remoteCheckout(id, name string) map[string]any {
	return map[string]any{"extension_id": id, "extension_name": name, "extension_type": "checkout"}
}

// Which id and version dev and deploy report for a checkout extension.
func TestCheckout_IDAndVersion(t *testing.T) {
	tests := []struct {
		name        string
		localID     string
		remotes     []any
		versions    map[string]string
		wantID      string // "" means a new UUID
		wantVersion string // on deploy; dev never has one
		wantWarn    string // "" means no warning
	}{
		{name: "new extension", wantVersion: "1.0.0"},
		{name: "registered id", localID: "co1", remotes: []any{remoteCheckout("co1", "co")},
			versions: map[string]string{"co1": "2.0.0"}, wantID: "co1", wantVersion: "2.0.0"},
		{name: "no local id pairs by name", remotes: []any{remoteCheckout("co1", "co")},
			versions: map[string]string{"co1": "2.0.0"}, wantID: "co1", wantVersion: "2.0.0"},
		{name: "previewed only keeps its id", localID: "pre", versions: map[string]string{"pre": "1.0.0"},
			wantID: "pre", wantVersion: "1.0.0"},
		{name: "previewed only is not paired with another extension", localID: "pre", remotes: []any{remoteCheckout("other", "renamed")},
			versions: map[string]string{"pre": "1.0.0", "other": "3.0.0"}, wantID: "pre", wantVersion: "1.0.0"},
		{name: "own id gives way to the registered extension of the same name", localID: "pre", remotes: []any{remoteCheckout("co1", "co")},
			versions: map[string]string{"pre": "1.0.0", "co1": "2.0.0"}, wantID: "co1", wantVersion: "2.0.0",
			wantWarn: `this app already has an extension named "co" (co1); using it instead of pre`},
		{name: "id of another app is replaced", localID: "foreign", wantVersion: "1.0.0",
			wantWarn: "extension foreign is not available to this app"},
	}
	for _, tt := range tests {
		for _, isDev := range []bool{false, true} {
			t.Run(tt.name+map[bool]string{false: "/deploy", true: "/dev"}[isDev], func(t *testing.T) {
				f := &checkoutFlow{remotes: tt.remotes, versions: tt.versions}
				srv := f.serve(t)
				root := t.TempDir()
				local := writeCheckoutExt(t, root, "co", tt.localID, `{"version":"1.0","deleteTarget":["navigate"],"templateName":"checkout"}`)
				deps := checkoutDeployDeps(srv, root)
				deps.Locals = []LocalExt{local}
				var warn bytes.Buffer
				deps.Warn = &warn

				var ex *output.ExitError
				var res any
				wantVersion, fieldsVersion := tt.wantVersion, tt.wantVersion
				if isDev {
					wantVersion, fieldsVersion = "", "0.0.0"
					res, ex = DevExtensionOnly(context.Background(), deps)
				} else {
					res, ex = Deploy(context.Background(), deps)
				}
				if ex != nil {
					t.Fatal(ex)
				}
				if b, _ := json.Marshal(res); !strings.Contains(string(b), `"extension_id"`) || strings.Contains(string(b), `"version_id"`) {
					t.Errorf("result = %s, want the extension without version_id", b)
				}
				if got := strings.Join(f.genQuery["checkout_ids"], ","); got != tt.localID {
					t.Errorf("checkout_ids = %q, want %q", got, tt.localID)
				}
				if len(f.exts) != 1 {
					t.Fatalf("reported extensions = %+v", f.exts)
				}
				e := f.exts[0]
				if tt.wantID != "" && e.ExtensionID != tt.wantID {
					t.Errorf("id = %q, want %q", e.ExtensionID, tt.wantID)
				}
				if tt.wantID == "" && (len(e.ExtensionID) != 36 || e.ExtensionID == tt.localID) {
					t.Errorf("id = %q, want a new UUID", e.ExtensionID)
				}
				if e.ExtensionVersion != wantVersion || e.ExtensionVersionID != "" {
					t.Errorf("version = %q (id %q), want %q without a version id", e.ExtensionVersion, e.ExtensionVersionID, wantVersion)
				}
				var ef map[string]any
				if err := json.Unmarshal([]byte(e.ExtendsFields), &ef); err != nil {
					t.Fatalf("extends_fields %q: %v", e.ExtendsFields, err)
				}
				if ef["version"] != fieldsVersion || ef["extensionId"] != e.ExtensionID || e.TemplateName != "checkout" ||
					e.ResourceURL != "https://read.example/chick-extension/co.js" {
					t.Errorf("content = %+v", e)
				}
				if got := warn.String(); !strings.Contains(got, tt.wantWarn) || (tt.wantWarn == "") != (got == "") {
					t.Errorf("warning = %q", warn.String())
				}
				if got := tomlID(t, root, "co"); got != e.ExtensionID {
					t.Errorf("toml id = %q, want the reported %q", got, e.ExtensionID)
				}
				// Only a deployed version gives `checkout push` something to commit onto.
				cfg, _ := loadCheckoutExtJSON(root, "co")
				if got := strField(cfg, "extensionId"); (got == e.ExtensionID) == isDev {
					t.Errorf("extension.json id = %q, isDev = %v", got, isDev)
				}
			})
		}
	}
}

// A rejected deploy keeps the new id in the toml, so the retry reports the same one.
func TestDeploy_CheckoutRetryKeepsID(t *testing.T) {
	f := &checkoutFlow{status: http.StatusBadRequest, message: "boom"}
	srv := f.serve(t)
	root := t.TempDir()
	deps := checkoutDeployDeps(srv, root)
	deps.Locals = []LocalExt{writeCheckoutExt(t, root, "co", "", "{}")}
	if _, ex := Deploy(context.Background(), deps); ex == nil {
		t.Fatal("want the platform's error")
	}
	id := tomlID(t, root, "co")
	if id == "" {
		t.Fatal("toml has no id after a failed deploy")
	}
	if cfg, _ := loadCheckoutExtJSON(root, "co"); strField(cfg, "extensionId") != "" {
		t.Fatalf("extension.json got an id without any version: %v", cfg)
	}
	f.status, f.versions = 0, map[string]string{id: "1.0.0"}
	deps.Locals[0].ExtensionID = id
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatal(ex)
	}
	if f.exts[0].ExtensionID != id {
		t.Fatalf("retry id = %q, want %q", f.exts[0].ExtensionID, id)
	}
}

// A malformed extension.json must fail BEFORE the build/upload legs run.
func TestDeploy_CheckoutMalformedExtJSONFailsBeforeBuild(t *testing.T) {
	srv := (&checkoutFlow{}).serve(t)
	root := t.TempDir()
	writeExtJSON(t, root, "co", "null")

	built := false
	deps := checkoutDeployDeps(srv, root)
	deps.BuildArtifact = func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
		built = true
		return "", output.ErrInternal("must not be called")
	}
	_, ex := Deploy(context.Background(), deps)
	if ex == nil || ex.Detail.Type != output.TypeValidation {
		t.Fatalf("want validation error, got %v", ex)
	}
	if built {
		t.Error("BuildArtifact ran before extension.json validation")
	}
}
