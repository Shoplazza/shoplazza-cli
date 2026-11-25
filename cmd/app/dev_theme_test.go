package appcmd

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/themedev"
)

func TestValidateLiveReloadPort(t *testing.T) {
	for _, c := range []struct {
		port int
		ok   bool
	}{{1023, false}, {1024, true}, {21648, true}, {65535, true}, {65536, false}, {0, false}} {
		ex := validateLiveReloadPort(c.port)
		if (ex == nil) != c.ok {
			t.Errorf("port %d: got %v, want ok=%v", c.port, ex, c.ok)
		}
		if ex != nil && ex.Code != output.ExitValidation {
			t.Errorf("port %d: exit %d, want validation", c.port, ex.Code)
		}
	}
}

func TestDevPreviewURL(t *testing.T) {
	cases := []struct{ theme, want string }{
		{"123", "https://dev.myshoplaza.com?preview_theme_id=123&ext_debug=tex_1&ext_livereload=21648"},
		{"", "https://dev.myshoplaza.com?preview_theme_id=<theme-id>&ext_debug=tex_1&ext_livereload=21648"},
	}
	for _, c := range cases {
		if got := devPreviewURL("dev.myshoplaza.com", c.theme, "tex_1", 21648); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestThemeDevTargets(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "extensions", "v1th", "theme-app"), 0o755); err != nil {
		t.Fatal(err)
	}
	locals := []app.LocalExt{
		{Dir: "v1th", Name: "old", Type: "theme"},
		{Dir: "flat", Name: "flat", Type: "theme"},
		{Dir: "co", Name: "co", Type: "checkout"},
	}
	exts := []app.DeployedExt{
		{ExtensionID: "t1", Name: "old", Type: "theme"},
		{ExtensionID: "t2", Name: "flat", Type: "theme"},
		{ExtensionID: "c1", Name: "co", Type: "checkout"},
	}
	got := themeDevTargets(root, locals, exts, nil, &bytes.Buffer{})
	if len(got) != 2 {
		t.Fatalf("targets = %+v, want the two theme extensions", got)
	}
	if got[0].SrcDir != filepath.Join(root, "extensions", "v1th", "theme-app") || got[0].ExtensionID != "t1" {
		t.Errorf("v1 layout should watch theme-app/: %+v", got[0])
	}
	if got[1].SrcDir != filepath.Join(root, "extensions", "flat") {
		t.Errorf("flat layout should watch the extension dir: %+v", got[1])
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// The session serves livereload.js and stops (watchers and server) cleanly;
// a busy port is a bind error; no theme target starts nothing.
func TestStartThemeDev(t *testing.T) {
	if s, err := startThemeDev(context.Background(), nil, 1, &bytes.Buffer{}); err != nil || s.lr != nil {
		t.Fatalf("no targets must start nothing: %+v %v", s, err)
	}

	src := t.TempDir()
	tg := []themedev.Target{{Name: "th", ExtensionID: "t1", SrcDir: src, Filter: themedev.NewFilter(&bytes.Buffer{}), Dedup: doc.NewDeduper()}}
	port := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := startThemeDev(ctx, tg, port, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/livereload.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("livereload.js status %d", resp.StatusCode)
	}

	_, bindErr := startThemeDev(ctx, tg, port, &bytes.Buffer{})
	var ee *output.ExitError
	if !errors.As(bindErr, &ee) || ee.Code != output.ExitNetwork {
		t.Fatalf("busy port: want network bind error, got %v", bindErr)
	}

	cancel()
	s.Stop()
	s.Stop() // idempotent
}
