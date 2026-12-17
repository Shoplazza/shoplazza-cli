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
		"shoplazza.extension.toml": "name = \"" + name + "\"\ntype = \"checkout_post_purchase\"\n\n[should-redirect]\nid = \"sd-1\"\n\n[page]\nid = \"pg-1\"\n",
		"src/should-redirect.js":   judge,
		"src/index.js":             "extend({});\n",
	}
}

func TestScanLocalExtensions_PostPurchaseExpands(t *testing.T) {
	root := t.TempDir()
	writeExt(t, root, "upsell", postPurchaseFiles("upsell", testShouldRedirectJS))

	locals, ex := ScanLocalExtensions(root)
	if ex != nil {
		t.Fatalf("ScanLocalExtensions: %v", ex)
	}
	want := []LocalExt{
		{Dir: "upsell", Name: "upsell-should-redirect", Type: TypeCheckoutPostPurchaseShouldRedirect, ExtensionID: "sd-1", Role: RoleShouldRedirect},
		{Dir: "upsell", Name: "upsell", Type: TypePostPurchase, ExtensionID: "pg-1", Role: RolePage},
	}
	if len(locals) != len(want) {
		t.Fatalf("locals = %+v", locals)
	}
	for i := range want {
		if locals[i].Dir != want[i].Dir || locals[i].Name != want[i].Name || locals[i].Type != want[i].Type ||
			locals[i].ExtensionID != want[i].ExtensionID || locals[i].Role != want[i].Role {
			t.Errorf("locals[%d] = %+v, want %+v", i, locals[i], want[i])
		}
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
		{"checkout takes the page name", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", testShouldRedirectJS), "co": checkout("upsell")}, "used more than once"},
		{"checkout uses the reserved suffix", map[string]map[string]string{
			"co": checkout("co-should-redirect")}, "reserved for checkout_post_purchase"},
		{"shouldRedirect not exported", map[string]map[string]string{
			"upsell": postPurchaseFiles("upsell", "function shouldRedirect() {}\n")}, "does not export shouldRedirect"},
		{"should-redirect entry missing", map[string]map[string]string{
			"upsell": {"shoplazza.extension.toml": "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n", "src/index.js": "x"}},
			"missing its entry extensions/upsell/src/should-redirect.js"},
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
	tests := []struct {
		l                   LocalExt
		wantEntry, wantName string
	}{
		{LocalExt{Dir: "upsell", Role: RoleShouldRedirect}, "src/should-redirect.js", "upsell-should-redirect"},
		{LocalExt{Dir: "upsell", Role: RolePage}, "src/index.js", ""},
		{LocalExt{Dir: "co"}, "", ""},
	}
	for _, tt := range tests {
		entry, name := buildTarget(tt.l)
		if entry != tt.wantEntry || name != tt.wantName {
			t.Errorf("buildTarget(%+v) = %q, %q; want %q, %q", tt.l, entry, name, tt.wantEntry, tt.wantName)
		}
	}
}

// A first deploy creates should-redirect, then the page with source = the
// should-redirect id, and writes both ids back under their toml tables.
func TestDeploy_PostPurchaseCreatesPairAndWritesBackIDs(t *testing.T) {
	var mu sync.Mutex
	var creates []map[string]any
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
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"app_version": "v1", "extensions": []any{}}})
	})
	mux.HandleFunc("/openapi/checkout_extensions/create", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Extension map[string]any `json:"extension"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		creates = append(creates, body.Extension)
		n := len(creates)
		mu.Unlock()
		id := map[int]string{1: "sd-new", 2: "pg-new"}[n]
		_, _ = w.Write([]byte(`{"data":{"extension":{"extension_id":"` + id + `","id":"v"}}}`))
	})
	var deployTypes map[string]string
	mux.HandleFunc("/api/cli/v2/partners/p1/apps/cid_1/deploy", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			App struct {
				Extensions []Extension `json:"extensions"`
			} `json:"app"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		deployTypes = map[string]string{}
		for _, e := range body.App.Extensions {
			deployTypes[e.ExtensionName] = e.ExtensionType
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{"version": "1.0.0"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ossURL = srv.URL + "/upload"

	root := t.TempDir()
	files := postPurchaseFiles("upsell", testShouldRedirectJS)
	files["shoplazza.extension.toml"] = "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n\n[should-redirect]\nid = \"\"\n\n[page]\nid = \"\"\n"
	files["extension.json"] = `{"extensionName":"Upsell","placeholder":"x"}`
	writeExt(t, root, "upsell", files)
	locals, ex := ScanLocalExtensions(root)
	if ex != nil {
		t.Fatal(ex)
	}

	store := client.New(srv.URL)
	store.SetBearerToken("store-tok")
	deps := DeployDeps{
		Dashboard: NewDashboard(client.New(srv.URL), "ptok"), Store: store, HTTPClient: srv.Client(),
		PartnerID: "p1", ClientID: "cid_1", ProjectRoot: root, Locals: locals,
		BuildArtifact: func(ctx context.Context, l LocalExt) (string, *output.ExitError) {
			p := filepath.Join(t.TempDir(), "b.js")
			_ = os.WriteFile(p, []byte("bundle"), 0o644)
			return p, nil
		},
	}
	if _, ex := Deploy(context.Background(), deps); ex != nil {
		t.Fatalf("Deploy: %v", ex)
	}

	if len(creates) != 2 {
		t.Fatalf("creates = %d, want 2", len(creates))
	}
	sd, pg := creates[0], creates[1]
	var sdFields map[string]any
	_ = json.Unmarshal([]byte(sd["extends_fields"].(string)), &sdFields)
	if sd["name"] != "upsell-should-redirect" || sd["template_name"] != "post_purchase" || sd["app_id"] != "cid_1" ||
		sd["server_point"] != "Checkout::PostPurchase::ShouldRedirect" ||
		sdFields["extensionType"] != "server" || sdFields["templateName"] != "post_purchase" {
		t.Errorf("should-redirect create = %+v, extends_fields = %+v", sd, sdFields)
	}
	var pgFields map[string]any
	_ = json.Unmarshal([]byte(pg["extends_fields"].(string)), &pgFields)
	if pg["name"] != "upsell" || pg["template_name"] != "post_purchase" || pg["server_point"] != nil || pg["app_id"] != "cid_1" ||
		pgFields["source"] != "sd-new" || pgFields["extensionType"] != "page" || pgFields["placeholder"] != "x" {
		t.Errorf("page create = %+v, extends_fields = %+v", pg, pgFields)
	}

	// The app server stores these types and finds the should-redirect half by its type.
	if deployTypes["upsell-should-redirect"] != TypeCheckoutPostPurchaseShouldRedirect || deployTypes["upsell"] != TypePostPurchase {
		t.Errorf("deploy extension types = %v", deployTypes)
	}

	var got struct {
		Type           string            `toml:"type"`
		ShouldRedirect map[string]string `toml:"should-redirect"`
		Page           map[string]string `toml:"page"`
		ID             string            `toml:"id"`
	}
	if _, err := toml.DecodeFile(filepath.Join(root, "extensions", "upsell", "shoplazza.extension.toml"), &got); err != nil {
		t.Fatal(err)
	}
	if got.ShouldRedirect["id"] != "sd-new" || got.Page["id"] != "pg-new" || got.ID != "" || got.Type != "checkout_post_purchase" {
		t.Errorf("toml after deploy = %+v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "extensions", "upsell", "extension.json"))
	if strings.Contains(string(raw), "source") || strings.Contains(string(raw), "extensionId") {
		t.Errorf("extension.json must stay untouched, got %s", raw)
	}
}

// Remote halves come back with the post-purchase types, so a redeploy updates
// them in place instead of creating a second pair.
func TestDiff_PostPurchaseMatchesRemoteByType(t *testing.T) {
	locals := []LocalExt{
		{Dir: "upsell", Name: "upsell-should-redirect", Type: TypeCheckoutPostPurchaseShouldRedirect, Role: RoleShouldRedirect},
		{Dir: "upsell", Name: "upsell", Type: TypePostPurchase, Role: RolePage},
	}
	remotes := []Extension{
		{ExtensionID: "pg-1", ExtensionName: "upsell", ExtensionType: TypePostPurchase},
		{ExtensionID: "sd-1", ExtensionName: "upsell-should-redirect", ExtensionType: TypeCheckoutPostPurchaseShouldRedirect},
	}
	pairs, ex := Diff(locals, remotes)
	if ex != nil {
		t.Fatal(ex)
	}
	want := map[string]string{"upsell-should-redirect": "sd-1", "upsell": "pg-1"}
	for _, p := range pairs {
		if p.Remote == nil || p.Remote.ExtensionID != want[p.Local.Name] {
			t.Errorf("%s matched %+v, want %s", p.Local.Name, p.Remote, want[p.Local.Name])
		}
	}
}

func TestIsCheckoutType(t *testing.T) {
	for typ, want := range map[string]bool{
		"checkout": true, TypeCheckoutPostPurchaseShouldRedirect: true, TypePostPurchase: true,
		"theme": false, "function": false, "post_purchase": false,
	} {
		if got := isCheckoutType(typ); got != want {
			t.Errorf("isCheckoutType(%q) = %v, want %v", typ, got, want)
		}
	}
}

func TestPostPurchaseUpsertErr(t *testing.T) {
	ex := output.ErrAPI(400, `{"code":"InvalidTemplateName","message":"bad template"}`, "")
	got := postPurchaseUpsertErr(LocalExt{Role: RolePage}, ex)
	if !strings.Contains(got.Detail.Hint, "does not support post-purchase") {
		t.Errorf("hint = %q", got.Detail.Hint)
	}
	bound := output.ErrAPI(409, `{"code":"6","message":"EXTENSION_BOUND_TO_OTHER_APP"}`, "")
	if got := postPurchaseUpsertErr(LocalExt{Role: RoleShouldRedirect}, bound); !strings.Contains(got.Detail.Hint, "belongs to another app") {
		t.Errorf("bound hint = %q", got.Detail.Hint)
	}
	plain := output.ErrAPI(400, `{"code":"InvalidTemplateName","message":"bad"}`, "")
	hint := plain.Detail.Hint
	if postPurchaseUpsertErr(LocalExt{}, plain).Detail.Hint != hint {
		t.Error("a plain checkout extension must keep its error as is")
	}
}
