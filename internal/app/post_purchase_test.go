package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const testShouldRedirectJS = "export async function shouldRedirect({ order }) { return { redirect: false }; }\n"

// writeExt writes extensions/<dir>/<rel> for each entry of files.
func writeExt(t *testing.T, root, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, "extensions", dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func postPurchaseFiles(name, judge string) map[string]string {
	return map[string]string{
		"shoplazza.extension.toml": "name = \"" + name + "\"\ntype = \"checkout_post_purchase\"\nid = \"pp-1\"\n",
		"src/should-redirect.js":   judge,
		"src/index.js":             "extend({});\n",
	}
}

func TestScanLocalExtensions_PostPurchaseIsOneExtension(t *testing.T) {
	root := t.TempDir()
	writeExt(t, root, "upsell", postPurchaseFiles("upsell", testShouldRedirectJS))

	locals, ex := ScanLocalExtensions(root)
	if ex != nil {
		t.Fatalf("ScanLocalExtensions: %v", ex)
	}
	if len(locals) != 1 {
		t.Fatalf("locals = %+v, want one extension", locals)
	}
	l := locals[0]
	if l.Dir != "upsell" || l.Name != "upsell" || l.Type != TypePostPurchase || l.ExtensionID != "pp-1" || l.Role != "" {
		t.Errorf("local = %+v", l)
	}
}

func TestScanLocalExtensions_PostPurchaseValidation(t *testing.T) {
	checkout := func(name string) map[string]string {
		return map[string]string{"shoplazza.extension.toml": "name = \"" + name + "\"\ntype = \"checkout\"\n"}
	}
	tests := []struct {
		name    string
		dirs    map[string]map[string]string
		wantMsg string
	}{
		{"ok with other checkout", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", testShouldRedirectJS), "co": checkout("co")}, ""},
		{"export const is accepted", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", "export const shouldRedirect = async () => ({ redirect: false });\n")}, ""},
		{"export list is accepted", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", "async function shouldRedirect() {}\nexport { shouldRedirect };\n")}, ""},
		{"two checkout_post_purchase dirs", map[string]map[string]string{
			"a": postPurchaseFiles("a", testShouldRedirectJS), "b": postPurchaseFiles("b", testShouldRedirectJS)}, "only one checkout_post_purchase"},
		{"shouldRedirect not exported", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", "function shouldRedirect() {}\n")}, "does not export shouldRedirect"},
		{"should-redirect entry missing", map[string]map[string]string{
			"upsell": {"shoplazza.extension.toml": "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n", "src/index.js": "x"}},
			"missing its entry extensions/upsell/src/should-redirect.js"},
		{"directory named like the server artifact", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", testShouldRedirectJS), "upsell-should-redirect": checkout("upsell-should-redirect")},
			"extensions/upsell-should-redirect has the name"},
		{"page entry missing", map[string]map[string]string{
			"upsell": {"shoplazza.extension.toml": "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n", "src/should-redirect.js": testShouldRedirectJS}},
			"missing its entry extensions/upsell/src/index.js"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for dir, files := range tt.dirs {
				writeExt(t, root, dir, files)
			}
			_, ex := ScanLocalExtensions(root)
			if tt.wantMsg == "" {
				if ex != nil {
					t.Fatalf("unexpected error: %v", ex)
				}
				return
			}
			if ex == nil || ex.Code != output.ExitValidation || !strings.Contains(ex.Error(), tt.wantMsg) {
				t.Fatalf("err = %v, want validation error containing %q", ex, tt.wantMsg)
			}
		})
	}
}

func TestBuildTarget(t *testing.T) {
	page := LocalExt{Dir: "upsell", Type: TypePostPurchase}
	tests := []struct {
		l                   LocalExt
		wantEntry, wantName string
	}{
		{shouldRedirectBuild(page), "src/should-redirect.js", "upsell-should-redirect"},
		{page, "", ""},
		{LocalExt{Dir: "co", Type: "checkout"}, "", ""},
	}
	for _, tt := range tests {
		entry, name := buildTarget(tt.l)
		if entry != tt.wantEntry || name != tt.wantName {
			t.Errorf("buildTarget(%+v) = %q, %q; want %q, %q", tt.l, entry, name, tt.wantEntry, tt.wantName)
		}
	}
	if page.Role != "" {
		t.Error("shouldRedirectBuild must not change the extension it copies")
	}
}

// A first deploy builds and uploads both entries, creates ONE extension with
// the page bundle as resource_url and the server bundle beside it, and writes
// its id back to the toml.
func TestDeploy_PostPurchaseCreatesOneExtension(t *testing.T) {
	var mu sync.Mutex
	var creates []map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extension_versions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"extensions": []any{}}})
	})
	// extensions/resolve takes checkout_post_purchase like checkout: a first
	// deploy resolves it as new.
	resolveCalls := 0
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/extensions/resolve", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		resolveCalls++
		mu.Unlock()
		_, _ = w.Write([]byte(resolved(TypePostPurchase, "upsell", "new", "", false, false)))
	})
	var ossURL string
	mux.HandleFunc("/openapi/checkout_extensions/file/sign", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"write_host": ossURL, "read_host": "https://read.example/", "policy": "P", "access_id": "AK", "sign": "SG"})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/version/generate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v1", "extensions": []any{}}})
	})
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Extension map[string]any `json:"extension"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		creates = append(creates, body.Extension)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"pp-new","id":"v"}}}`))
	})
	var deployTypes, deployServerURLs map[string]string
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			App struct {
				Extensions []Extension `json:"extensions"`
			} `json:"app"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		deployTypes, deployServerURLs = map[string]string{}, map[string]string{}
		for _, e := range body.App.Extensions {
			deployTypes[e.ExtensionName] = e.ExtensionType
			deployServerURLs[e.ExtensionName] = e.ServerResourceURL
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	root := t.TempDir()
	files := postPurchaseFiles("upsell", testShouldRedirectJS)
	files["shoplazza.extension.toml"] = "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n"
	files["extension.json"] = `{"extensionName":"Upsell","placeholder":"x"}`
	writeExt(t, root, "upsell", files)
	locals, ex := ScanLocalExtensions(root)
	if ex != nil {
		t.Fatal(ex)
	}

	var built []string
	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"), Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root, Locals: locals,
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			_, name := buildTarget(l)
			if name == "" {
				name = l.Dir
			}
			built = append(built, name)
			p := filepath.Join(t.TempDir(), name+".js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}

	if resolveCalls != 1 {
		t.Errorf("extensions/resolve called %d times, want 1", resolveCalls)
	}
	if strings.Join(built, ",") != "upsell,upsell-should-redirect" {
		t.Errorf("built = %v, want the page then the server entry", built)
	}
	if len(creates) != 1 {
		t.Fatalf("creates = %d, want 1", len(creates))
	}
	c := creates[0]
	var fields map[string]any
	_ = json.Unmarshal([]byte(c["extends_fields"].(string)), &fields)
	if c["name"] != "upsell" || c["template_name"] != "post_purchase" || c["app_id"] != "cid_1" ||
		c["server_point"] != nil || fields["serverPoint"] != "Checkout::PostPurchase::ShouldRedirect" ||
		c["resource_url"] != "https://read.example/chick-extension/upsell.js" ||
		c[serverResourceField] != "https://read.example/chick-extension/upsell-should-redirect.js" ||
		fields["extensionType"] != "page" || fields["templateName"] != "post_purchase" || fields["placeholder"] != "x" {
		t.Errorf("create = %+v, extends_fields = %+v", c, fields)
	}
	if deployTypes["upsell"] != TypePostPurchase || len(deployTypes) != 1 {
		t.Errorf("deploy extension types = %v", deployTypes)
	}
	// The app version records the server bundle beside the page bundle.
	if deployServerURLs["upsell"] != "https://read.example/chick-extension/upsell-should-redirect.js" {
		t.Errorf("deploy server_resource_url = %v", deployServerURLs)
	}

	var got struct {
		Type string `toml:"type"`
		ID   string `toml:"id"`
	}
	if _, err := toml.DecodeFile(filepath.Join(root, "extensions", "upsell", "shoplazza.extension.toml"), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "pp-new" || got.Type != "checkout_post_purchase" {
		t.Errorf("toml after deploy = %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "extensions", "upsell", "extension.json"))
	if string(raw) != `{"extensionName":"Upsell","placeholder":"x"}` {
		t.Errorf("extension.json must stay untouched, got %s", raw)
	}
}

func TestIsCheckoutType(t *testing.T) {
	for typ, want := range map[string]bool{
		"checkout": true, TypePostPurchase: true,
		"theme": false, "function": false, "post_purchase": false,
	} {
		if got := isCheckoutType(typ); got != want {
			t.Errorf("isCheckoutType(%q) = %v, want %v", typ, got, want)
		}
	}
}

func TestPostPurchaseUpsertErr(t *testing.T) {
	pp := LocalExt{Type: TypePostPurchase}
	ex := output.ErrAPI(400, `{"code":"3","message":"INVALID_SERVER_POINT"}`, "")
	if got := postPurchaseUpsertErr(pp, ex); !strings.Contains(got.Detail.Hint, "does not support post-purchase") {
		t.Errorf("hint = %q", got.Detail.Hint)
	}
	badURL := output.ErrAPI(400, `{"code":"3","message":"INVALID_SERVER_RESOURCE_URL"}`, "")
	if got := postPurchaseUpsertErr(pp, badURL); !strings.Contains(got.Detail.Hint, "did not accept the uploaded should-redirect bundle") {
		t.Errorf("server resource hint = %q", got.Detail.Hint)
	}
	bound := output.ErrAPI(409, `{"code":"6","message":"EXTENSION_BOUND_TO_OTHER_APP"}`, "")
	if got := postPurchaseUpsertErr(pp, bound); !strings.Contains(got.Detail.Hint, "belongs to another app") {
		t.Errorf("bound hint = %q", got.Detail.Hint)
	}
	plain := output.ErrAPI(400, `{"code":"3","message":"INVALID_SERVER_POINT"}`, "")
	hint := plain.Detail.Hint
	if postPurchaseUpsertErr(LocalExt{Type: "checkout"}, plain).Detail.Hint != hint {
		t.Error("a plain checkout extension must keep its error as is")
	}
	for _, typ := range []string{"checkout", TypePostPurchase} {
		notOwned := output.ErrAPI(403, `{"code":"7","message":"EXTENSION_NOT_OWNED: ext1"}`, "")
		if got := postPurchaseUpsertErr(LocalExt{Type: typ}, notOwned); !strings.Contains(got.Detail.Hint, "run app deploy once on the store it was created on") {
			t.Errorf("%s not owned hint = %q", typ, got.Detail.Hint)
		}
	}
	themeErr := output.ErrAPI(403, `{"code":"7","message":"EXTENSION_NOT_OWNED: ext1"}`, "")
	themeHint := themeErr.Detail.Hint
	if postPurchaseUpsertErr(LocalExt{Type: "theme"}, themeErr).Detail.Hint != themeHint {
		t.Error("a theme extension must keep its error as is")
	}
}
