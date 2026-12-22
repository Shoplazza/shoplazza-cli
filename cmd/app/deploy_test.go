package appcmd

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdtest"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// TestDeploy_Flags asserts newCmdDeploy registers its flags and the login gate.
func TestDeploy_Flags(t *testing.T) {
	cmd := newCmdDeploy(&cmdutil.Factory{})
	for _, name := range []string{"path", "debug", "no-release"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("missing flag --%s", name)
		}
	}
	// --store-domain was removed: deploy targets the store of --profile or the current profile.
	if cmd.Flags().Lookup("store-domain") != nil {
		t.Error("flag --store-domain should have been removed (deploy targets the current store)")
	}
	if cmd.PreRunE == nil {
		t.Error("expected PreRunE (requireLogin) to be set")
	}
}

// TestDeploy_RunE_NotAProjectErrors drives RunE to its first step (openProject)
// and asserts it errors when --path is not an app project. No auth/network runs.
func TestDeploy_RunE_NotAProjectErrors(t *testing.T) {
	cmd := newCmdDeploy(&cmdutil.Factory{})
	if err := cmd.Flags().Set("path", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err == nil {
		t.Fatal("expected an error when --path is not an app project")
	}
}

const appPath = "/api/cli/v2/partners/p1/apps/cid_1"

// deployCmdEnv is releaseCmdEnv plus what deploy needs before it builds: the
// current profile bound to a store (with its id and a seeded store token) and
// the app secret + app token the partner-openapi client is minted from.
func deployCmdEnv(t *testing.T, routes map[string]any) (*cmdutil.Factory, string, *recorder) {
	t.Helper()
	base := map[string]any{
		"GET " + appPath: map[string]any{"app": map[string]any{"client_id": "cid_1", "secret": "sec"}},
		"POST /api/saiga/cli/auth/exchange/app-at": map[string]any{
			"access_token": "app_tok", "client_id": "cid_1", "at_expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
		"GET " + appPath + "/version/generate": map[string]any{"app_version": "1.4.0"},
	}
	for k, v := range routes {
		base[k] = v
	}
	f, root, rec := releaseCmdEnv(t, base)
	f.Config.Profiles[0].StoreDomain = "demo.myshoplazza.com"
	f.Config.Profiles[0].StoreID = "123"
	cmdtest.SeedProfileToken(t, internalauth.AuthDir(f.ConfigPath), "demo", "stok", time.Now().Add(time.Hour))
	return f, root, rec
}

func TestDeploy_RunE(t *testing.T) {
	cases := []struct {
		name       string
		flags      map[string]string
		dupName    bool // add a second checkout named like the first
		deployResp map[string]any
		wantCode   int
		wantMsg    string
		wantStderr string
		wantDeploy bool
		wantBody   string // substring of the /deploy request body
	}{
		{name: "duplicate extension names stop before anything is built", dupName: true,
			wantCode: output.ExitValidation, wantMsg: `checkout extension name "upsell-banner" is used by extensions/upsell and extensions/upsell2`},
		{name: "--no-release on a server without release support warns that it released",
			flags:      map[string]string{"no-release": "true"},
			deployResp: map[string]any{"version": "1.4.0"},
			wantStderr: "the server does not support --no-release", wantDeploy: true, wantBody: `"release":false`},
		{name: "a failed release fails the deploy and names the retry",
			deployResp: map[string]any{"version": "1.4.0", "released": true, "release": releaseJSON("failed")},
			wantCode:   output.ExitAPI, wantMsg: "release 742 of version 1.3.0 failed", wantDeploy: true},
		{name: "a released deploy prints the release",
			deployResp: map[string]any{"version": "1.4.0", "released": true, "release": releaseJSON("succeeded")},
			wantDeploy: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				bodyMu     sync.Mutex
				deployBody []byte
			)
			f, root, rec := deployCmdEnv(t, nil)
			// The locals are the env's checkout "upsell-banner"; drop it so the
			// deploy legs need no build toolchain, unless the case wants it.
			if !tc.dupName {
				if err := os.RemoveAll(filepath.Join(root, "extensions")); err != nil {
					t.Fatal(err)
				}
			} else {
				dup := filepath.Join(root, "extensions", "upsell2")
				if err := os.MkdirAll(dup, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dup, "shoplazza.extension.toml"),
					[]byte("name = \"upsell-banner\"\ntype = \"checkout\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.deployResp != nil {
				rec.mu.Lock()
				rec.routes["POST "+appPath+"/deploy"] = tc.deployResp
				rec.mu.Unlock()
				rec.onBody = func(key string, b []byte) {
					if key == "POST "+appPath+"/deploy" {
						bodyMu.Lock()
						deployBody = b
						bodyMu.Unlock()
					}
				}
			}
			flags := map[string]string{"path": root}
			for k, v := range tc.flags {
				flags[k] = v
			}
			out, errOut, err := runCmd(t, newCmdDeploy(f), flags)
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)\nrequests %v", code, tc.wantCode, err, rec.requests())
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("error %q lacks %q", err, tc.wantMsg)
			}
			if !strings.Contains(errOut, tc.wantStderr) {
				t.Fatalf("stderr %q lacks %q", errOut, tc.wantStderr)
			}
			if got := rec.has("POST " + appPath + "/deploy"); got != tc.wantDeploy {
				t.Fatalf("deploy called = %v, want %v: %v", got, tc.wantDeploy, rec.requests())
			}
			bodyMu.Lock()
			defer bodyMu.Unlock()
			if !strings.Contains(string(deployBody), tc.wantBody) {
				t.Fatalf("deploy body %s lacks %q", deployBody, tc.wantBody)
			}
			if tc.wantCode == 0 && !strings.Contains(out, `"version": "1.4.0"`) {
				t.Fatalf("stdout = %s", out)
			}
			if tc.wantCode != 0 && out != "" {
				t.Fatalf("stdout must stay empty on failure, got %q", out)
			}
		})
	}
}
