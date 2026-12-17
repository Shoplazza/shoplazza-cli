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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// makeThemeTemplateRepo builds a real local git repo holding the theme template
// layout, committed (git accepts a local path as a clone URL).
func makeThemeTemplateRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not in PATH")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	write := func(rel, body string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init")
	write("package.json", `{"name":"tmpl","version":"1.0.0"}`)
	write("shoplazza.extension.toml", "name = \"tmpl\"\ntype = \"theme\"\n")
	write("blocks/index-basic.liquid", "basic {{projectName}}\n")
	write("blocks/index-embed.liquid", "embed {{projectName}}\n")
	write("snippets/index.liquid", "snippet\n")
	write("snippets/index_css.liquid", "css\n")
	write("assets/index.css", ".x{}\n")
	write("locales/en-US.json", `{"label":"{{type}}"}`)
	write("locales/zh-CN.json", `{"label":"{{type}}"}`)
	run("add", ".")
	run("commit", "-m", "init")
	return dir
}

func themeDashboard(t *testing.T, tmplRepo string) *app.Dashboard {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success",
			"data": map[string]any{"template_type": "ext_thm", "https": tmplRepo}})
	}))
	t.Cleanup(srv.Close)
	return app.NewDashboard(client.New(srv.URL), "ptok")
}

func TestRunGenerateExtension_Theme(t *testing.T) {
	tmpl := makeThemeTemplateRepo(t)
	d := themeDashboard(t, tmpl)
	root := t.TempDir()

	var buf bytes.Buffer
	if err := runGenerateExtension(context.Background(), d, root, "theme", "mytheme", "embed", &buf, io.Discard, "json", ""); err != nil {
		t.Fatalf("runGenerateExtension: %v", err)
	}
	extDir := filepath.Join(root, project.ExtensionsDir, "mytheme")
	if _, err := os.Stat(filepath.Join(extDir, "blocks", "mytheme.liquid")); err != nil {
		t.Fatalf("scaffolded block missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(extDir, ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git should not exist, err=%v", err)
	}
}

// ── templateTypeFor ───────────────────────────────────────────────────────────

func TestTemplateTypeFor(t *testing.T) {
	cases := []struct {
		extType string
		want    string
		ok      bool
	}{
		{"theme", "ext_thm", true},
		{"checkout", "ext_co", true},
		{"function", "ext_func", true},
		{"checkout_post_purchase", "ext_post_purchase", true},
		{"post_purchase", "", false},
		{"unknown", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := templateTypeFor(c.extType)
		if got != c.want || ok != c.ok {
			t.Errorf("templateTypeFor(%q) = (%q, %v), want (%q, %v)", c.extType, got, ok, c.want, c.ok)
		}
	}
}

// ── runGenerateExtension validation ──────────────────────────────────────────

func TestRunGenerateExtension_Refusals(t *testing.T) {
	cases := []struct{ name, extType, extName, themeType string }{
		{"empty --name", "theme", "", "basic"},
		{"invalid extension type", "widget", "myext", ""},
		{"invalid --theme-type for a theme extension", "theme", "myext", "invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := runGenerateExtension(context.Background(), nil, t.TempDir(),
				c.extType, c.extName, c.themeType, nil, io.Discard, "json", "")
			if err == nil {
				t.Error("expected a refusal")
			}
		})
	}
}

// TestRunGenerateExtension_InvalidNameRejected: the extension name becomes a
// directory under extensions/ and a remote identifier, so anything outside the
// conservative slug pattern — path traversal in particular — is REJECTED with a
// validation error (never silently sanitized).
func TestRunGenerateExtension_InvalidNameRejected(t *testing.T) {
	for _, name := range []string{
		"../../x", "a/b", "..", "My Theme", "UPPER", ".hidden", "-leading", "name!",
	} {
		err := runGenerateExtension(context.Background(), nil, t.TempDir(), "theme", name, "basic", nil, io.Discard, "json", "")
		var ee *output.ExitError
		if !errors.As(err, &ee) || ee.Code != output.ExitValidation {
			t.Errorf("name %q: expected validation error, got %v", name, err)
		}
	}
}

func TestRunGenerateExtension_ValidNamePassesValidation(t *testing.T) {
	tmpl := makeThemeTemplateRepo(t)
	d := themeDashboard(t, tmpl)
	for _, name := range []string{"my-theme_2", "0kay"} {
		var buf bytes.Buffer
		if err := runGenerateExtension(context.Background(), d, t.TempDir(), "theme", name, "embed", &buf, io.Discard, "json", ""); err != nil {
			t.Errorf("name %q should be accepted: %v", name, err)
		}
	}
}

func TestRunGenerateExtension_DirExists_Validation(t *testing.T) {
	tmpl := makeThemeTemplateRepo(t)
	d := themeDashboard(t, tmpl)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, project.ExtensionsDir, "mytheme"), 0o755); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err := runGenerateExtension(context.Background(), d, root, "theme", "mytheme", "embed", &buf, io.Discard, "json", "")
	var ee *output.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("expected *output.ExitError, got %v", err)
	}
	if ee.Code != output.ExitValidation {
		t.Fatalf("expected validation exit code %d, got %d", output.ExitValidation, ee.Code)
	}
}

// A second checkout_post_purchase extension is refused before the template is fetched
// (nil Dashboard: any fetch would panic).
func TestRunGenerateExtension_SecondPostPurchaseRefused(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, project.ExtensionsDir, "upsell")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"shoplazza.extension.toml": "name = \"upsell\"\ntype = \"checkout_post_purchase\"\n",
		"src/should-redirect.js":   "export function shouldRedirect() {}\n",
		"src/index.js":             "x\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := runGenerateExtension(context.Background(), nil, root, "checkout_post_purchase", "another", "", nil, io.Discard, "json", "")
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Code != output.ExitValidation || !strings.Contains(ee.Error(), "only one checkout_post_purchase") {
		t.Fatalf("err = %v, want the one-per-app validation error", err)
	}
}
