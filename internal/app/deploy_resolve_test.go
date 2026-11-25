package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// resolveFake is one httptest server playing Dashboard, store-openapi and
// partner-openapi for the resolve-path deploy tests. It records every hit path
// and the bodies the assertions need.
type resolveFake struct {
	resolveStatus int    // 0 → 200
	resolveBody   string // raw JSON returned by extensions/resolve
	remotes       []any  // extension_versions (Diff fallback)
	generated     []any  // version/generate extensions

	mu          sync.Mutex
	hits        []string
	resolveReq  map[string]any
	themePut    map[string]any
	themeTask   map[string]any
	checkoutReq map[string]any
	functionID  string
	devBody     map[string]any
	doctreeID   string // extension id of the last dev-doctree push
}

func (f *resolveFake) hit(p string) {
	f.mu.Lock()
	f.hits = append(f.hits, p)
	f.mu.Unlock()
}

func (f *resolveFake) called(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hits {
		if h == p {
			return true
		}
	}
	return false
}

func decodeBody(r *http.Request) map[string]any {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func (f *resolveFake) server(t *testing.T) *httptest.Server {
	t.Helper()
	ok := func(w http.ResponseWriter, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
	}
	const app = "/api/cli/v2/partners/p1/apps/cid_1"
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc(app+"/extensions/resolve", func(w http.ResponseWriter, r *http.Request) {
		f.hit("resolve")
		body := decodeBody(r)
		f.mu.Lock()
		f.resolveReq = body
		f.mu.Unlock()
		if f.resolveStatus != 0 {
			w.WriteHeader(f.resolveStatus)
		}
		_, _ = w.Write([]byte(f.resolveBody))
	})
	mux.HandleFunc(app+"/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		f.hit("extension_versions")
		ok(w, map[string]any{"extensions": f.remotes})
	})
	mux.HandleFunc(app+"/version/generate", func(w http.ResponseWriter, r *http.Request) {
		f.hit("generate")
		ok(w, map[string]any{"app_version": "9.9.9", "extensions": f.generated})
	})
	mux.HandleFunc(app+"/deploy", func(w http.ResponseWriter, r *http.Request) {
		f.hit("deploy")
		ok(w, map[string]any{"version": "9.9.9"})
	})
	mux.HandleFunc(app+"/dev", func(w http.ResponseWriter, r *http.Request) {
		f.hit("dev")
		body := decodeBody(r)
		f.mu.Lock()
		f.devBody = body
		f.mu.Unlock()
		ok(w, map[string]any{"install_url": "https://install"})
	})
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": srv.URL + "/upload", "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	checkout := func(name, id string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.hit(name)
			body := decodeBody(r)
			f.mu.Lock()
			f.checkoutReq, _ = body["extension"].(map[string]any)
			f.mu.Unlock()
			if got, _ := f.checkoutReq["extension_id"].(string); got != "" {
				id = got
			}
			_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"` + id + `","id":"cv1"}}}`))
		}
	}
	mux.HandleFunc("/openapi/checkout_extensions/create", checkout("checkout_create", "co-new"))
	mux.HandleFunc("/openapi/checkout_extensions/commit", checkout("checkout_commit", ""))
	mux.HandleFunc("/openapi/2020-07/theme-extensions", func(w http.ResponseWriter, r *http.Request) {
		f.hit("theme_put")
		body := decodeBody(r)
		f.mu.Lock()
		f.themePut = body
		f.mu.Unlock()
		id, _ := body["extension_id"].(string)
		if id == "" {
			id = "th-new"
		}
		_, _ = w.Write([]byte(`{"extension_id":"` + id + `"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks", func(w http.ResponseWriter, r *http.Request) {
		body := decodeBody(r)
		f.mu.Lock()
		f.themeTask = body
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"task_id":"t1"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks/t1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"task_id":"t1","state":1,"version_id":"tv1"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/", func(w http.ResponseWriter, r *http.Request) {
		id, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/openapi/2020-07/theme-extensions/"), "/dev-doctree")
		if !ok || r.Method != http.MethodPatch {
			http.NotFound(w, r)
			return
		}
		f.hit("dev_doctree")
		f.mu.Lock()
		f.doctreeID = id
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc(ThemeConnectionPathApp, func(w http.ResponseWriter, r *http.Request) {
		f.hit("theme_connect")
		_, _ = w.Write([]byte(`{"code":"Success"}`))
	})
	function := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.hit(name)
			_ = r.ParseMultipartForm(1 << 20)
			id := r.FormValue("function_id")
			if id == "" {
				id = "fn-new"
			}
			f.mu.Lock()
			f.functionID = r.FormValue("function_id")
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"` + id + `","version":"1.0.1","version_id":"fv1"}}`))
		}
	}
	mux.HandleFunc("/openapi/2025-06/functions/create", function("function_create"))
	mux.HandleFunc("/openapi/2025-06/functions/commit", function("function_commit"))
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newResolveProject writes extensions/<dir>/shoplazza.extension.toml (+ a
// function entry) so write-back can be asserted on disk.
func newResolveProject(t *testing.T, l LocalExt) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", l.Dir)
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "name = \"" + l.Name + "\"\ntype = \"" + l.Type + "\"\n"
	if l.ExtensionID != "" {
		body = "id = \"" + l.ExtensionID + "\"\n" + body
	}
	if err := os.WriteFile(filepath.Join(dir, "shoplazza.extension.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func tomlID(t *testing.T, root, dir string) string {
	t.Helper()
	var m map[string]any
	if _, err := toml.DecodeFile(filepath.Join(root, "extensions", dir, "shoplazza.extension.toml"), &m); err != nil {
		t.Fatal(err)
	}
	id, _ := m["id"].(string)
	return id
}

func resolveDeps(t *testing.T, srv *httptest.Server, root string, l LocalExt, warn io.Writer) DeployDeps {
	t.Helper()
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	partner := client.New(srv.URL)
	partner.Headers["app-client-id"] = "cid_1"
	artifactDir := t.TempDir()
	return DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     store, Partner: partner, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", StoreID: "123", ProjectRoot: root,
		Locals: []LocalExt{l},
		Warn:   warn,
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(artifactDir, l.Dir+".bin")
			_ = os.WriteFile(p, []byte("artifact"), 0o644)
			return p, nil
		},
		ThemePollInterval: time.Millisecond,
	}
}

func resolved(typ, handle, status, id string, needsConnect, stale bool) string {
	b, _ := json.Marshal(map[string]any{"extensions": []any{map[string]any{
		"type": typ, "handle": handle, "status": status, "extension_id": id,
		"needs_connect": needsConnect, "local_id_stale": stale,
	}}})
	return string(b)
}

func genExt(id, version string) []any {
	return []any{map[string]any{"extension_id": id, "extension_version": version}}
}

func TestDeploy_ResolveIdentity(t *testing.T) {
	tests := []struct {
		name          string
		local         LocalExt
		resolveStatus int
		resolveBody   string
		remotes       []any
		generated     []any
		wantCalled    []string
		wantNotCalled []string
		wantTomlID    string
		wantWarn      string
		wantErrCode   int
	}{
		{
			name:          "checkout registered with stale local id commits to registered id",
			local:         LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-old"},
			resolveBody:   resolved("checkout", "co", "registered", "co-reg", false, true),
			generated:     genExt("co-reg", "1.0.3"),
			wantCalled:    []string{"resolve", "checkout_commit", "deploy"},
			wantNotCalled: []string{"extension_versions", "checkout_create"},
			wantTomlID:    "co-reg",
			wantWarn:      "local id co-old is stale; using the registered id co-reg",
		},
		{
			name:          "checkout new creates and writes the id back",
			local:         LocalExt{Dir: "co", Name: "co", Type: "checkout"},
			resolveBody:   resolved("checkout", "co", "new", "", false, false),
			wantCalled:    []string{"resolve", "checkout_create", "deploy"},
			wantNotCalled: []string{"extension_versions", "checkout_commit"},
			wantTomlID:    "co-new",
		},
		{
			name:          "renamed checkout: stale local id is not reused",
			local:         LocalExt{Dir: "co", Name: "co2", Type: "checkout", ExtensionID: "co-old"},
			resolveBody:   resolved("checkout", "co2", "new", "", false, true),
			generated:     genExt("co-old", "1.0.3"),
			wantCalled:    []string{"checkout_create"},
			wantNotCalled: []string{"checkout_commit"},
			wantTomlID:    "co-new",
			wantWarn:      "local id co-old is not registered under this name",
		},
		{
			name:          "function registered commits without a local id",
			local:         LocalExt{Dir: "fn", Name: "fn", Type: "function"},
			resolveBody:   resolved("function", "fn", "registered", "fn-reg", false, false),
			generated:     genExt("fn-reg", "1.0.1"),
			wantCalled:    []string{"function_commit", "deploy"},
			wantNotCalled: []string{"function_create"},
			wantTomlID:    "fn-reg",
		},
		{
			name:          "theme registered and linked updates without connecting",
			local:         LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: "th-reg"},
			resolveBody:   resolved("theme", "th", "registered", "th-reg", false, false),
			generated:     genExt("th-reg", "1.0.2"),
			wantCalled:    []string{"theme_put", "deploy"},
			wantNotCalled: []string{"theme_connect"},
			wantTomlID:    "th-reg",
		},
		{
			name:        "theme registered but not linked updates then connects",
			local:       LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: "th-reg"},
			resolveBody: resolved("theme", "th", "registered", "th-reg", true, false),
			generated:   genExt("th-reg", "1.0.2"),
			wantCalled:  []string{"theme_put", "theme_connect"},
			wantTomlID:  "th-reg",
		},
		{
			name:        "theme new creates and connects",
			local:       LocalExt{Dir: "th", Name: "th", Type: "theme"},
			resolveBody: resolved("theme", "th", "new", "", true, false),
			wantCalled:  []string{"theme_put", "theme_connect", "deploy"},
			wantTomlID:  "th-new",
		},
		{
			name:          "older Dashboard (resolve 404) falls back to extension_versions + Diff",
			local:         LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-1"},
			resolveStatus: http.StatusNotFound,
			resolveBody:   `404 page not found`,
			remotes:       []any{map[string]any{"extension_id": "co-1", "extension_name": "co", "extension_type": "checkout"}},
			generated:     genExt("co-1", "1.0.4"),
			wantCalled:    []string{"resolve", "extension_versions", "checkout_commit", "deploy"},
			wantTomlID:    "co-1",
		},
		{
			name:          "identity conflict stops before any upsert",
			local:         LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-x"},
			resolveStatus: http.StatusConflict,
			resolveBody:   `{"code":"Conflict.ExtensionIdentity","message":"co-x is registered as co-other"}`,
			wantNotCalled: []string{"extension_versions", "generate", "checkout_create", "checkout_commit", "deploy"},
			wantErrCode:   output.ExitAPI,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &resolveFake{resolveStatus: tt.resolveStatus, resolveBody: tt.resolveBody, remotes: tt.remotes, generated: tt.generated}
			srv := f.server(t)
			root := newResolveProject(t, tt.local)
			var warn bytes.Buffer
			_, ex := Deploy(context.Background(), resolveDeps(t, srv, root, tt.local, &warn))
			if tt.wantErrCode != 0 {
				if ex == nil || ex.Code != tt.wantErrCode {
					t.Fatalf("Deploy err = %v, want exit %d", ex, tt.wantErrCode)
				}
			} else if ex != nil {
				t.Fatalf("Deploy: %v", ex)
			}
			for _, p := range tt.wantCalled {
				if !f.called(p) {
					t.Errorf("%s not called; hits = %v", p, f.hits)
				}
			}
			for _, p := range tt.wantNotCalled {
				if f.called(p) {
					t.Errorf("%s called unexpectedly; hits = %v", p, f.hits)
				}
			}
			if tt.wantTomlID != "" {
				if got := tomlID(t, root, tt.local.Dir); got != tt.wantTomlID {
					t.Errorf("toml id = %q, want %q", got, tt.wantTomlID)
				}
			}
			if !strings.Contains(warn.String(), tt.wantWarn) {
				t.Errorf("warn = %q, want it to contain %q", warn.String(), tt.wantWarn)
			}
			if tt.wantWarn == "" && warn.Len() != 0 {
				t.Errorf("unexpected warning: %q", warn.String())
			}
		})
	}
}

// TestDeploy_ResolveRequestShape pins the resolve request body: numeric
// store_id, is_dev, and one {type, handle, local_id} per local extension.
func TestDeploy_ResolveRequestShape(t *testing.T) {
	l := LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-1"}
	f := &resolveFake{resolveBody: resolved("checkout", "co", "registered", "co-1", false, false), generated: genExt("co-1", "1.0.1")}
	srv := f.server(t)
	if _, ex := DevReport(context.Background(), resolveDeps(t, srv, newResolveProject(t, l), l, nil), "https://tun", "/auth", "/cb"); ex != nil {
		t.Fatalf("DevReport: %v", ex)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveReq["store_id"] != float64(123) {
		t.Errorf("store_id = %#v, want JSON number 123", f.resolveReq["store_id"])
	}
	if f.resolveReq["is_dev"] != true {
		t.Errorf("is_dev = %#v, want true", f.resolveReq["is_dev"])
	}
	exts, _ := f.resolveReq["extensions"].([]any)
	if len(exts) != 1 {
		t.Fatalf("extensions = %#v", f.resolveReq["extensions"])
	}
	want := map[string]any{"type": "checkout", "handle": "co", "local_id": "co-1"}
	got, _ := exts[0].(map[string]any)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("extensions[0].%s = %#v, want %#v", k, got[k], v)
		}
	}
}

// TestDeploy_ResolveMissingExtension: a response that omits a requested
// extension is a server error, not a silent create.
func TestDeploy_ResolveMissingExtension(t *testing.T) {
	l := LocalExt{Dir: "co", Name: "co", Type: "checkout"}
	f := &resolveFake{resolveBody: `{"extensions":[]}`}
	srv := f.server(t)
	_, ex := Deploy(context.Background(), resolveDeps(t, srv, newResolveProject(t, l), l, nil))
	if ex == nil || ex.Code != output.ExitAPI || !strings.Contains(ex.Error(), "missing from the resolve response") {
		t.Fatalf("Deploy err = %v, want API error naming the missing extension", ex)
	}
	if f.called("checkout_create") {
		t.Fatal("checkout create must not run when resolve omits the extension")
	}
}

// TestDeploy_ThemeStoreSwitch covers a theme developed on store A and continued
// on store B. version/generate reports the theme under its first private
// source id (A's) with its handle; the CLI must take the version by handle,
// never connect again, and write B's private source id back to the toml.
func TestDeploy_ThemeStoreSwitch(t *testing.T) {
	gen := []any{map[string]any{
		"extension_id": "th-a", "extension_type": "theme", "handle": "th", "extension_version": "1.0.5",
	}}
	tests := []struct {
		name       string
		local      LocalExt
		resolvedID string
		dev        bool
		wantPutID  any // extension_id in the PUT body; nil = create
		wantTomlID string
	}{
		{
			name:       "first run on store B creates a private source at the next version",
			local:      LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: "th-a"},
			resolvedID: "",
			dev:        true,
			wantPutID:  nil,
			wantTomlID: "th-new",
		},
		{
			name:       "later deploy from store B updates B's private source at the next version",
			local:      LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: "th-b"},
			resolvedID: "th-b",
			wantPutID:  "th-b",
			wantTomlID: "th-b",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &resolveFake{
				resolveBody: resolved("theme", "th", "registered", tt.resolvedID, false, false),
				generated:   gen,
			}
			srv := f.server(t)
			root := newResolveProject(t, tt.local)
			var ex *output.ExitError
			if tt.dev {
				_, ex = DevReport(context.Background(), resolveDeps(t, srv, root, tt.local, nil), "https://tun", "/auth", "/cb")
			} else {
				_, ex = Deploy(context.Background(), resolveDeps(t, srv, root, tt.local, nil))
			}
			if ex != nil {
				t.Fatalf("run: %v", ex)
			}
			if f.called("theme_connect") {
				t.Error("a theme re-created on another store must not connect again")
			}
			f.mu.Lock()
			putID, taskVersion := f.themePut["extension_id"], f.themeTask["version"]
			f.mu.Unlock()
			if putID != tt.wantPutID {
				t.Errorf("PUT extension_id = %#v, want %#v", putID, tt.wantPutID)
			}
			if taskVersion != "1.0.5" {
				t.Errorf("version-task version = %#v, want 1.0.5 (taken by handle)", taskVersion)
			}
			if got := tomlID(t, root, tt.local.Dir); got != tt.wantTomlID {
				t.Errorf("toml id = %q, want %q", got, tt.wantTomlID)
			}
		})
	}
}

// TestDevReport_ThemeDevOnly: app dev pushes a registered theme to its dev
// documents only (no version task, no PUT) and reports its existing dev
// version; a first run registers it and pushes the dev documents too.
func TestDevReport_ThemeDevOnly(t *testing.T) {
	tests := []struct {
		name        string
		resolvedID  string
		wantPut     bool
		wantDoctree string
		wantVersion string
		wantDevOnly bool
	}{
		{name: "registered: dev documents only", resolvedID: "th-1",
			wantDoctree: "th-1", wantVersion: "1.0.4", wantDevOnly: true},
		{name: "first run: register, then dev documents", resolvedID: "",
			wantPut: true, wantDoctree: "th-new", wantVersion: "1.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local := LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: tt.resolvedID}
			f := &resolveFake{
				resolveBody: resolved("theme", "th", "registered", tt.resolvedID, false, false),
				remotes: []any{map[string]any{"extension_id": "th-1", "extension_name": "th", "extension_type": "theme",
					"extension_version": "1.0.4", "extension_version_id": 77}},
			}
			srv := f.server(t)
			res, ex := DevReport(context.Background(), resolveDeps(t, srv, newResolveProject(t, local), local, nil), "https://tun", "/auth", "/cb")
			if ex != nil {
				t.Fatalf("DevReport: %v", ex)
			}
			if got := f.called("theme_put"); got != tt.wantPut {
				t.Errorf("theme PUT called = %v, want %v", got, tt.wantPut)
			}
			f.mu.Lock()
			doctree, task := f.doctreeID, f.themeTask
			exts, _ := f.devBody["app"].(map[string]any)["extensions"].([]any)
			f.mu.Unlock()
			if doctree != tt.wantDoctree {
				t.Errorf("dev-doctree pushed to %q, want %q", doctree, tt.wantDoctree)
			}
			if tt.wantDevOnly && task != nil {
				t.Errorf("a registered theme must not build a version, got version-task %v", task)
			}
			if len(res.Extensions) != 1 || res.Extensions[0].DevOnly != tt.wantDevOnly || res.Extensions[0].Version != tt.wantVersion {
				t.Fatalf("extensions = %+v", res.Extensions)
			}
			if len(exts) != 1 || exts[0].(map[string]any)["extension_version"] != tt.wantVersion {
				t.Errorf("/dev extensions = %v, want version %s", exts, tt.wantVersion)
			}
		})
	}
}

// TestDevReport_ThemeDevVersionMissing: a registered theme whose dev version
// the server does not list fails instead of reporting an empty version.
func TestDevReport_ThemeDevVersionMissing(t *testing.T) {
	local := LocalExt{Dir: "th", Name: "th", Type: "theme", ExtensionID: "th-2"}
	f := &resolveFake{
		resolveBody: resolved("theme", "th", "registered", "th-2", false, false),
		remotes:     []any{map[string]any{"extension_id": "th-1", "extension_type": "theme", "extension_version": "1.0.4"}},
	}
	srv := f.server(t)
	_, ex := DevReport(context.Background(), resolveDeps(t, srv, newResolveProject(t, local), local, nil), "https://tun", "/auth", "/cb")
	if ex == nil || ex.Code != output.ExitAPI || !strings.Contains(ex.Error(), "th-2 has no dev version") {
		t.Fatalf("DevReport err = %v, want an API error naming th-2", ex)
	}
	if f.called("dev") {
		t.Fatal("/dev must not be called with an unknown version")
	}
}

// TestDeploy_StoreSwitchNotice: when resolve reports an origin store other than
// the current one, stderr says what stays behind on the origin store.
func TestDeploy_StoreSwitchNotice(t *testing.T) {
	withOrigin := func(typ, handle, id string, origin any) string {
		b, _ := json.Marshal(map[string]any{"extensions": []any{map[string]any{
			"type": typ, "handle": handle, "status": "registered", "extension_id": id, "origin_store_id": origin,
		}}})
		return string(b)
	}
	tests := []struct {
		name     string
		local    LocalExt
		body     string
		wantWarn []string // nil = no notice
	}{
		{
			name:     "checkout first developed on another store",
			local:    LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-1"},
			body:     withOrigin("checkout", "co", "co-1", 456),
			wantWarn: []string{`checkout extension "co" was first developed on store 456`, "checkout-extension undeploy --extension-id co-1"},
		},
		{
			name:     "function first developed on another store",
			local:    LocalExt{Dir: "fn", Name: "fn", Type: "function", ExtensionID: "fn-1"},
			body:     withOrigin("function", "fn", "fn-1", "456"),
			wantWarn: []string{`function extension "fn" was first developed on store 456`},
		},
		{
			name:  "same store",
			local: LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-1"},
			body:  withOrigin("checkout", "co", "co-1", 123),
		},
		{
			name:  "origin unknown",
			local: LocalExt{Dir: "co", Name: "co", Type: "checkout", ExtensionID: "co-1"},
			body:  withOrigin("checkout", "co", "co-1", 0),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &resolveFake{resolveBody: tt.body, generated: genExt(tt.local.ExtensionID, "1.0.1")}
			srv := f.server(t)
			var warn bytes.Buffer
			if _, ex := Deploy(context.Background(), resolveDeps(t, srv, newResolveProject(t, tt.local), tt.local, &warn)); ex != nil {
				t.Fatalf("Deploy: %v", ex)
			}
			if tt.wantWarn == nil && warn.Len() != 0 {
				t.Fatalf("unexpected notice: %q", warn.String())
			}
			for _, s := range tt.wantWarn {
				if !strings.Contains(warn.String(), s) {
					t.Errorf("notice %q missing %q", warn.String(), s)
				}
			}
		})
	}
}

// TestDeploy_HandleFormat: a malformed extension name fails where the server
// resolves extensions by name, and is only a warning on an older server.
func TestDeploy_HandleFormat(t *testing.T) {
	l := LocalExt{Dir: "co", Name: "my banner", Type: "checkout"}
	tests := []struct {
		name          string
		resolveStatus int
		resolveBody   string
		wantErr       string // "" = deploy succeeds
		wantWarn      string
		wantCalled    string
	}{
		{name: "resolve rejects the name with 400", resolveStatus: http.StatusBadRequest,
			resolveBody: `{"code":"InvalidParameter","message":"handle is invalid"}`,
			wantErr:     `extensions/co: name "my banner" must match`},
		{name: "resolve accepts it but the name is still rejected",
			resolveBody: resolved("checkout", "my banner", "new", "", false, false),
			wantErr:     `extensions/co: name "my banner" must match`},
		{name: "resolve fails otherwise: the server error wins", resolveStatus: http.StatusInternalServerError,
			resolveBody: `{"code":"InternalError","message":"boom"}`, wantErr: "boom"},
		{name: "older server (404) only warns", resolveStatus: http.StatusNotFound, resolveBody: `404 page not found`,
			wantWarn: `warning: invalid extension names: extensions/co: name "my banner" must match`, wantCalled: "checkout_create"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &resolveFake{resolveStatus: tt.resolveStatus, resolveBody: tt.resolveBody}
			srv := f.server(t)
			var warn bytes.Buffer
			_, ex := Deploy(context.Background(), resolveDeps(t, srv, newResolveProject(t, l), l, &warn))
			if tt.wantErr != "" {
				if ex == nil || !strings.Contains(ex.Error(), tt.wantErr) {
					t.Fatalf("Deploy err = %v, want %q", ex, tt.wantErr)
				}
				if f.called("checkout_create") {
					t.Fatal("nothing may be created when the name is rejected")
				}
				return
			}
			if ex != nil {
				t.Fatalf("Deploy: %v", ex)
			}
			if !strings.Contains(warn.String(), tt.wantWarn) {
				t.Errorf("warnings %q lack %q", warn.String(), tt.wantWarn)
			}
			if !f.called(tt.wantCalled) {
				t.Errorf("%s was not called", tt.wantCalled)
			}
		})
	}
}
