package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// recorder serves the Dashboard routes a test registers ("METHOD /path") and
// remembers every request; unregistered routes (e.g. the best-effort user-id
// backfill) answer 404.
type recorder struct {
	mu     sync.Mutex
	routes map[string]any
	reqs   []string
	// onBody, when set, sees every request body by route key.
	onBody func(key string, body []byte)
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	key := req.Method + " " + req.URL.Path
	r.mu.Lock()
	r.reqs = append(r.reqs, key)
	body, ok := r.routes[key]
	onBody := r.onBody
	r.mu.Unlock()
	if onBody != nil {
		b, _ := io.ReadAll(req.Body)
		onBody(key, b)
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeData(w, body)
}

func (r *recorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reqs...)
}

func (r *recorder) has(key string) bool {
	for _, k := range r.requests() {
		if k == key {
			return true
		}
	}
	return false
}

// releaseCmdEnv prepares a logged-in, non-interactive factory pointing at a
// fake Dashboard and an app project (client_id cid_1, partner p1) with one
// local checkout extension "upsell-banner" in extensions/upsell.
func releaseCmdEnv(t *testing.T, routes map[string]any) (*cmdutil.Factory, string, *recorder) {
	t.Helper()
	dir := seedLoginKeychain(t)
	rec := &recorder{routes: routes}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "shoplazza.app.toml"),
		[]byte("client_id = \"cid_1\"\npartner_id = \"p1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extDir := filepath.Join(root, "extensions", "upsell")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "shoplazza.extension.toml"),
		[]byte("name = \"upsell-banner\"\ntype = \"checkout\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	f := &cmdutil.Factory{
		IOStreams: cmdutil.IOStreams{Out: &bytes.Buffer{}, ErrOut: &bytes.Buffer{}},
		Config: core.CliConfig{
			Accounts:       []core.AccountConfig{{Name: "alice@co.com"}},
			CurrentProfile: "demo",
			Profiles:       []core.ProfileConfig{{Name: "demo", Account: "alice@co.com"}},
		},
		ConfigPath: filepath.Join(dir, "config.json"),
		AuthClient: client.New(srv.URL),
	}
	return f, root, rec
}

// runCmd sets flags and runs cmd's RunE (PreRunE's login check is covered
// elsewhere), returning stdout, stderr and the error.
func runCmd(t *testing.T, cmd *cobra.Command, flags map[string]string, args ...string) (string, string, error) {
	t.Helper()
	for k, v := range flags {
		if err := cmd.Flags().Set(k, v); err != nil {
			t.Fatalf("set --%s: %v", k, err)
		}
	}
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetContext(context.Background())
	err := cmd.RunE(cmd, args)
	return out.String(), errOut.String(), err
}

func subCmd(t *testing.T, parent *cobra.Command, name string) *cobra.Command {
	t.Helper()
	c, _, err := parent.Find([]string{name})
	if err != nil || c.Name() != name {
		t.Fatalf("missing subcommand %q", name)
	}
	return c
}

func TestReleaseCommands_RunE(t *testing.T) {
	succeeded := map[string]any{"release": releaseJSON("succeeded")}
	cases := []struct {
		name     string
		sub      string // "" = release itself
		args     []string
		flags    map[string]string
		routes   map[string]any
		wantReq  string
		wantOut  string
		wantCode int
	}{
		{name: "release creates the version release",
			flags:   map[string]string{"version": "1.3.0"},
			routes:  map[string]any{"POST " + releasesPath: succeeded},
			wantReq: "POST " + releasesPath, wantOut: `"status": "succeeded"`},
		{name: "status defaults to the latest release", sub: "status",
			routes:  map[string]any{"GET " + releasesPath: map[string]any{"releases": []any{releaseJSON("running")}}},
			wantReq: "GET " + releasesPath, wantOut: `"status": "running"`},
		{name: "status by id", sub: "status", args: []string{"742"},
			routes:  map[string]any{"GET " + releasesPath + "/742": succeeded},
			wantReq: "GET " + releasesPath + "/742", wantOut: `"id": "742"`},
		{name: "retry redoes the release", sub: "retry", args: []string{"742"},
			routes:  map[string]any{"POST " + releasesPath + "/742/retry": succeeded},
			wantReq: "POST " + releasesPath + "/742/retry", wantOut: `"status": "succeeded"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, root, rec := releaseCmdEnv(t, tc.routes)
			cmd := newCmdRelease(f)
			if tc.sub != "" {
				cmd = subCmd(t, cmd, tc.sub)
			}
			flags := map[string]string{"path": root}
			for k, v := range tc.flags {
				flags[k] = v
			}
			out, _, err := runCmd(t, cmd, flags, tc.args...)
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)", code, tc.wantCode, err)
			}
			if !rec.has(tc.wantReq) {
				t.Fatalf("requests = %v, want %q", rec.requests(), tc.wantReq)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Fatalf("stdout = %s, want %q", out, tc.wantOut)
			}
		})
	}
}

// A release outside an app project fails before any request.
func TestReleaseCommands_RunE_NoProject(t *testing.T) {
	f, _, rec := releaseCmdEnv(t, nil)
	for _, name := range []string{"", "status", "retry"} {
		cmd := newCmdRelease(f)
		flags := map[string]string{"path": t.TempDir(), "version": "1.3.0"}
		var args []string
		if name != "" {
			cmd = subCmd(t, cmd, name)
			delete(flags, "version")
			if name == "retry" {
				args = []string{"742"}
			}
		}
		_, _, err := runCmd(t, cmd, flags, args...)
		if code := exitCode(err); code != output.ExitValidation {
			t.Errorf("%q: exit = %d, want %d (err %v)", name, code, output.ExitValidation, err)
		}
	}
	if reqs := rec.requests(); len(reqs) != 0 {
		t.Fatalf("no request expected without a project, got %v", reqs)
	}
}

func TestExtensionLifecycleCommands_RunE(t *testing.T) {
	cases := []struct {
		name     string
		delete   bool
		badToml  bool // add an undecodable extensions/broken toml
		env      map[string]string
		flags    map[string]string
		routes   map[string]any
		wantReq  string
		wantOut  string
		wantErr  string
		wantCode int
	}{
		{name: "deactivate resolves the type from extensions/",
			flags:   map[string]string{"name": "upsell-banner", "yes": "true", "no-wait": "true"},
			routes:  map[string]any{"POST " + extensionsPath + "/checkout/upsell-banner/deactivate": map[string]any{"status": "deactivated"}},
			wantReq: "POST " + extensionsPath + "/checkout/upsell-banner/deactivate", wantOut: `"status": "deactivated"`},
		{name: "deactivate a non-local extension with --type",
			flags:   map[string]string{"name": "old", "type": "function", "yes": "true", "no-wait": "true"},
			routes:  map[string]any{"POST " + extensionsPath + "/function/old/deactivate": map[string]any{"status": "deactivated"}},
			wantReq: "POST " + extensionsPath + "/function/old/deactivate", wantOut: `"status": "deactivated"`},
		{name: "deactivate a non-local checkout_post_purchase extension with --type",
			flags:   map[string]string{"name": "upsell", "type": "checkout_post_purchase", "yes": "true", "no-wait": "true"},
			routes:  map[string]any{"POST " + extensionsPath + "/checkout_post_purchase/upsell/deactivate": map[string]any{"status": "deactivated"}},
			wantReq: "POST " + extensionsPath + "/checkout_post_purchase/upsell/deactivate", wantOut: `"status": "deactivated"`},
		{name: "delete a non-local checkout_post_purchase extension with --type", delete: true,
			flags:   map[string]string{"name": "upsell", "type": "checkout_post_purchase", "yes": "true"},
			routes:  map[string]any{"DELETE " + extensionsPath + "/checkout_post_purchase/upsell": map[string]any{"status": "deleted"}},
			wantReq: "DELETE " + extensionsPath + "/checkout_post_purchase/upsell", wantOut: `"status": "deleted"`},
		{name: "deactivate without --yes is refused non-interactively",
			flags:    map[string]string{"name": "upsell-banner"},
			wantCode: output.ExitValidation, wantErr: "needs confirmation"},
		{name: "deactivate an unknown name without --type",
			flags:    map[string]string{"name": "gone", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: `no local extension named "gone"`},
		{name: "delete warns that the local dir stays", delete: true,
			flags:   map[string]string{"name": "upsell-banner", "yes": "true"},
			routes:  map[string]any{"DELETE " + extensionsPath + "/checkout/upsell-banner": map[string]any{"status": "deleted"}},
			wantReq: "DELETE " + extensionsPath + "/checkout/upsell-banner", wantOut: `"status": "deleted"`},
		{name: "delete without --yes is refused non-interactively", delete: true,
			flags:    map[string]string{"name": "upsell-banner"},
			wantCode: output.ExitValidation, wantErr: "needs confirmation"},
		{name: "delete without --name is refused non-interactively", delete: true,
			flags:    map[string]string{"yes": "true"},
			wantCode: output.ExitValidation, wantErr: "--name"},
		{name: "deactivate without --name is refused non-interactively",
			flags:    map[string]string{"yes": "true"},
			wantCode: output.ExitValidation, wantErr: "--name"},
		{name: "delete rejects a path-like --name", delete: true,
			flags:    map[string]string{"name": "..", "type": "checkout", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: `invalid --name ".."`},
		{name: "deactivate rejects a path-like --name",
			flags:    map[string]string{"name": "a/b", "type": "checkout", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: `invalid --name "a/b"`},
		{name: "delete rejects an unknown --type", delete: true,
			flags:    map[string]string{"name": "old", "type": "widget", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: `invalid --type "widget"`},
		{name: "deactivate with an unknown profile stops before the server", env: map[string]string{"SHOPLAZZA_CLI_PROFILE": "nope"},
			flags:    map[string]string{"name": "upsell-banner", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: "profile nope not found"},
		{name: "delete with an unknown profile stops before the server", delete: true, env: map[string]string{"SHOPLAZZA_CLI_PROFILE": "nope"},
			flags:    map[string]string{"name": "upsell-banner", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: "profile nope not found"},
		{name: "deactivate reports a malformed extension toml", badToml: true,
			flags:    map[string]string{"name": "old", "type": "function", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: "extensions/broken/shoplazza.extension.toml is malformed"},
		{name: "delete reports a malformed extension toml", delete: true, badToml: true,
			flags:    map[string]string{"name": "old", "type": "function", "yes": "true"},
			wantCode: output.ExitValidation, wantErr: "extensions/broken/shoplazza.extension.toml is malformed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			f, root, rec := releaseCmdEnv(t, tc.routes)
			if tc.badToml {
				writeBrokenExtension(t, root)
			}
			cmd := newCmdExtensionDeactivate(f)
			if tc.delete {
				cmd = newCmdExtensionDelete(f)
			}
			flags := map[string]string{"path": root}
			for k, v := range tc.flags {
				flags[k] = v
			}
			out, _, err := runCmd(t, cmd, flags)
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)", code, tc.wantCode, err)
			}
			if tc.wantCode != 0 {
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				for _, r := range rec.requests() {
					if strings.Contains(r, extensionsPath) {
						t.Fatalf("no extension request expected on a refused run, got %v", rec.requests())
					}
				}
				return
			}
			if !rec.has(tc.wantReq) {
				t.Fatalf("requests = %v, want %q", rec.requests(), tc.wantReq)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Fatalf("stdout = %s, want %q", out, tc.wantOut)
			}
		})
	}
}

func TestLocalExtensionOptions(t *testing.T) {
	f, root, _ := releaseCmdEnv(t, nil)
	cmd := newCmdExtensionDelete(f)
	if err := cmd.Flags().Set("path", root); err != nil {
		t.Fatal(err)
	}
	opts, err := localExtensionOptions(context.Background(), cmd, f)
	if err != nil {
		t.Fatalf("localExtensionOptions: %v", err)
	}
	if len(opts) != 1 || opts[0].Value != "upsell-banner" || opts[0].Label != "checkout · upsell-banner" {
		b, _ := json.Marshal(opts)
		t.Fatalf("opts = %s", b)
	}

	// A broken extension toml degrades the picker to an error (manual entry).
	writeBrokenExtension(t, root)
	if _, err := localExtensionOptions(context.Background(), cmd, f); err == nil {
		t.Fatal("expected an error for an undecodable extension toml")
	}
}

// writeBrokenExtension adds extensions/broken with an undecodable toml.
func writeBrokenExtension(t *testing.T, root string) {
	t.Helper()
	bad := filepath.Join(root, "extensions", "broken")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "shoplazza.extension.toml"), []byte("name = \"oops\ntype =\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocalsAsExtensions(t *testing.T) {
	got := localsAsExtensions([]app.LocalExt{
		{Dir: "upsell", Name: "upsell-banner", Type: "checkout", ExtensionID: "e1", Version: "1.0.0"},
		{Dir: "disc", Name: "discount", Type: "function"},
	})
	want := []app.Extension{
		{ExtensionType: "checkout", ExtensionName: "upsell-banner"},
		{ExtensionType: "function", ExtensionName: "discount"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		// Only (type, name) matter to the preview; ids and versions are left out.
		if got[i] != want[i] {
			t.Errorf("[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestPreviewRelease_Errors: any source failing makes the preview fail (the
// caller then asks the plain question); nothing is invented.
func TestPreviewRelease_Errors(t *testing.T) {
	current := map[string]any{"versions": []any{map[string]any{"id": 2, "version": "1.2.0", "is_current": true}}}
	live := map[string]any{"extensions": []any{map[string]any{"extension_type": "checkout", "extension_name": "upsell"}}}
	notLive := []app.Extension{{ExtensionType: "function", ExtensionName: "discount"}}
	cases := []struct {
		name        string
		versionsErr bool
		liveErr     bool
		knownErr    bool
		target      func([]app.Extension) ([]app.Extension, error)
		wantErr     string
		wantOffline int // when no error
	}{
		{name: "versions call fails", versionsErr: true, wantErr: "500"},
		{name: "live extensions call fails", liveErr: true, wantErr: "500"},
		{name: "target fails", target: func([]app.Extension) ([]app.Extension, error) { return nil, errTarget }, wantErr: "boom"},
		{name: "fallback extension list fails",
			target:   func([]app.Extension) ([]app.Extension, error) { return notLive, nil },
			knownErr: true, wantErr: "500"},
		{name: "nothing new skips resolve and fallback",
			target:      func([]app.Extension) ([]app.Extension, error) { return nil, nil },
			wantOffline: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resolved, knownGet bool
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/extensions/resolve"):
					resolved = true
					w.WriteHeader(http.StatusNotFound)
				case strings.HasSuffix(r.URL.Path, "/versions"):
					if tc.versionsErr {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					writeData(w, current)
				case strings.HasSuffix(r.URL.Path, "/extension_versions"):
					if r.URL.Query().Get("app_version") == "" {
						knownGet = true
						if tc.knownErr {
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						writeData(w, map[string]any{"extensions": []any{}})
						return
					}
					if tc.liveErr {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					writeData(w, live)
				}
			})
			target := tc.target
			if target == nil {
				target = func([]app.Extension) ([]app.Extension, error) { return nil, nil }
			}
			plan, err := previewRelease(context.Background(), releaseTarget{d: d, pid: "p1", cid: "cid_1"}, target, io.Discard)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("previewRelease: %v", err)
			}
			if len(plan.Online) != 0 || len(plan.Offline) != tc.wantOffline {
				t.Fatalf("plan = %+v, want %d offline", plan, tc.wantOffline)
			}
			if resolved || knownGet {
				t.Fatalf("resolve=%v fallback=%v, want neither without new extensions", resolved, knownGet)
			}
		})
	}
}

var errTarget = errors.New("boom")

// TestCurrentVersion_Pages follows has_more until a version is current; no
// current version is an error that says whether the scan ran out.
func TestCurrentVersion_Pages(t *testing.T) {
	notCurrent := []any{map[string]any{"version": "1.0.0"}}
	full := make([][]any, versionsMaxPages+1)
	for i := range full {
		full[i] = notCurrent
	}
	cases := []struct {
		name      string
		pages     [][]any
		want      string
		wantErr   string
		wantCalls int
	}{
		{name: "found on the second page", pages: [][]any{
			{map[string]any{"version": "1.3.0"}},
			{map[string]any{"version": "1.2.0", "is_current": true}},
		}, want: "1.2.0", wantCalls: 2},
		{name: "none current", pages: [][]any{notCurrent}, wantErr: "no released version", wantCalls: 1},
		{name: "beyond the scan limit", pages: full,
			wantErr: fmt.Sprintf("among the latest %d versions", versionsPageSize*versionsMaxPages), wantCalls: versionsMaxPages},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				page := tc.pages[calls]
				calls++
				writeData(w, map[string]any{"versions": page, "has_more": calls < len(tc.pages)})
			})
			got, err := currentVersion(context.Background(), releaseTarget{d: d, pid: "p1", cid: "cid_1"})
			if calls != tc.wantCalls || got != tc.want {
				t.Fatalf("got %q after %d calls; want %q after %d", got, calls, tc.want, tc.wantCalls)
			}
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

// TestPreviewStoreID: the release preview takes the current store's id the
// way deploy does, and only warns when there is none.
func TestPreviewStoreID(t *testing.T) {
	cases := []struct {
		name     string
		profile  core.ProfileConfig
		want     string
		wantWarn string
	}{
		{name: "profile store id", profile: core.ProfileConfig{Name: "demo", StoreDomain: "s.myshoplaza.com", StoreID: "365580"}, want: "365580"},
		{name: "no current store warns", profile: core.ProfileConfig{Name: "demo"}, wantWarn: "cannot resolve the current store"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &cmdutil.Factory{Config: core.CliConfig{CurrentProfile: "demo", Profiles: []core.ProfileConfig{tc.profile}},
				ConfigPath: filepath.Join(t.TempDir(), "config.json")}
			var warn bytes.Buffer
			if got := previewStoreID(context.Background(), f, nil, &warn); got != tc.want {
				t.Fatalf("store id = %q, want %q", got, tc.want)
			}
			if !strings.Contains(warn.String(), tc.wantWarn) || tc.wantWarn == "" && warn.Len() > 0 {
				t.Fatalf("warnings = %q, want %q", warn.String(), tc.wantWarn)
			}
		})
	}
}

// TestReleaseCommands_RunE_Failures: a failed lookup exits non-zero and prints
// nothing on stdout.
func TestReleaseCommands_RunE_Failures(t *testing.T) {
	cases := []struct {
		name     string
		sub      string
		args     []string
		flags    map[string]string
		env      map[string]string
		noPID    bool // drop partner_id from the app toml
		wantCode int
		wantMsg  string
		wantReqs int // -1 = do not check
	}{
		{name: "release needs --version", flags: map[string]string{}, wantCode: output.ExitValidation,
			wantMsg: "--version is required", wantReqs: 0},
		{name: "status: listing releases fails", sub: "status", wantCode: output.ExitAPI, wantReqs: -1},
		{name: "status by id: release not found", sub: "status", args: []string{"999"}, wantCode: output.ExitAPI, wantReqs: -1},
		{name: "retry: server refuses", sub: "retry", args: []string{"999"}, wantCode: output.ExitAPI, wantReqs: -1},
		{name: "unknown SHOPLAZZA_CLI_PROFILE stops before any request", sub: "status",
			env: map[string]string{"SHOPLAZZA_CLI_PROFILE": "nope"}, wantCode: output.ExitValidation,
			wantMsg: "profile nope not found", wantReqs: 0},
		{name: "partner id cannot be resolved", sub: "status", noPID: true, wantCode: output.ExitAPI, wantReqs: -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			f, root, rec := releaseCmdEnv(t, map[string]any{})
			if tc.noPID {
				if err := os.WriteFile(filepath.Join(root, "shoplazza.app.toml"), []byte("client_id = \"cid_1\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := newCmdRelease(f)
			if tc.sub != "" {
				cmd = subCmd(t, cmd, tc.sub)
			}
			flags := map[string]string{"path": root}
			for k, v := range tc.flags {
				flags[k] = v
			}
			out, _, err := runCmd(t, cmd, flags, tc.args...)
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)", code, tc.wantCode, err)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("error %q lacks %q", err, tc.wantMsg)
			}
			if out != "" {
				t.Fatalf("stdout must stay empty on failure, got %q", out)
			}
			if tc.wantReqs >= 0 && len(rec.requests()) != tc.wantReqs {
				t.Fatalf("requests = %v, want %d", rec.requests(), tc.wantReqs)
			}
		})
	}
}
