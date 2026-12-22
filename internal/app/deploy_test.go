package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// captureDeployPayloadExt captures the first extension from the /deploy request
// body's extensions array. The deploy body is enveloped as {"app": {...}}.
func captureDeployPayloadExt(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("captureDeployPayloadExt: unmarshal envelope: %v", err)
	}
	app, _ := env["app"].(map[string]any)
	if app == nil {
		t.Fatalf("captureDeployPayloadExt: no 'app' key in body %s", body)
	}
	exts, _ := app["extensions"].([]any)
	if len(exts) == 0 {
		t.Fatalf("captureDeployPayloadExt: no extensions in deploy body")
	}
	ext, _ := exts[0].(map[string]any)
	if ext == nil {
		t.Fatalf("captureDeployPayloadExt: extensions[0] is not a map")
	}
	return ext
}

func TestDeploy_CheckoutHappyPath(t *testing.T) {
	mux := http.NewServeMux()
	// Dashboard: no existing remote extensions -> local is new (create).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	// OSS sign
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// GenerateVersion -> app_version "v-gen-1", no per-extension versions (local is an add -> create at 1.0.0).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	// checkout create
	var createBody []byte
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		createBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"e1","id":"v1"}}}`))
	})
	// Dashboard deploy: capture body to assert extension_version + extension_version_id.
	var mu sync.Mutex
	var deployBody []byte
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		deployBody = b
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	dir := t.TempDir()
	d := NewDashboard(client.New(srv.URL), "ptok")
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: d, Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}
	// Deploy returns the generated app_version (v1 parity), not the deploy response.
	if res.Version != "v-gen-1" {
		t.Fatalf("version = %q, want v-gen-1", res.Version)
	}
	if len(res.Extensions) != 1 || res.Extensions[0].ExtensionID != "e1" || res.Extensions[0].VersionID != "v1" {
		t.Fatalf("extensions = %+v", res.Extensions)
	}
	// An add (no extension_id) uses version "1.0.0" on the checkout create body.
	var createEnv map[string]any
	if err := json.Unmarshal(createBody, &createEnv); err != nil {
		t.Fatalf("unmarshal create body: %v", err)
	}
	createExt, _ := createEnv["extension"].(map[string]any)
	if createExt == nil || createExt["version"] != "1.0.0" {
		t.Fatalf("checkout create version = %v, want 1.0.0; body = %s", createExt, createBody)
	}
	// Verify the deploy payload: app.version == generated app_version, and each
	// extension carries extension_version + extension_version_id (v1 parity).
	mu.Lock()
	b := deployBody
	mu.Unlock()
	var depEnv map[string]any
	if err := json.Unmarshal(b, &depEnv); err != nil {
		t.Fatalf("unmarshal deploy body: %v", err)
	}
	depApp, _ := depEnv["app"].(map[string]any)
	if depApp == nil || depApp["version"] != "v-gen-1" {
		t.Fatalf("deploy payload app.version = %v, want v-gen-1", depApp["version"])
	}
	ext := captureDeployPayloadExt(t, b)
	if ext["extension_version"] == "" || ext["extension_version"] == nil {
		t.Fatalf("deploy payload extension_version is empty; ext = %v", ext)
	}
	if ext["extension_version_id"] == "" || ext["extension_version_id"] == nil {
		t.Fatalf("deploy payload extension_version_id is empty; ext = %v", ext)
	}
}

// TestDeploy_FunctionLeg_InputQueryInPayload proves a function extension's
// declared [[metafields_query]] is validated, serialized, and carried into the
// deploy payload as input_query.
func TestDeploy_FunctionLeg_InputQueryInPayload(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	var mu sync.Mutex
	generated := 0
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		generated++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	mux.HandleFunc("/openapi/2025-06/functions/create", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"fn1","version":"1.0.0","version_id":"fv1"}}`))
	})
	var deployBody []byte
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		deployBody = b
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	// Real project layout so functionEntryPath finds src/index.js.
	root := t.TempDir()
	entryDir := filepath.Join(root, "extensions", "fn", "src")
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entryDir, "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
		t.Fatal(err)
	}

	partner := client.New(srv.URL)
	partner.Headers["app-client-id"] = "cid_1"
	partner.SetBearerToken("apptok")

	d := NewDashboard(client.New(srv.URL), "ptok")
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: d, Store: store, Partner: partner, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root,
		Locals: []LocalExt{{
			Dir: "fn", Name: "fn", Type: "function", Version: "1.0.0",
			MetafieldsQuery: []MetafieldsQueryItem{
				{Resource: "product", Namespace: "custom-option", Key: "adjust-price"},
			},
		}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(root, "fn.wasm")
			_ = os.WriteFile(p, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
			return p, nil
		},
	}
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}

	mu.Lock()
	b := deployBody
	mu.Unlock()
	ext := captureDeployPayloadExt(t, b)
	want := `{"metafields_query":[{"resource":"product","namespace":"custom-option","key":"adjust-price"}]}`
	if ext["input_query"] != want {
		t.Errorf("deploy payload input_query = %v, want %q", ext["input_query"], want)
	}

	// An over-long declaration on any function stops the deploy before its first request.
	long := deps.Locals[0]
	long.Dir, long.Name = "fn2", "fn2"
	long.MetafieldsQuery = []MetafieldsQueryItem{{Resource: "product", Namespace: strings.Repeat("n", 1000), Key: strings.Repeat("k", 1000)}}
	deps.Locals = append(deps.Locals, long)
	mu.Lock()
	before := generated
	mu.Unlock()
	_, ex := Deploy(context.Background(), deps)
	if ex == nil || ex.Code != output.ExitValidation || !strings.Contains(ex.Error(), "max 2048") {
		t.Fatalf("Deploy with an over-long input_query = %v, want a validation error naming the 2048 limit", ex)
	}
	mu.Lock()
	defer mu.Unlock()
	if generated != before {
		t.Errorf("deploy sent requests before rejecting the over-long input_query")
	}
}

// TestDeploy_FirstCreateWritesBackIDToExtensionToml: after a
// create-path upsert returns the new extension_id, deploy must persist it into
// extensions/<dir>/shoplazza.extension.toml (v1 deploy.js:156 / dev.js:154 did),
// so the next dev/deploy matches by id instead of falling back to name matching
// or re-creating the extension.
func TestDeploy_FirstCreateWritesBackIDToExtensionToml(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"e-new-77","id":"v1"}}}`))
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	// Real project layout: <root>/extensions/co/shoplazza.extension.toml without
	// an id yet (first deploy), plus an unrelated key that must survive.
	root := t.TempDir()
	extDir := filepath.Join(root, "extensions", "co")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(extDir, "shoplazza.extension.toml")
	if err := os.WriteFile(tomlPath,
		[]byte("name = \"co\"\ntype = \"checkout\"\nversion = \"1.0.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := NewDashboard(client.New(srv.URL), "ptok")
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	deps := DeployDeps{
		Dashboard: d, Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root,
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(t.TempDir(), "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}

	var et struct {
		ID      string `toml:"id"`
		Name    string `toml:"name"`
		Type    string `toml:"type"`
		Version string `toml:"version"`
	}
	if _, err := toml.DecodeFile(tomlPath, &et); err != nil {
		t.Fatalf("re-read extension toml: %v", err)
	}
	if et.ID != "e-new-77" {
		t.Fatalf("extension toml id = %q, want server-issued e-new-77 (writeback)", et.ID)
	}
	if et.Name != "co" || et.Type != "checkout" || et.Version != "1.0.0" {
		t.Fatalf("other toml keys must be preserved, got %+v", et)
	}
}

// TestDeploy_CheckoutIdMatchUpdate proves the id-match update path:
// a local toml id "ext1" matches a remote extension_id "ext1" via Diff's Pass 1,
// the per-extension version comes from generateVersion's newExtensionVersions
// ("2.0.0"), the checkout COMMIT (not create) endpoint is hit with that version,
// and the app-level version is the generated app_version ("v-gen-1").
func TestDeploy_CheckoutIdMatchUpdate(t *testing.T) {
	mux := http.NewServeMux()
	// Remote has an existing checkout with extension_id "ext1".
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{
			map[string]any{"extension_id": "ext1", "extension_name": "co", "extension_type": "checkout"},
		}}})
	})
	// GenerateVersion: app_version "v-gen-1" and per-extension version "2.0.0" for ext1.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
			"app_version": "v-gen-1",
			"extensions":  []any{map[string]any{"extension_id": "ext1", "extension_version": "2.0.0"}},
		}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// create MUST NOT be hit on the id-match update path.
	var createHit bool
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		createHit = true
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"e1","id":"v1"}}}`))
	})
	// commit IS the expected path; capture its body.
	var mu sync.Mutex
	var commitBody []byte
	var commitHit bool
	mux.HandleFunc("/openapi/checkout_extensions/commit", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		commitBody = b
		commitHit = true
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"ext1","id":"vid2"}}}`))
	})
	var deployBody []byte
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		deployBody = b
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "ignored", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	dir := t.TempDir()
	d := NewDashboard(client.New(srv.URL), "ptok")
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: d, Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		// Local toml id "ext1" -> Diff Pass-1 id-match against the remote.
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0", ExtensionID: "ext1"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}
	mu.Lock()
	defer mu.Unlock()
	if createHit {
		t.Fatal("id-match update must NOT hit the checkout create endpoint")
	}
	if !commitHit {
		t.Fatal("id-match update must hit the checkout commit endpoint")
	}
	// Commit body: extension_id "ext1" and the GENERATED version "2.0.0".
	var commitEnv map[string]any
	if err := json.Unmarshal(commitBody, &commitEnv); err != nil {
		t.Fatalf("unmarshal commit body: %v", err)
	}
	cext, _ := commitEnv["extension"].(map[string]any)
	if cext == nil {
		t.Fatalf("commit body has no extension: %s", commitBody)
	}
	if cext["extension_id"] != "ext1" {
		t.Fatalf("commit extension_id = %v, want ext1", cext["extension_id"])
	}
	if cext["version"] != "2.0.0" {
		t.Fatalf("commit version = %v, want 2.0.0 (from generateVersion newExtensionVersions)", cext["version"])
	}
	// app_id binds a plain checkout extension to the app so it can be committed from another dev store.
	if cext["app_id"] != "cid_1" {
		t.Fatalf("commit app_id = %v, want cid_1", cext["app_id"])
	}
	// DeployResult.Version is the generated app_version, not the deploy response.
	if res.Version != "v-gen-1" {
		t.Fatalf("DeployResult.Version = %q, want v-gen-1", res.Version)
	}
	if len(res.Extensions) != 1 || res.Extensions[0].ExtensionID != "ext1" || res.Extensions[0].Version != "2.0.0" {
		t.Fatalf("extensions = %+v", res.Extensions)
	}
	// Deploy payload: app.version == generated app_version; extension carries the generated version.
	var depEnv map[string]any
	if err := json.Unmarshal(deployBody, &depEnv); err != nil {
		t.Fatalf("unmarshal deploy body: %v", err)
	}
	depApp, _ := depEnv["app"].(map[string]any)
	if depApp == nil || depApp["version"] != "v-gen-1" {
		t.Fatalf("deploy payload app.version = %v, want v-gen-1", depApp["version"])
	}
	ext := captureDeployPayloadExt(t, deployBody)
	if ext["extension_version"] != "2.0.0" {
		t.Fatalf("deploy payload extension_version = %v, want 2.0.0", ext["extension_version"])
	}
}

// TestDeploy_NoExtensions_DeploysAppVersion: a deploy with no local extensions
// is valid (v1 parity) — it still generates and deploys a new app version with
// an empty extensions list, rather than erroring.
func TestDeploy_NoExtensions_DeploysAppVersion(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "0.0.1", "extensions": []any{}}})
	})
	var mu sync.Mutex
	var deployBody []byte
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		deployBody = b
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "0.0.1"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"), Store: client.New(srv.URL), HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		Locals:        nil,
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) { return "", nil },
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("deploy with no extensions should succeed (v1 parity): %v", ex)
	}
	if res.Version != "0.0.1" {
		t.Fatalf("app version = %q, want 0.0.1", res.Version)
	}
	if len(res.Extensions) != 0 {
		t.Fatalf("expected no deployed extensions, got %d", len(res.Extensions))
	}
	// The /deploy payload carries an empty (non-null) extensions array.
	mu.Lock()
	body := deployBody
	mu.Unlock()
	var env map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("unmarshal deploy body: %v", err)
	}
	appPayload, _ := env["app"].(map[string]any)
	if appPayload == nil {
		t.Fatalf("no 'app' in deploy body: %s", body)
	}
	if exts, ok := appPayload["extensions"].([]any); !ok || len(exts) != 0 {
		t.Fatalf("deploy extensions should be an empty array, got %v", appPayload["extensions"])
	}
	if appPayload["version"] != "0.0.1" {
		t.Fatalf("deploy app version = %v, want 0.0.1", appPayload["version"])
	}
}

// TestDevReport_NoExtensions_RunsAnyway: dev with no local extensions is valid
// (v1 parity) — it still reports a dev session (the tunnel/OAuth install flow)
// with an empty extensions list, rather than erroring.
func TestDevReport_NoExtensions_RunsAnyway(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "0.0.1", "extensions": []any{}}})
	})
	var mu sync.Mutex
	var devBody []byte
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/dev", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		devBody = b
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"install_url": "https://store/install"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"), Store: client.New(srv.URL), HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		Locals:        nil,
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) { return "", nil },
	}
	res, ex := DevReport(context.Background(), deps, "https://pub", "/auth", "/auth/callback")
	if ex != nil {
		t.Fatalf("dev with no extensions should succeed (v1 parity): %v", ex)
	}
	if res.Version != "0.0.1" {
		t.Fatalf("app version = %q, want 0.0.1", res.Version)
	}
	if len(res.Extensions) != 0 {
		t.Fatalf("expected no extensions, got %d", len(res.Extensions))
	}
	if res.InstallURL != "https://store/install" || res.AppURL != "https://pub/auth" || res.RedirectURL != "https://pub/auth/callback" {
		t.Fatalf("dev URIs = install %q app %q redirect %q", res.InstallURL, res.AppURL, res.RedirectURL)
	}
	// The /dev payload carries an empty (non-null) extensions array.
	mu.Lock()
	body := devBody
	mu.Unlock()
	var env map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("unmarshal dev body: %v", err)
	}
	appPayload, _ := env["app"].(map[string]any)
	if exts, ok := appPayload["extensions"].([]any); !ok || len(exts) != 0 {
		t.Fatalf("dev extensions should be an empty array, got %v", appPayload["extensions"])
	}
}

func TestDeploy_ThemeLeg(t *testing.T) {
	var ossURL string
	var deployCalled bool
	// Combined Dashboard + Store(OSS sign/upload + 2020-07 theme) server.
	mux := http.NewServeMux()
	// Dashboard: no existing remote extensions -> local theme is an "add" (create path).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	// OSS sign (path is type-independent; up.Upload reuses the checkout_extensions sign endpoint).
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// GenerateVersion -> app_version "v-gen-1" (theme is an add -> create at 1.0.0).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	// 2020-07 theme endpoints: PUT theme-extensions -> {extension_id}, POST version-tasks -> {task_id},
	// GET version-tasks/{id} -> {state:1, version_id}.
	mux.HandleFunc("/openapi/2020-07/theme-extensions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"extension_id":"th1"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_id":"t1"}`))
	})
	// The task finishes on the 11th poll: past the old 10-poll budget, so this
	// also guards that an unset ThemePollMaxRetry means ThemeVersionTaskMaxPolls.
	var taskPolls int
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks/t1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		taskPolls++
		if taskPolls < 11 {
			_, _ = w.Write([]byte(`{"task_id":"t1","state":0}`))
			return
		}
		_, _ = w.Write([]byte(`{"task_id":"t1","state":1,"version_id":"tv1"}`))
	})
	// Dashboard deploy.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		deployCalled = true
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	// Separate partner server for the 2025-06 connection (create path links the theme).
	var mu sync.Mutex
	var connBody map[string]any
	partnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		connBody = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"Success"}`))
	}))
	defer partnerSrv.Close()

	dir := t.TempDir()
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     store, Partner: client.New(partnerSrv.URL),
		HTTPClient: srv.Client(),
		PartnerID:  "p1", ClientID: "cid_1",
		Locals: []LocalExt{{Dir: "th", Name: "th", Type: "theme", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "th.zip")
			_ = os.WriteFile(p, []byte("zipbytes"), 0o644)
			return p, nil
		},
		ThemePollInterval: time.Millisecond,
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}
	if !deployCalled {
		t.Fatal("Dashboard ExtensionDeploy was not called")
	}
	if len(res.Extensions) != 1 {
		t.Fatalf("extensions = %+v", res.Extensions)
	}
	e := res.Extensions[0]
	if e.Type != "theme" || e.ExtensionID != "th1" || e.VersionID != "tv1" {
		t.Fatalf("theme ext = %+v, want {theme, th1, tv1}", e)
	}
	if e.ResourceURL == "" {
		t.Fatalf("theme ext resource_url empty: %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if connBody == nil || connBody["extension_id"] != "th1" {
		t.Fatalf("partner connection not called for the theme (create path); body = %v", connBody)
	}
}

// TestDeploy_ThemeLeg_UpdatePathDoesNotConnect is the mirror of TestDeploy_ThemeLeg
// for the UPDATE path: a remote extension with extension_id "th1" matches the local
// theme's ExtensionID "th1" via Diff Pass-1, and GenerateVersion returns a non-empty
// per-extension version "2.0.0" for "th1". This makes upsertTheme's update=true, so
// ConnectTheme must NOT be called. Regression guard for the extraction of
// RegisterThemeExtension (connect only on create path).
func TestDeploy_ThemeLeg_UpdatePathDoesNotConnect(t *testing.T) {
	var ossURL string
	var deployCalled bool
	mux := http.NewServeMux()
	// Dashboard: existing remote theme with extension_id "th1" -> Diff Pass-1 id-match -> UPDATE path.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{
			map[string]any{"extension_id": "th1", "extension_name": "th", "extension_type": "theme"},
		}}})
	})
	// OSS sign (path is type-independent; up.Upload reuses the checkout_extensions sign endpoint).
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// GenerateVersion: app_version "v-gen-2" and per-extension version "2.0.0" for th1.
	// A non-empty extension_version for the matched id makes upsertTheme's update=true.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
			"app_version": "v-gen-2",
			"extensions":  []any{map[string]any{"extension_id": "th1", "extension_version": "2.0.0"}},
		}})
	})
	// 2020-07 theme endpoints: PUT returns the existing extension_id "th1",
	// POST version-tasks -> {task_id}, GET version-tasks/{id} -> {state:1, version_id}.
	mux.HandleFunc("/openapi/2020-07/theme-extensions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"extension_id":"th1"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_id":"t2"}`))
	})
	mux.HandleFunc("/openapi/2020-07/theme-extensions/version-tasks/t2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_id":"t2","state":1,"version_id":"tv2"}`))
	})
	// Dashboard deploy.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		deployCalled = true
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "2.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	// Separate partner server that records whether the connection endpoint was hit.
	// Still wire it with the correct URL so that any regression calling ConnectTheme
	// is caught by connectHit=true (not a nil deref or network error).
	var mu sync.Mutex
	var connectHit bool
	partnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		connectHit = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"Success"}`))
	}))
	defer partnerSrv.Close()

	dir := t.TempDir()
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     store, Partner: client.New(partnerSrv.URL),
		HTTPClient: srv.Client(),
		PartnerID:  "p1", ClientID: "cid_1",
		// Local theme ExtensionID "th1" matches the remote -> Diff Pass-1 id-match -> update path.
		// ExtensionVersion is set (non-empty) so that upsertTheme's update gate triggers.
		Locals: []LocalExt{{Dir: "th", Name: "th", Type: "theme", Version: "1.0.0", ExtensionID: "th1"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "th.zip")
			_ = os.WriteFile(p, []byte("zipbytes"), 0o644)
			return p, nil
		},
		ThemePollInterval: time.Millisecond,
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}
	if !deployCalled {
		t.Fatal("Dashboard ExtensionDeploy was not called")
	}
	// Positive assertions that the UPDATE path actually fired (not create):
	// the generated version "2.0.0" (not "1.0.0") proves extID was non-empty and
	// newVers was consulted — the exact condition that makes upsertTheme's update=true.
	if len(res.Extensions) != 1 {
		t.Fatalf("extensions = %+v", res.Extensions)
	}
	e := res.Extensions[0]
	if e.Type != "theme" || e.ExtensionID != "th1" || e.VersionID != "tv2" {
		t.Fatalf("theme ext = %+v, want {theme, th1, tv2}", e)
	}
	if e.Version != "2.0.0" {
		t.Fatalf("theme ext version = %q, want 2.0.0 (create path yields 1.0.0 — wrong path taken)", e.Version)
	}
	if res.Version != "v-gen-2" {
		t.Fatalf("DeployResult.Version = %q, want v-gen-2", res.Version)
	}
	// Key regression guard: the connection endpoint must NOT be called on update.
	mu.Lock()
	defer mu.Unlock()
	if connectHit {
		t.Fatal("deploy theme UPDATE path must NOT hit the connection endpoint")
	}
}

func TestDeploy_FunctionLeg(t *testing.T) {
	// ProjectRoot with extensions/<dir>/src/index.js (known content).
	root := t.TempDir()
	jsContent := "export default function(input){ return input; }\n"
	srcDir := filepath.Join(root, "extensions", "fn", "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte(jsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	var ossSignCalled, deployCalled bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	// GenerateVersion -> app_version "v-gen-1" (function is an add -> create at 1.0.0).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	// The function leg OSS-uploads the wasm too (v1 parity: buildFunction's wasm
	// is OSS-uploaded and its URL sent as resource_url in the deploy body).
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		ossSignCalled = true
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		deployCalled = true
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	// Partner server: functions/create -> SUCCESS; capture source_code sent.
	var gotSourceCode string
	partnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/openapi/2025-06/functions/create") {
			t.Errorf("path = %q, want .../functions/create", r.URL.Path)
		}
		fields, _ := parseFunctionForm(t, r)
		gotSourceCode = fields["source_code"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"fn1","version":"1.0.0","version_id":"fv1"}}`))
	}))
	defer partnerSrv.Close()

	// Inject BuildArtifact returning a temp .wasm (no real javy).
	wasmDir := t.TempDir()
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     store, Partner: newFunctionPartner(t, partnerSrv.URL),
		HTTPClient: srv.Client(),
		PartnerID:  "p1", ClientID: "cid_1",
		ProjectRoot: root,
		Locals:      []LocalExt{{Dir: "fn", Name: "fn", Type: "function", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(wasmDir, "fn.wasm")
			_ = os.WriteFile(p, []byte("\x00asm\x01\x00\x00\x00WASM"), 0o644)
			return p, nil
		},
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}
	if !ossSignCalled {
		t.Fatal("function leg must OSS-upload the wasm (v1 parity: resource_url in the deploy body)")
	}
	if !deployCalled {
		t.Fatal("Dashboard ExtensionDeploy was not called")
	}
	if len(res.Extensions) != 1 {
		t.Fatalf("extensions = %+v", res.Extensions)
	}
	e := res.Extensions[0]
	if e.Type != "function" || e.ExtensionID != "fn1" || e.VersionID != "fv1" {
		t.Fatalf("function ext = %+v, want {function, fn1, fv1}", e)
	}
	if e.ResourceURL != "https://read.example/chick-extension/fn.wasm" {
		t.Fatalf("function ext must carry the OSS resource_url (v1 parity); got %q", e.ResourceURL)
	}
	if gotSourceCode != jsContent {
		t.Fatalf("source_code = %q, want index.js content %q", gotSourceCode, jsContent)
	}
}

// TestDeploy_CheckoutStaleIdNoRemote_Creates verifies the checkout commit-gate:
// when a local extension has a stale toml ExtensionID but GenerateVersion returns
// no matching version for it (newVers[extID]=="") AND there is no remote match,
// the CREATE endpoint is hit (not commit) with version "1.0.0".
func TestDeploy_CheckoutStaleIdNoRemote_Creates(t *testing.T) {
	mux := http.NewServeMux()
	// Remote: no extensions at all (the stale id finds no match in Diff).
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	// GenerateVersion: no per-extension entries — newVers["ext_stale"] will be "".
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
			"app_version": "v-gen-stale",
			"extensions":  []any{},
		}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// create IS the expected path; capture its body and mark as hit.
	var mu sync.Mutex
	var createBody []byte
	var createHit bool
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		createBody = b
		createHit = true
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"e_new","id":"v_new"}}}`))
	})
	// commit must NOT be hit; registering it lets us detect bugs vs. a raw 404.
	var commitHit bool
	mux.HandleFunc("/openapi/checkout_extensions/commit", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		commitHit = true
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"ext_stale","id":"v2"}}}`))
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	dir := t.TempDir()
	d := NewDashboard(client.New(srv.URL), "ptok")
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")

	deps := DeployDeps{
		Dashboard: d, Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		// Stale local id that does NOT appear in GenerateVersion's extensions.
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0", ExtensionID: "ext_stale"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	res, ex := Deploy(context.Background(), deps)
	if ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}

	mu.Lock()
	defer mu.Unlock()
	if commitHit {
		t.Fatal("stale-id checkout must NOT hit the commit endpoint (no remote match + no generated version)")
	}
	if !createHit {
		t.Fatal("stale-id checkout must hit the create endpoint")
	}
	// Create payload must use version "1.0.0".
	var createEnv map[string]any
	if err := json.Unmarshal(createBody, &createEnv); err != nil {
		t.Fatalf("unmarshal create body: %v", err)
	}
	createExt, _ := createEnv["extension"].(map[string]any)
	if createExt == nil || createExt["version"] != "1.0.0" {
		t.Fatalf("create body extension.version = %v, want 1.0.0; body = %s", createExt["version"], createBody)
	}
	if res.Version != "v-gen-stale" {
		t.Fatalf("DeployResult.Version = %q, want v-gen-stale", res.Version)
	}
}

func TestDeploy_UpsertFailure_NamesExtension(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	// GenerateVersion must succeed so the failure under test is the checkout upsert.
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v-gen-1", "extensions": []any{}}})
	})
	// checkout create fails -> the deploy error must name the failing extension.
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	dir := t.TempDir()
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1",
		Locals: []LocalExt{{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.0"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(dir, "co.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	_, ex := Deploy(context.Background(), deps)
	if ex == nil {
		t.Fatal("expected error on upsert failure")
	}
	if ex.Detail == nil || !strings.Contains(ex.Detail.Message, "co") {
		t.Fatalf("deploy error must name the failing extension; message = %q", ex.Error())
	}
}

// deployOnlyServer answers version/generate and /deploy for a no-extension
// deploy, recording the /deploy body.
func deployOnlyServer(t *testing.T, deployResp map[string]any, gotBody *map[string]any) *Dashboard {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "1.3.0", "extensions": []any{}}})
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": deployResp})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return NewDashboard(client.New(srv.URL), "ptok")
}

func TestDeploy_NoRelease_SendsReleaseFalse(t *testing.T) {
	cases := []struct {
		name        string
		noRelease   bool
		resp        map[string]any
		wantRelease any // nil = key absent
		wantWarn    bool
	}{
		{"default sends no release key", false, map[string]any{"version": "1.3.0", "released": true}, nil, false},
		{"no-release sends release=false", true, map[string]any{"version": "1.3.0", "released": false}, false, false},
		{"old server ignores no-release", true, map[string]any{}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body map[string]any
			var warn bytes.Buffer
			d := deployOnlyServer(t, tc.resp, &body)
			_, ex := Deploy(context.Background(), DeployDeps{
				Dashboard: d, PartnerID: "p1", ClientID: "cid_1", StoreID: "1", NoRelease: tc.noRelease, Warn: &warn,
			})
			if ex != nil {
				t.Fatalf("Deploy: %v", ex)
			}
			got, present := body["release"]
			if tc.wantRelease == nil && present {
				t.Fatalf("release key must be absent, body = %v", body)
			}
			if tc.wantRelease != nil && got != tc.wantRelease {
				t.Fatalf("release = %#v, want %#v", got, tc.wantRelease)
			}
			if _, present := body["partial"]; present {
				t.Fatalf("a whole-app deploy must not send partial, body = %v", body)
			}
			if gotWarn := strings.Contains(warn.String(), "does not support --no-release"); gotWarn != tc.wantWarn {
				t.Fatalf("warning = %q, want warning=%v", warn.String(), tc.wantWarn)
			}
		})
	}
}

func writeFunctionProject(t *testing.T, dir, id string) string {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "extensions", dir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
		t.Fatal(err)
	}
	toml := "name = \"" + dir + "\"\ntype = \"function\"\nversion = \"1.0.0\"\nid = \"" + id + "\"\n"
	if err := os.WriteFile(filepath.Join(root, "extensions", dir, "shoplazza.extension.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// An unregistered local function id with a generated version is committed to that id, not name-matched.
// The registered function of the same name leaves the app with a warning, and a new function is created rather than paired with it.
func TestBuildUploadUpsert_AdoptsUnregisteredLocalFunction(t *testing.T) {
	for _, isDev := range []bool{false, true} {
		t.Run(map[bool]string{false: "deploy", true: "dev"}[isDev], func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			var genQuery map[string][]string
			var commits []map[string]string
			var created []string
			var finalFns []string
			record := func(s string) { mu.Lock(); calls = append(calls, s); mu.Unlock() }

			mux := http.NewServeMux()
			mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
				record("generate")
				genQuery = r.URL.Query()
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
					"app_version": "0.0.5",
					"extensions": []any{
						map[string]any{"extension_id": "fn_reg", "extension_version": "1.0.4"},
						map[string]any{"extension_id": "co_reg", "extension_version": "1.0.2"},
						map[string]any{"extension_id": "fn_local", "extension_version": "2.0.1"},
					}}})
			})
			mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
				record("extension_versions")
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{
					map[string]any{"extension_id": "fn_reg", "extension_name": "fn", "extension_type": "function", "extension_version": "1.0.3"},
					map[string]any{"extension_id": "co_reg", "extension_name": "co", "extension_type": "checkout", "extension_version": "1.0.1"},
				}}})
			})
			var ossURL string
			mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
			})
			mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
			mux.HandleFunc("/openapi/checkout_extensions/commit", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"co_reg","id":"cv2"}}}`))
			})
			mux.HandleFunc("/openapi/2025-06/functions/commit", func(w http.ResponseWriter, r *http.Request) {
				record("functions/commit")
				f, _ := parseFunctionForm(t, r)
				mu.Lock()
				commits = append(commits, f)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"` + f["function_id"] + `","version":"2.0.1","version_id":"fv9"}}`))
			})
			mux.HandleFunc("/openapi/2025-06/functions/create", func(w http.ResponseWriter, r *http.Request) {
				f, _ := parseFunctionForm(t, r)
				mu.Lock()
				created = append(created, f["name"])
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"fn_new","version":"1.0.0","version_id":"fv1"}}`))
			})
			final := func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				var env map[string]any
				_ = json.Unmarshal(b, &env)
				app, _ := env["app"].(map[string]any)
				exts, _ := app["extensions"].([]any)
				for _, e := range exts {
					if m, _ := e.(map[string]any); m["extension_type"] == "function" {
						finalFns = append(finalFns, fmt.Sprintf("%v@%v", m["extension_id"], m["extension_version"]))
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "0.0.5"}})
			}
			mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", final)
			mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/dev", final)
			srv := httptest.NewServer(mux)
			defer srv.Close()
			ossURL = srv.URL + "/upload"

			root := writeFunctionProject(t, "fn", "fn_local")
			tomlPath := filepath.Join(root, "extensions", "fn", "shoplazza.extension.toml")
			before, _ := os.ReadFile(tomlPath)
			if err := os.MkdirAll(filepath.Join(root, "extensions", "fn2", "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "extensions", "fn2", "src", "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "extensions", "fn2", "shoplazza.extension.toml"), []byte("name = \"fn2\"\ntype = \"function\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			store := client.New(srv.URL)
			store.SetBearerToken("store-tok")
			var warn bytes.Buffer
			deps := DeployDeps{
				Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
				Store:     store, Partner: newFunctionPartner(t, srv.URL), HTTPClient: srv.Client(),
				PartnerID: "p1", ClientID: "cid_1", StoreID: "365580", ProjectRoot: root, Warn: &warn,
				Locals: []LocalExt{
					{Dir: "fn", Name: "fn", Type: "function", Version: "1.0.0", ExtensionID: "fn_local"},
					{Dir: "co", Name: "co", Type: "checkout", Version: "1.0.1", ExtensionID: "co_reg"},
					{Dir: "fn2", Name: "fn2", Type: "function", Version: "1.0.0"},
				},
				BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
					p := filepath.Join(t.TempDir(), l.Dir+".bin")
					_ = os.WriteFile(p, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
					return p, nil
				},
			}
			var ex *output.ExitError
			if isDev {
				_, ex = DevReport(context.Background(), deps, "https://pub.example", "/auth", "/auth/callback")
			} else {
				_, ex = Deploy(context.Background(), deps)
			}
			if ex != nil {
				t.Fatalf("run: %v", ex)
			}

			mu.Lock()
			defer mu.Unlock()
			if strings.Join(genQuery["function_ids"], ",") != "fn_local" {
				t.Fatalf("generate function_ids = %v, want [fn_local] (function-type locals only)", genQuery["function_ids"])
			}
			if len(calls) == 0 || calls[0] != "generate" {
				t.Fatalf("calls = %v, want version/generate first", calls)
			}
			if len(commits) != 1 || commits[0]["function_id"] != "fn_local" || commits[0]["version"] != "2.0.1" {
				t.Fatalf("functions/commit = %v, want one commit to fn_local version 2.0.1", commits)
			}
			if strings.Join(created, ",") != "fn2" {
				t.Fatalf("created = %v, want only fn2", created)
			}
			sort.Strings(finalFns)
			if strings.Join(finalFns, ",") != "fn_local@2.0.1,fn_new@1.0.0" {
				t.Fatalf("payload functions = %v, want fn_local@2.0.1 and fn_new@1.0.0 without fn_reg", finalFns)
			}
			if w := warn.String(); !strings.Contains(w, "extensions/fn") || !strings.Contains(w, "fn_local") || !strings.Contains(w, "fn_reg") {
				t.Fatalf("warning = %q, want the directory, the adopted id and the registered function that leaves the app", w)
			}
			after, _ := os.ReadFile(tomlPath)
			if string(after) != string(before) {
				t.Fatalf("local toml changed:\n%s\nwant unchanged:\n%s", after, before)
			}
		})
	}
}

func TestDeploy_PartialFailure_NamesExtension(t *testing.T) {
	var body map[string]any
	d := deployOnlyServer(t, map[string]any{"version": "1.3.0", "released": true, "release": map[string]any{
		"id": "742", "version": "1.3.0", "status": "partial_failed",
		"items": []any{
			map[string]any{"type": "checkout", "handle": "upsell", "status": "succeeded"},
			map[string]any{"type": "theme", "handle": "banner", "status": "failed",
				"error": map[string]any{"code": "extension_publish_failed", "message": "not linked"}},
		},
	}}, &body)
	res, ex := Deploy(context.Background(), DeployDeps{Dashboard: d, PartnerID: "p1", ClientID: "cid_1", StoreID: "1"})
	if ex == nil || ex.Code != output.ExitAPI {
		t.Fatalf("expected ExitAPI on partial_failed, got %v", ex)
	}
	msg := ex.Error()
	if !strings.Contains(msg, "theme banner (extension_publish_failed)") || strings.Contains(msg, "upsell") {
		t.Fatalf("message must name only the failed extension and its code: %q", msg)
	}
	if res.Release == nil || res.Release.ID != "742" {
		t.Fatalf("result must carry the release, got %+v", res.Release)
	}
}

// TestDeploy_UnadoptableFunctionID: a local function id that gets no version
// (not one of this app's functions) is warned about and pairs only by name:
// it updates the registered function of the same name, or is created, and the
// returned id is written back. Duplicate local ids stop before any request.
func TestDeploy_UnadoptableFunctionID(t *testing.T) {
	var registered []any
	generates := 0
	var partnerPaths []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		generates++
		exts := []any{}
		if len(registered) > 0 {
			exts = append(exts, map[string]any{"extension_id": "fn_reg", "extension_version": "1.0.4"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "0.0.3", "extensions": exts}})
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": registered}})
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/openapi/2025-06/functions/", func(w http.ResponseWriter, r *http.Request) {
		partnerPaths = append(partnerPaths, r.URL.Path)
		id := "fn_new"
		if strings.HasSuffix(r.URL.Path, "/commit") {
			id = "fn_reg"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":"SUCCESS","data":{"function_id":"` + id + `","version":"1.0.4","version_id":"fv"}}`))
	})
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "0.0.3", "name": "MyApp"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	root := t.TempDir()
	extDir := filepath.Join(root, "extensions", "legacy-fn")
	if err := os.MkdirAll(filepath.Join(extDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "src", "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
		t.Fatal(err)
	}
	tomlPath := filepath.Join(extDir, "shoplazza.extension.toml")
	writeToml := func() {
		if err := os.WriteFile(tomlPath, []byte("id = \"fn_other\"\nname = \"legacy\"\ntype = \"function\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tomlID := func() string {
		var et struct {
			ID string `toml:"id"`
		}
		if _, err := toml.DecodeFile(tomlPath, &et); err != nil {
			t.Fatal(err)
		}
		return et.ID
	}

	var warn bytes.Buffer
	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"),
		Store:     client.New(srv.URL), Partner: newFunctionPartner(t, srv.URL), HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root, Warn: &warn,
		Locals: []LocalExt{{Dir: "legacy-fn", Name: "legacy", Type: "function", ExtensionID: "fn_other"}},
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(t.TempDir(), "fn.wasm")
			_ = os.WriteFile(p, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
			return p, nil
		},
	}

	registered = []any{map[string]any{"extension_id": "fn_reg", "extension_name": "legacy", "extension_type": "function"}}
	writeToml()
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy with a registered function of the same name: %v", ex)
	}
	if len(partnerPaths) != 1 || !strings.HasSuffix(partnerPaths[0], "/commit") || tomlID() != "fn_reg" {
		t.Fatalf("partner calls = %v, toml id = %q, want one commit to fn_reg and fn_reg written back", partnerPaths, tomlID())
	}
	if w := warn.String(); !strings.Contains(w, "extensions/legacy-fn") || !strings.Contains(w, "fn_other") || !strings.Contains(w, "fn_reg") {
		t.Fatalf("warning = %q, want the directory, the unadoptable id and the registered function it updates", w)
	}

	registered, partnerPaths = nil, nil
	warn.Reset()
	writeToml()
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy with nothing to pair with: %v", ex)
	}
	if len(partnerPaths) != 1 || !strings.HasSuffix(partnerPaths[0], "/create") || tomlID() != "fn_new" {
		t.Fatalf("partner calls = %v, toml id = %q, want one create and fn_new written back", partnerPaths, tomlID())
	}
	if w := warn.String(); !strings.Contains(w, "fn_other") || !strings.Contains(w, "new function") {
		t.Fatalf("warning = %q, want it to say a new function is created", w)
	}

	registered = []any{map[string]any{"extension_id": "fn_reg", "extension_name": "other", "extension_type": "function"}}
	partnerPaths = nil
	warn.Reset()
	writeToml()
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy with only a differently named function registered: %v", ex)
	}
	if len(partnerPaths) != 1 || !strings.HasSuffix(partnerPaths[0], "/create") || tomlID() != "fn_new" {
		t.Fatalf("partner calls = %v, toml id = %q, want a new function, not the registered %q", partnerPaths, tomlID(), "other")
	}

	// A copied extension directory that kept the original's id stops the deploy before any request.
	deps.Locals = []LocalExt{
		{Dir: "mine", Name: "mine", Type: "function", ExtensionID: "fn_mine"},
		{Dir: "mine-copy", Name: "mine-copy", Type: "function", ExtensionID: "fn_mine"},
	}
	before, calls := generates, len(partnerPaths)
	_, ex := Deploy(context.Background(), deps)
	if ex == nil || ex.Code != output.ExitValidation || ex.Detail == nil || ex.Detail.Type != output.TypeValidation {
		t.Fatalf("Deploy with a duplicated id = %+v, want a validation error", ex)
	}
	if m := ex.Detail.Message; !strings.Contains(m, "extensions/mine and extensions/mine-copy") || !strings.Contains(m, "fn_mine") {
		t.Fatalf("message = %q, want both directories and the id", m)
	}
	if !strings.Contains(ex.Detail.Hint, "delete the id") {
		t.Fatalf("hint = %q, want it to say to delete the copied id", ex.Detail.Hint)
	}
	if generates != before || len(partnerPaths) != calls {
		t.Fatal("deploy sent requests before rejecting the duplicated id")
	}
}
