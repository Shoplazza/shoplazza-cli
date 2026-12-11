package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/keychain"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/testenv"
)

func TestExtractFunctionsHandlesNesting(t *testing.T) {
	// Realistic envelope: top-level {code, data:{data:[...]}} (double data, as v1 read).
	body := map[string]any{
		"code": "SUCCESS",
		"data": map[string]any{
			"data": []any{
				map[string]any{"function_id": "fn_1", "name": "a", "source_code": "SECRET"},
				map[string]any{"function_id": "fn_2", "name": "b"},
			},
		},
	}
	fns := extractFunctions(body)
	if len(fns) != 2 {
		t.Fatalf("expected 2 functions, got %d", len(fns))
	}
	if _, leaked := fns[0]["source_code"]; leaked {
		t.Error("source_code must be stripped from list output")
	}
	if fns[0]["function_id"] != "fn_1" {
		t.Errorf("unexpected first function: %v", fns[0])
	}
}

func TestFunctionReleaseRequiresExtension(t *testing.T) {
	f := &cmdutil.Factory{}
	cmd := newCmdFunctionRelease(f)
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Detail == nil || ee.Detail.Type != output.TypeValidation {
		t.Fatalf("expected validation error when --extension missing, got %v", err)
	}
}

func TestDigToArrayShapes(t *testing.T) {
	want := func(t *testing.T, arr []any) {
		t.Helper()
		if len(arr) != 1 {
			t.Fatalf("expected 1 element, got %d (%v)", len(arr), arr)
		}
	}
	// bare array
	want(t, digToArray([]any{map[string]any{"x": 1}}))
	// single {data:[...]}
	want(t, digToArray(map[string]any{"data": []any{map[string]any{"x": 1}}}))
	// real 2024-07 shape {data:{functions:[...]}} (dumped from dev)
	want(t, digToArray(map[string]any{"data": map[string]any{"functions": []any{map[string]any{"x": 1}}}}))
	// double {data:{data:[...]}} (legacy fallback)
	want(t, digToArray(map[string]any{"data": map[string]any{"data": []any{map[string]any{"x": 1}}}}))
	// top-level {functions:[...]} — what unmarshalUnwrapped leaves after
	// stripping a code:"Success" envelope
	want(t, digToArray(map[string]any{"functions": []any{map[string]any{"x": 1}}, "total": 1}))
	// unrecognized shape → nil
	if got := digToArray(map[string]any{"nope": 1}); got != nil {
		t.Fatalf("expected nil for unrecognized shape, got %v", got)
	}
}

// TestFunction_ExtensionTraversalRejected: --extension is joined under
// extensions/, so path-y values must fail validation before any FS access.
func TestFunction_ExtensionTraversalRejected(t *testing.T) {
	for _, newCmd := range []func(*cmdutil.Factory) *cobra.Command{newCmdFunctionCompile, newCmdFunctionRelease} {
		cmd := newCmd(&cmdutil.Factory{})
		cmd.SetArgs([]string{"--name", "../../etc", "--path", t.TempDir()})
		err := cmd.Execute()
		var ee *output.ExitError
		if !errors.As(err, &ee) || ee.Detail == nil || ee.Detail.Type != output.TypeValidation {
			t.Errorf("%s: expected validation error for traversal --name, got %v", cmd.Use, err)
		}
	}
}

func TestFunctionCompileMissingEntry(t *testing.T) {
	root := t.TempDir()
	// extensions/foo exists but has no src/index.js
	if err := os.MkdirAll(filepath.Join(root, "extensions", "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &cmdutil.Factory{}
	cmd := newCmdFunctionCompile(f)
	cmd.SetArgs([]string{"--name", "foo", "--path", root})
	err := cmd.Execute()
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Detail == nil || ee.Detail.Type != output.TypeValidation {
		t.Fatalf("expected validation error for missing entry, got %v", err)
	}
}

func TestFunctionListNoCurrentApp(t *testing.T) {
	// Isolate keychain to a temp dir and seed UAT + partner token so requireLogin
	// passes — the test checks the no-current-app branch, not the auth gate.
	dir := testenv.IsolateConfigDir(t)
	testenv.Unsetenv(t, "SHOPLAZZA_ACCESS_TOKEN")
	if err := keychain.Set(keychain.ShoplazzaCliService, internalauth.AccountUATKey("alice@co.com"), "uat_1"); err != nil {
		t.Fatalf("keychain Set uat: %v", err)
	}
	if err := keychain.Set(keychain.ShoplazzaCliService, internalauth.AccountPartnerKey("alice@co.com"), "ptok_1"); err != nil {
		t.Fatalf("keychain Set partner: %v", err)
	}

	// empty project: no shoplazza.app.toml → p.ActiveConfig() read fails → validation
	root := t.TempDir()
	f := &cmdutil.Factory{
		Config:     core.CliConfig{Accounts: []core.AccountConfig{{Name: "alice@co.com"}}},
		ConfigPath: filepath.Join(dir, "config.json"),
		AuthClient: client.New("https://partners.example.com"),
	}
	cmd := newCmdFunctionList(f)
	cmd.SetArgs([]string{"--path", root})
	err := cmd.Execute()
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Detail == nil || ee.Detail.Type != output.TypeValidation {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestFunctionGroupRegistered(t *testing.T) {
	f := &cmdutil.Factory{}
	root := NewCmdApp(f)
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetArgs([]string{"function", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("app function --help: %v", err)
	}
	out := buf.String()
	for _, sub := range []string{"compile", "release", "list", "--name <name>"} {
		if !strings.Contains(out, sub) {
			t.Errorf("expected %q in `app function --help`, got:\n%s", sub, out)
		}
	}
	if strings.Contains(out, "--extension") {
		t.Errorf("`app function --help` must not mention --extension:\n%s", out)
	}
	release := newCmdFunctionRelease(f)
	if !strings.Contains(release.Short+release.Long, "public") || !strings.Contains(release.Long, "installed") {
		t.Errorf("release help must say it publishes a public version to installed stores: %q / %q", release.Short, release.Long)
	}
}

func writeReleaseProject(t *testing.T, id string, metafields bool) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "shoplazza.app.toml"), []byte("client_id = \"cid_1\"\npartner_id = \"p1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "extensions", "fn", "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "index.js"), []byte("export default function(i){return i}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ext := "name = \"price-rule\"\ntype = \"function\"\nversion = \"1.0.5\"\n"
	if id != "" {
		ext += "id = \"" + id + "\"\n"
	}
	if metafields {
		ext += "\n[[metafields_query]]\nresource = \"product\"\nnamespace = \"custom\"\nkey = \"price\"\n"
	}
	if err := os.WriteFile(filepath.Join(root, "extensions", "fn", "shoplazza.extension.toml"), []byte(ext), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func readExtToml(t *testing.T, root string) map[string]any {
	t.Helper()
	var m map[string]any
	if _, err := toml.DecodeFile(filepath.Join(root, "extensions", "fn", "shoplazza.extension.toml"), &m); err != nil {
		t.Fatalf("read toml: %v", err)
	}
	return m
}

func TestRunFunctionRelease(t *testing.T) {
	type state struct {
		calls       []string
		genQuery    url.Values
		upsert      map[string]string
		publishPath string
		publishBody map[string]any
		tomlAtPub   map[string]any
	}
	ok := func(data string) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			_, _ = w.Write([]byte(`{"code":"Success","data":` + data + `}`))
		}
	}
	fail := func(status int, body string) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	cases := []struct {
		name       string
		id         string
		metafields bool
		generate   func(w http.ResponseWriter)
		upsert     string
		publish    func(w http.ResponseWriter)
		wantCalls  string
		check      func(t *testing.T, st *state, root string, res functionReleaseResult, err error)
	}{
		{
			name: "registered id commits the generated version, writes back, then publishes", id: "fn1", metafields: true,
			generate:  ok(`{"app_version":"","extensions":[{"extension_id":"fn1","extension_version":"1.0.6"}]}`),
			upsert:    `{"code":"SUCCESS","data":{"function_id":"fn1","version":"1.0.6","version_id":"fv6"}}`,
			publish:   ok(`{"app_version":"0.0.4"}`),
			wantCalls: "generate,commit,publish",
			check: func(t *testing.T, st *state, root string, res functionReleaseResult, err error) {
				if err != nil {
					t.Fatalf("release: %v", err)
				}
				if strings.Join(st.genQuery["function_ids"], ",") != "fn1" || st.genQuery.Get("functions_only") != "true" ||
					st.genQuery.Has("store_id") || st.genQuery.Has("is_dev") {
					t.Fatalf("generate query = %v, want function_ids=fn1&functions_only=true only", st.genQuery)
				}
				if st.upsert["function_id"] != "fn1" || st.upsert["version"] != "1.0.6" {
					t.Fatalf("commit fields = %v, want fn1@1.0.6", st.upsert)
				}
				if st.tomlAtPub["id"] != "fn1" || st.tomlAtPub["version"] != "1.0.6" {
					t.Fatalf("toml at publish = %v, want id fn1 version 1.0.6 already written", st.tomlAtPub)
				}
				if st.publishPath != "/api/cli/v2/partners/p1/apps/cid_1/functions/fn1/publish" {
					t.Fatalf("publish path = %s", st.publishPath)
				}
				want := map[string]any{"version_id": "fv6", "version": "1.0.6", "name": "price-rule",
					"input_query": `{"metafields_query":[{"resource":"product","namespace":"custom","key":"price"}]}`}
				if len(st.publishBody) != len(want) {
					t.Fatalf("publish body = %v, want %v", st.publishBody, want)
				}
				for k, v := range want {
					if st.publishBody[k] != v {
						t.Fatalf("publish body[%s] = %v, want %v", k, st.publishBody[k], v)
					}
				}
				if res != (functionReleaseResult{Extension: "price-rule", ID: "fn1", Version: "1.0.6", VersionID: "fv6", AppVersion: "0.0.4"}) {
					t.Fatalf("result = %+v", res)
				}
			},
		},
		{
			name:      "new function skips generate and is created at 1.0.0",
			upsert:    `{"code":"SUCCESS","data":{"function_id":"fn_new","version":"1.0.0","version_id":"fv1"}}`,
			publish:   ok(`{"app_version":"0.0.1"}`),
			wantCalls: "create,publish",
			check: func(t *testing.T, st *state, root string, res functionReleaseResult, err error) {
				if err != nil {
					t.Fatalf("release: %v", err)
				}
				if st.tomlAtPub["id"] != "fn_new" || st.tomlAtPub["version"] != "1.0.0" {
					t.Fatalf("toml at publish = %v, want id fn_new version 1.0.0 already written", st.tomlAtPub)
				}
				if st.publishPath != "/api/cli/v2/partners/p1/apps/cid_1/functions/fn_new/publish" {
					t.Fatalf("publish path = %s", st.publishPath)
				}
				if _, has := st.publishBody["input_query"]; has || st.publishBody["version"] != "1.0.0" || st.publishBody["version_id"] != "fv1" {
					t.Fatalf("publish body = %v, want version 1.0.0, version_id fv1, no input_query", st.publishBody)
				}
				if res.AppVersion != "0.0.1" || res.ID != "fn_new" {
					t.Fatalf("result = %+v", res)
				}
			},
		},
		{
			name: "publish failure keeps the written-back id and hints a re-run", id: "fn1",
			generate:  ok(`{"app_version":"","extensions":[{"extension_id":"fn1","extension_version":"1.0.6"}]}`),
			upsert:    `{"code":"SUCCESS","data":{"function_id":"fn1","version":"1.0.6","version_id":"fv6"}}`,
			publish:   fail(http.StatusInternalServerError, `{"code":"InternalError","message":"upstream down"}`),
			wantCalls: "generate,commit,publish",
			check: func(t *testing.T, st *state, root string, res functionReleaseResult, err error) {
				var ee *output.ExitError
				if !errors.As(err, &ee) || ee.Code != output.ExitAPI || ee.Detail == nil {
					t.Fatalf("want api error, got %v", err)
				}
				if h := ee.Detail.Hint; !strings.Contains(h, "shoplazza app function release --name fn") || !strings.Contains(h, "next version") {
					t.Fatalf("hint = %q, want a re-run of release that commits the next version", h)
				}
				if m := readExtToml(t, root); m["id"] != "fn1" || m["version"] != "1.0.6" {
					t.Fatalf("toml = %v, want id fn1 version 1.0.6 kept", m)
				}
			},
		},
		{
			name: "FunctionNotAdoptable stops before commit", id: "fn_other",
			generate:  fail(http.StatusUnprocessableEntity, `{"code":"FunctionNotAdoptable","message":"function fn_other does not belong to this app"}`),
			wantCalls: "generate",
			check: func(t *testing.T, st *state, root string, res functionReleaseResult, err error) {
				var ee *output.ExitError
				if !errors.As(err, &ee) || ee.Code != output.ExitAPI || ee.Detail == nil || ee.Detail.Code != "FunctionNotAdoptable" {
					t.Fatalf("want api FunctionNotAdoptable, got %v", err)
				}
				if !strings.Contains(ee.Detail.Hint, "extensions/fn") {
					t.Fatalf("hint = %q, want extensions/fn", ee.Detail.Hint)
				}
			},
		},
		{
			name: "no generated version for the id stops before commit", id: "fn1",
			generate:  ok(`{"app_version":"","extensions":[]}`),
			wantCalls: "generate",
			check: func(t *testing.T, st *state, root string, res functionReleaseResult, err error) {
				var ee *output.ExitError
				if !errors.As(err, &ee) || ee.Code != output.ExitAPI {
					t.Fatalf("want api error, got %v", err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeReleaseProject(t, tc.id, tc.metafields)
			st := &state{}
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/version/generate"):
					st.calls = append(st.calls, "generate")
					st.genQuery = r.URL.Query()
					tc.generate(w)
				case strings.HasSuffix(r.URL.Path, "/functions/create"), strings.HasSuffix(r.URL.Path, "/functions/commit"):
					st.calls = append(st.calls, path.Base(r.URL.Path))
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Errorf("parse form: %v", err)
					}
					st.upsert = map[string]string{"function_id": r.FormValue("function_id"), "version": r.FormValue("version")}
					_, _ = w.Write([]byte(tc.upsert))
				case strings.HasSuffix(r.URL.Path, "/publish"):
					st.calls = append(st.calls, "publish")
					st.publishPath = r.URL.Path
					_ = json.NewDecoder(r.Body).Decode(&st.publishBody)
					st.tomlAtPub = readExtToml(t, root)
					tc.publish(w)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer srv.Close()

			locals, ex := app.ScanLocalExtensions(root)
			if ex != nil || len(locals) != 1 {
				t.Fatalf("scan: %v %v", locals, ex)
			}
			partner := client.New(srv.URL)
			partner.Headers["app-client-id"] = "cid_1"
			res, err := runFunctionRelease(context.Background(), functionReleaseDeps{
				Dashboard: app.NewDashboard(client.New(srv.URL), "ptok"),
				Partner:   partner,
				PartnerID: "p1", ClientID: "cid_1", Root: root, Target: locals[0],
				Compile: func(ctx context.Context) (string, error) {
					p := filepath.Join(t.TempDir(), "fn.wasm")
					return p, os.WriteFile(p, []byte("\x00asm\x01\x00\x00\x00"), 0o644)
				},
			})
			mu.Lock()
			defer mu.Unlock()
			if got := strings.Join(st.calls, ","); got != tc.wantCalls {
				t.Fatalf("calls = %s, want %s", got, tc.wantCalls)
			}
			tc.check(t, st, root, res, err)
		})
	}
}

func TestFunctionRelease_ConfirmsBeforeAnyRequest(t *testing.T) {
	dir := seedLoginKeychain(t)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	var title string
	orig := confirmRelease
	confirmRelease = func(_ *cmdutil.Factory, t string) error {
		title = t
		return output.ErrCanceled()
	}
	defer func() { confirmRelease = orig }()

	root := writeReleaseProject(t, "fn1", false)
	f := &cmdutil.Factory{
		Config:     core.CliConfig{Accounts: []core.AccountConfig{{Name: "alice@co.com"}}},
		ConfigPath: filepath.Join(dir, "config.json"),
		AuthClient: client.New(srv.URL),
	}
	cmd := newCmdFunctionRelease(f)
	cmd.SetArgs([]string{"--name", "fn", "--path", root})
	err := cmd.Execute()
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Code != output.ExitCanceled {
		t.Fatalf("declined confirm must cancel, got %v", err)
	}
	if !strings.Contains(title, "fn") || !strings.Contains(title, "installed") {
		t.Fatalf("confirm title = %q, want it to name fn and the installed stores", title)
	}
	if hits != 0 {
		t.Fatalf("%d request(s) sent before confirmation", hits)
	}
}
