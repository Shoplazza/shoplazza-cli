package appcmd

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
	"strings"
	"sync"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestParseAppType(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"standard", app.AppTypeStandard, false},
		{"extension-only", app.AppTypeExtensionOnly, false},
		{"extension_only", "", true}, // the flag is kebab-case
		{"serverless", "", true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseAppType(tc.in)
			if tc.wantErr {
				var ee *output.ExitError
				if !errors.As(err, &ee) || ee.Code != output.ExitValidation {
					t.Fatalf("parseAppType(%q) err = %v, want a validation error", tc.in, err)
				}
				if !strings.Contains(ee.Error(), tc.in) {
					t.Errorf("error %q should name the bad value", ee.Error())
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("parseAppType(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}

func TestAppTypeOrStandardAndLabel(t *testing.T) {
	for _, tc := range []struct{ in, want, label string }{
		{"", app.AppTypeStandard, labelStandard},
		{app.AppTypeStandard, app.AppTypeStandard, labelStandard},
		{app.AppTypeExtensionOnly, app.AppTypeExtensionOnly, labelExtensionOnly},
	} {
		if got := appTypeOrStandard(tc.in); got != tc.want {
			t.Errorf("appTypeOrStandard(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := appTypeLabel(tc.in); got != tc.label {
			t.Errorf("appTypeLabel(%q) = %q, want %q", tc.in, got, tc.label)
		}
	}
}

func TestAskTypeIfUnset(t *testing.T) {
	askErr := errors.New("canceled")
	for _, tc := range []struct {
		name      string
		fl        initFlags
		given     string
		typeGiven bool
		wizard    bool
		answer    string
		err       error
		wantType  string
		wantAsked bool
		wantErr   bool
	}{
		{"link mode asks nothing", initFlags{clientID: "cid"}, "", false, true, "", nil, "", false, false},
		{"--type given asks nothing", initFlags{name: "A"}, app.AppTypeExtensionOnly, true, true, "", nil, app.AppTypeExtensionOnly, false, false},
		{"flags answered everything asks nothing", initFlags{name: "A", partner: "p1"}, "", false, false, "", nil, "", false, false},
		{"create without --type asks", initFlags{name: "A"}, "", false, true, app.AppTypeExtensionOnly, nil, app.AppTypeExtensionOnly, true, false},
		{"canceled picker", initFlags{name: "A"}, "", false, true, "", askErr, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			got, row, err := askTypeIfUnset(tc.fl, tc.given, tc.typeGiven, tc.wizard, func() (string, error) {
				asked = true
				return tc.answer, tc.err
			})
			if asked != tc.wantAsked {
				t.Errorf("asked = %v, want %v", asked, tc.wantAsked)
			}
			if tc.wantErr {
				if !errors.Is(err, askErr) {
					t.Fatalf("err = %v, want the picker's error", err)
				}
				return
			}
			if err != nil || got != tc.wantType {
				t.Errorf("type = %q, %v; want %q", got, err, tc.wantType)
			}
			if (row != "") != tc.wantAsked {
				t.Errorf("row = %q, want a row only when asked", row)
			}
			if tc.wantAsked && !strings.Contains(row, labelExtensionOnly) {
				t.Errorf("row %q should name the chosen type", row)
			}
		})
	}
}

func TestWarnServerOnlyDashboard(t *testing.T) {
	for _, tc := range []struct {
		name string
		dash project.Dashboard
		want []string
	}{
		{"none", project.Dashboard{Name: "A"}, nil},
		{"app_url", project.Dashboard{AppURL: "https://a"}, []string{"app_url"}},
		{"both", project.Dashboard{AppURL: "https://a", RedirectURL: "https://a/cb"}, []string{"app_url", "redirect_url"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			warnServerOnlyDashboard(&buf, "shoplazza.app.toml", tc.dash)
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(tc.want) == 0 {
				if buf.Len() != 0 {
					t.Errorf("want no warning, got %q", buf.String())
				}
				return
			}
			if len(lines) != len(tc.want) {
				t.Fatalf("warnings = %q, want one per key %v", buf.String(), tc.want)
			}
			for i, k := range tc.want {
				if !strings.Contains(lines[i], k) || !strings.Contains(lines[i], "ignored") {
					t.Errorf("line %q should name %s and say it is ignored", lines[i], k)
				}
			}
		})
	}
}

func TestProjectDashboard(t *testing.T) {
	yes := true
	full := project.Dashboard{Name: "A", AppURL: "https://a", RedirectURL: "https://a/cb", Embed: &yes}
	for _, tc := range []struct {
		name string
		ref  appRef
		want map[string]any
	}{
		{"standard keeps all", appRef{Dashboard: full}, map[string]any{"name": "A", "app_url": "https://a", "redirect_url": "https://a/cb", "embed": true}},
		{"extension-only drops server keys", appRef{AppType: app.AppTypeExtensionOnly, Dashboard: full}, map[string]any{"name": "A"}},
		{"extension-only with only server keys", appRef{AppType: app.AppTypeExtensionOnly, Dashboard: project.Dashboard{AppURL: "https://a"}}, nil},
		{"empty", appRef{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := projectDashboard(tc.ref)
			if len(got) != len(tc.want) {
				t.Fatalf("projectDashboard = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}

// typeServer is an init mock that records the create body and the requested
// template key. linkType is the app_type the linked app cid_x reports.
type typeServer struct {
	*httptest.Server
	mu         sync.Mutex
	createBody map[string]any
	template   string
}

func newTypeServer(t *testing.T, tmpl, createRespType, linkType string) *typeServer {
	t.Helper()
	ts := &typeServer{}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ok := func(data map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
		}
		withType := func(m map[string]any, typ string) map[string]any {
			if typ != "" {
				m["app_type"] = typ
			}
			return m
		}
		switch {
		case r.URL.Path == "/api/saiga/cli/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"user_id": "u1"})
		case strings.HasSuffix(r.URL.Path, "/partners"):
			ok(map[string]any{"partners": []map[string]any{{"id": "p1", "business_name": "Biz"}}})
		case strings.HasSuffix(r.URL.Path, "/apps") && r.Method == http.MethodPost:
			b, _ := io.ReadAll(r.Body)
			ts.mu.Lock()
			_ = json.Unmarshal(b, &ts.createBody)
			ts.mu.Unlock()
			ok(map[string]any{"app": withType(map[string]any{"client_id": "cid_new", "name": "My App", "scopes": []string{"read"}}, createRespType)})
		case strings.HasSuffix(r.URL.Path, "/apps"):
			ok(map[string]any{"apps": []map[string]any{}, "total": 0})
		case strings.HasSuffix(r.URL.Path, "/info"):
			ok(map[string]any{"partner": map[string]any{"id": "p1"}, "app": map[string]any{"client_id": "cid_x", "name": "MyApp"}})
		case strings.HasSuffix(r.URL.Path, "/template"):
			ts.mu.Lock()
			ts.template = r.URL.Query().Get("template_type")
			ts.mu.Unlock()
			ok(map[string]any{"template_type": r.URL.Query().Get("template_type"), "https": tmpl})
		case strings.Contains(r.URL.Path, "/apps/cid_x"):
			ok(map[string]any{"app": withType(map[string]any{"client_id": "cid_x", "name": "MyApp", "scopes": []string{"read"},
				"app_url": "https://old.example", "redirect_url": "https://old.example/cb", "embed": true}, linkType)})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (ts *typeServer) dashboard() *app.Dashboard { return app.NewDashboard(client.New(ts.URL), "ptok") }

func readInitResult(t *testing.T, out []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("stdout is not the result body: %v\n%s", err, out)
	}
	return m
}

func TestRunInit_CreateExtensionOnly(t *testing.T) {
	tmpl := makeTemplateRepo(t)
	dest := t.TempDir()
	ts := newTypeServer(t, tmpl, app.AppTypeExtensionOnly, "")
	p, _ := project.Open(dest)
	var out, errOut bytes.Buffer
	o := initOpts{Create: true, Name: "My App", AppType: app.AppTypeExtensionOnly}
	if err := runInit(context.Background(), ts.dashboard(), p, o, &out, &errOut, "json", ""); err != nil {
		t.Fatalf("runInit: %v", err)
	}
	if ts.createBody["app_type"] != app.AppTypeExtensionOnly {
		t.Errorf("create body = %v, want app_type extension_only", ts.createBody)
	}
	if ts.template != "app_extension_only" {
		t.Errorf("template_type = %q, want app_extension_only", ts.template)
	}
	if got := readInitResult(t, out.Bytes())["app_type"]; got != app.AppTypeExtensionOnly {
		t.Errorf("result app_type = %v, want extension_only", got)
	}
	if strings.Contains(errOut.String(), "does not support extension-only") {
		t.Errorf("stderr warns although the server confirmed the type:\n%s", errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(dest, "my-app", "shoplazza.app.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range serverOnlyDashboardKeys {
		if strings.Contains(string(data), k) {
			t.Errorf("toml has %s:\n%s", k, data)
		}
	}
}

// A server without extension-only support answers no app_type (or "standard"):
// the CLI warns and sets the project up as the standard app it got.
func TestRunInit_CreateExtensionOnlyUnsupportedFallsBackToStandard(t *testing.T) {
	for _, tc := range []struct {
		name     string
		respType string
	}{
		{"server omits app_type", ""},
		{"server answers standard", app.AppTypeStandard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := makeTemplateRepo(t)
			ts := newTypeServer(t, tmpl, tc.respType, "")
			p, _ := project.Open(t.TempDir())
			var out, errOut bytes.Buffer
			o := initOpts{Create: true, Name: "My App", AppType: app.AppTypeExtensionOnly}
			if err := runInit(context.Background(), ts.dashboard(), p, o, &out, &errOut, "json", ""); err != nil {
				t.Fatalf("runInit: %v", err)
			}
			if !strings.Contains(errOut.String(), "warning: the server does not support extension-only apps") {
				t.Errorf("stderr = %q, want the unsupported-type warning", errOut.String())
			}
			if ts.template != "app" {
				t.Errorf("template_type = %q, want app", ts.template)
			}
			if got := readInitResult(t, out.Bytes())["app_type"]; got != app.AppTypeStandard {
				t.Errorf("result app_type = %v, want standard", got)
			}
		})
	}
}

func TestConfirmCreatedType(t *testing.T) {
	for _, tc := range []struct {
		requested, got, want string
		warn                 bool
	}{
		{"", "", "", false},
		{app.AppTypeStandard, "", "", false},
		{app.AppTypeExtensionOnly, app.AppTypeExtensionOnly, app.AppTypeExtensionOnly, false},
		{app.AppTypeExtensionOnly, "", app.AppTypeStandard, true},
		{app.AppTypeExtensionOnly, app.AppTypeStandard, app.AppTypeStandard, true},
	} {
		var errOut bytes.Buffer
		if got := confirmCreatedType(&errOut, tc.requested, tc.got); got != tc.want {
			t.Errorf("confirmCreatedType(%q, %q) = %q, want %q", tc.requested, tc.got, got, tc.want)
		}
		if (errOut.Len() > 0) != tc.warn {
			t.Errorf("confirmCreatedType(%q, %q) stderr = %q, want warning %v", tc.requested, tc.got, errOut.String(), tc.warn)
		}
	}
}

func TestRunInit_CreateStandardUsesAppTemplate(t *testing.T) {
	tmpl := makeTemplateRepo(t)
	ts := newTypeServer(t, tmpl, "", "")
	p, _ := project.Open(t.TempDir())
	var out bytes.Buffer
	if err := runInit(context.Background(), ts.dashboard(), p, initOpts{Create: true, Name: "My App"}, &out, io.Discard, "json", ""); err != nil {
		t.Fatalf("runInit: %v", err)
	}
	if _, sent := ts.createBody["app_type"]; sent {
		t.Errorf("create body = %v, want no app_type for a standard app", ts.createBody)
	}
	if ts.template != "app" {
		t.Errorf("template_type = %q, want app", ts.template)
	}
	if got := readInitResult(t, out.Bytes())["app_type"]; got != app.AppTypeStandard {
		t.Errorf("result app_type = %v, want standard", got)
	}
}

// Link mode follows the linked app's own type, warns that --type is ignored,
// and keeps no server URLs in an extension-only project's toml.
func TestRunInit_LinkExtensionOnlyApp(t *testing.T) {
	tmpl := makeTemplateRepo(t)
	dest := t.TempDir()
	ts := newTypeServer(t, tmpl, "", app.AppTypeExtensionOnly)
	p, _ := project.Open(dest)
	var out, errOut bytes.Buffer
	o := initOpts{ClientID: "cid_x", AppType: app.AppTypeStandard}
	if err := runInit(context.Background(), ts.dashboard(), p, o, &out, &errOut, "json", ""); err != nil {
		t.Fatalf("runInit: %v", err)
	}
	if !strings.Contains(errOut.String(), "--type is ignored") {
		t.Errorf("stderr = %q, want a --type ignored warning", errOut.String())
	}
	if ts.template != "app_extension_only" {
		t.Errorf("template_type = %q, want the linked app's app_extension_only", ts.template)
	}
	cfg, err := mustOpen(t, filepath.Join(dest, "myapp")).ReadConfig("shoplazza.app.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard.AppURL != "" || cfg.Dashboard.RedirectURL != "" || cfg.Dashboard.Embed != nil {
		t.Errorf("dashboard = %+v, want no server keys", cfg.Dashboard)
	}
	if cfg.Dashboard.Name != "MyApp" {
		t.Errorf("dashboard.name = %q, want MyApp", cfg.Dashboard.Name)
	}
}

func TestRunConfigLink_ExtensionOnlyDropsServerKeys(t *testing.T) {
	ts := newTypeServer(t, makeTemplateRepo(t), "", app.AppTypeExtensionOnly)
	p := mustOpen(t, t.TempDir())
	var out bytes.Buffer
	if err := runConfigLink(context.Background(), ts.dashboard(), p, linkOpts{ClientID: "cid_x"}, &out, "json", ""); err != nil {
		t.Fatalf("runConfigLink: %v", err)
	}
	active, err := p.ActiveConfigName()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := p.ReadConfig(active)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard.AppURL != "" || cfg.Dashboard.RedirectURL != "" || cfg.Dashboard.Embed != nil {
		t.Errorf("dashboard = %+v, want no server keys", cfg.Dashboard)
	}
	if cfg.Dashboard.Name != "MyApp" {
		t.Errorf("dashboard.name = %q, want MyApp", cfg.Dashboard.Name)
	}
}

// Relinking an existing config to an extension-only app removes the URLs it
// held for the previous app, so 'app config push' cannot send them to this one.
func TestRunConfigLink_ExtensionOnlyRemovesExistingServerKeys(t *testing.T) {
	ts := newTypeServer(t, makeTemplateRepo(t), "", app.AppTypeExtensionOnly)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "shoplazza.app.prod.toml"), []byte(
		"client_id = \"cid_old\"\ncustom_key = \"keep\"\n\n[dashboard]\n  name = \"Old\"\n"+
			"  app_url = \"https://old.example\"\n  redirect_url = \"https://old.example/cb\"\n  embed = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := mustOpen(t, dir)
	var out bytes.Buffer
	o := linkOpts{ClientID: "cid_x", ConfigName: "prod"}
	if err := runConfigLink(context.Background(), ts.dashboard(), p, o, &out, "json", ""); err != nil {
		t.Fatalf("runConfigLink: %v", err)
	}
	cfg, err := p.ReadConfig("shoplazza.app.prod.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard.AppURL != "" || cfg.Dashboard.RedirectURL != "" || cfg.Dashboard.Embed != nil {
		t.Errorf("dashboard = %+v, want the old app's server keys removed", cfg.Dashboard)
	}
	if cfg.ClientID != "cid_x" || cfg.Dashboard.Name != "MyApp" {
		t.Errorf("config = %+v, want it linked to cid_x", cfg)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "shoplazza.app.prod.toml"))
	if !strings.Contains(string(raw), "custom_key = \"keep\"") {
		t.Errorf("unrelated key lost, file:\n%s", raw)
	}
}

// Relinking to a standard app keeps the server keys (it uses them).
func TestRunConfigLink_StandardKeepsServerKeys(t *testing.T) {
	ts := newTypeServer(t, makeTemplateRepo(t), "", "")
	p := mustOpen(t, t.TempDir())
	var out bytes.Buffer
	if err := runConfigLink(context.Background(), ts.dashboard(), p, linkOpts{ClientID: "cid_x"}, &out, "json", ""); err != nil {
		t.Fatalf("runConfigLink: %v", err)
	}
	active, _ := p.ActiveConfigName()
	cfg, _ := p.ReadConfig(active)
	if cfg.Dashboard.AppURL != "https://old.example" || cfg.Dashboard.Embed == nil {
		t.Errorf("dashboard = %+v, want the app's URLs and embed", cfg.Dashboard)
	}
}

// Create mode fetches the template first: when the platform cannot serve it,
// no app is created, so rerunning with the same name does not hit "app already
// exists".
func TestRunInit_TemplateUnavailableCreatesNoApp(t *testing.T) {
	ts := newTypeServer(t, "", app.AppTypeExtensionOnly, "")
	p, _ := project.Open(t.TempDir())
	var out, errOut bytes.Buffer
	o := initOpts{Create: true, Name: "My App", AppType: app.AppTypeExtensionOnly}
	if err := runInit(context.Background(), ts.dashboard(), p, o, &out, &errOut, "json", ""); err == nil {
		t.Fatal("runInit succeeded without a template")
	}
	if ts.createBody != nil {
		t.Errorf("an app was created although the template is unavailable: %v", ts.createBody)
	}
	if ts.template != "app_extension_only" {
		t.Errorf("template_type = %q, want app_extension_only", ts.template)
	}
}

func mustOpen(t *testing.T, dir string) *project.Project {
	t.Helper()
	p, err := project.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInit_OffTTY_TypeFlag(t *testing.T) {
	tmpl := makeTemplateRepo(t)
	root := t.TempDir()
	t.Chdir(root)
	ts := newTypeServer(t, tmpl, app.AppTypeExtensionOnly, "")
	f, out, errOut := initFactory(t, ts.URL)
	if err := runInitOffTTY(t, f, out, errOut, "--name", "My App", "--type", "extension-only"); err != nil {
		t.Fatalf("app init: %v\nstderr: %s", err, errOut.String())
	}
	if ts.createBody["app_type"] != app.AppTypeExtensionOnly || ts.template != "app_extension_only" {
		t.Errorf("create body = %v, template = %q; want extension-only", ts.createBody, ts.template)
	}
}

func TestInit_OffTTY_InvalidTypeRejectedBeforeAnyRequest(t *testing.T) {
	ts := newTypeServer(t, "", "", "")
	t.Chdir(t.TempDir())
	f, out, errOut := initFactory(t, ts.URL)
	err := runInitOffTTY(t, f, out, errOut, "--name", "My App", "--type", "nope")
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Code != output.ExitValidation {
		t.Fatalf("err = %v, want a validation error", err)
	}
	if ts.createBody != nil || ts.template != "" {
		t.Errorf("an invalid --type must not create an app or fetch a template")
	}
}
