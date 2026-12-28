package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	cmdauth "github.com/Shoplazza/shoplazza-cli/v2/cmd/auth"
	internalauth "github.com/Shoplazza/shoplazza-cli/v2/internal/auth"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/keychain"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/testenv"
)

func tempAuthFactory(t *testing.T, srvURL string) (*cmdutil.Factory, *bytes.Buffer) {
	t.Helper()
	dir := testenv.IsolateConfigDir(t)
	testenv.Unsetenv(t, "SHOPLAZZA_ACCESS_TOKEN")
	t.Setenv("SHOPLAZZA_UAT", "")
	out := &bytes.Buffer{}
	f := &cmdutil.Factory{
		IOStreams:  cmdutil.IOStreams{In: strings.NewReader(""), Out: out, ErrOut: io.Discard},
		ConfigPath: filepath.Join(dir, "config.json"),
		Config:     core.CliConfig{},
		Client:     client.New(srvURL),
		AuthClient: client.New(srvURL),
	}
	return f, out
}

func execAuth(t *testing.T, f *cmdutil.Factory, out *bytes.Buffer, args ...string) error {
	t.Helper()
	cmd := cmdauth.NewCmdAuth(f)
	cmd.SetOut(out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	cmd.SetContext(context.Background())
	return cmd.Execute()
}

func TestLogin_RejectsPositionalArg(t *testing.T) {
	f, out := tempAuthFactory(t, "http://unused")
	err := execAuth(t, f, out, "login", "my-store.com")
	if err == nil {
		t.Error("positional store-domain must be rejected (use --store-domain)")
	}
}

func TestLogin_NonInteractiveUAT_NoScopeRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/saiga/cli/auth/me" {
			json.NewEncoder(w).Encode(map[string]any{"account": "alice@example.com"})
			return
		}
		t.Errorf("unexpected path %s — UAT login must not create a session", r.URL.Path)
	}))
	defer srv.Close()

	f, out := tempAuthFactory(t, srv.URL)
	if err := execAuth(t, f, out, "login", "--uat", "uat_test"); err != nil {
		t.Fatalf("login --uat: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("output not JSON: %v\n%s", err, out.String())
	}
	if env["uat"] != "uat_test" {
		t.Errorf("expected uat echoed, got %v", env["uat"])
	}
}

// Logout with no session and no profiles is a no-op: it must not prompt (there's
// nothing to confirm) and reports already_logged_out.
func TestLogout_NothingToDo_NoConfirm(t *testing.T) {
	f, out := tempAuthFactory(t, "http://unused")
	if err := execAuth(t, f, out, "logout"); err != nil {
		t.Fatalf("logout on a fresh install: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("output not JSON: %v\n%s", err, out.String())
	}
	if env["ok"] != true || env["already_logged_out"] != true {
		t.Errorf("fresh-install logout = %v, want ok+already_logged_out", env)
	}
}

// Logout with a configured profile has state to clear, so already_logged_out is
// false (the human-only confirm is skipped here only because the test factory is
// non-interactive).
func TestLogout_WithProfile_HasState(t *testing.T) {
	f, out := tempAuthFactory(t, "http://unused")
	f.Config.Profiles = []core.ProfileConfig{{Name: "store1"}}
	if err := execAuth(t, f, out, "logout"); err != nil {
		t.Fatalf("logout with a profile: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("output not JSON: %v\n%s", err, out.String())
	}
	if env["already_logged_out"] != false {
		t.Errorf("logout with a profile: already_logged_out = %v, want false", env["already_logged_out"])
	}
}

func TestStatus_FreshInstall_LoggedInFalse(t *testing.T) {
	f, out := tempAuthFactory(t, "http://unused")
	if err := execAuth(t, f, out, "status"); err != nil {
		t.Fatalf("status: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("status output not JSON: %v\n%s", err, out.String())
	}
	if st["logged_in"] != false {
		t.Errorf("logged_in = %v, want false", st["logged_in"])
	}
	for _, removed := range []string{
		"refresh_available", "refresh_token_expires_at", "access_token_expires_at",
		"current_store", "store", "storeId", "tokenStatus", "tokenExpiry", "scopes",
		"profile", "store_domain", "store_id", "token_status",
	} {
		if _, ok := st[removed]; ok {
			t.Errorf("status must not emit removed key %q", removed)
		}
	}
	if rows, ok := st["profiles"].([]any); !ok || len(rows) != 0 {
		t.Errorf("profiles must be an empty array on fresh install, got %v", st["profiles"])
	}
	if _, ok := st["stores"]; ok {
		t.Error("stores must be omitted when the legacy map is empty")
	}
}

// storeATServer mocks the saiga endpoints a --uat store login hits: /me for the
// account, /exchange/store-at for the store token.
func storeATServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/saiga/cli/auth/me":
			json.NewEncoder(w).Encode(map[string]any{"account": "a@x.com"})
		case "/api/saiga/cli/auth/exchange/store-at":
			json.NewEncoder(w).Encode(map[string]any{"access_token": "at_x", "store_domain": "my-store.com", "at_expires_at": "2099-01-01T00:00:00Z"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
}

// Interactive store login (no --uat) must request scopes.
func TestLogin_StoreDomainRequiresScope(t *testing.T) {
	f, _ := tempAuthFactory(t, "http://unused")
	typ, err := execAuthErrType(t, f, "login", "--store-domain", "my-store.com")
	if err == nil || typ != output.TypeValidation {
		t.Errorf("expected type=validation when --store-domain set without scope, got type=%q err=%v", typ, err)
	}
}

// --uat store login is exempt: the store token inherits the UAT's account scopes.
// The login-time exchange must land under the profile key, ready to use.
func TestLogin_StoreDomainWithUAT_NoScopeOK(t *testing.T) {
	srv := storeATServer(t)
	defer srv.Close()
	f, out := tempAuthFactory(t, srv.URL)
	if err := execAuth(t, f, out, "login", "--store-domain", "my-store.com", "--uat", "uat_x"); err != nil {
		t.Fatalf("--uat store login should be exempt from the scope requirement: %v", err)
	}
	if tok, err := keychain.Get(keychain.ShoplazzaCliService, internalauth.ProfileStoreKey("my-store.com")); err != nil || tok != "at_x" {
		t.Errorf("login exchange must persist under the profile key, got tok=%q err=%v", tok, err)
	}
	meta, _ := internalauth.LoadProfileMeta(internalauth.AuthDir(f.ConfigPath), "my-store.com")
	if internalauth.TokenStatus(meta.ExpiresAt) != "valid" {
		t.Errorf("profile token_status after login = %q, want valid", internalauth.TokenStatus(meta.ExpiresAt))
	}
}

// SHOPLAZZA_UAT env (the non-flag form of --uat) is exempt too.
func TestLogin_StoreDomainWithEnvUAT_NoScopeOK(t *testing.T) {
	srv := storeATServer(t)
	defer srv.Close()
	f, out := tempAuthFactory(t, srv.URL)
	t.Setenv("SHOPLAZZA_UAT", "uat_env") // tempAuthFactory cleared it; override after.
	if err := execAuth(t, f, out, "login", "--store-domain", "my-store.com"); err != nil {
		t.Fatalf("env-UAT store login should be exempt from the scope requirement: %v", err)
	}
}

// Regression: an account-only login (no --store-domain) passing --scope must
// succeed. GrantedScopes is only populated by a store-token exchange
// (internal/auth/types.go: "account-level; mirror of store-AT passthrough"),
// so this path must never validate --scope against it.
func TestLogin_AccountOnly_WithScope_Succeeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/saiga/cli/auth/me" {
			json.NewEncoder(w).Encode(map[string]any{"account": "alice@example.com"})
			return
		}
		t.Errorf("unexpected path %s — account-only login must not exchange a store token", r.URL.Path)
	}))
	defer srv.Close()

	f, out := tempAuthFactory(t, srv.URL)
	if err := execAuth(t, f, out, "login", "--uat", "uat_test", "--scope", "read_product"); err != nil {
		t.Fatalf("account-only login with --scope should succeed: %v", err)
	}
}

// Regression: when login's store validation fails (StoreWarning set), no
// profile is created and CurrentProfile is left untouched — the rejected
// store must not become the active profile.
func TestLogin_StoreValidationFailed_NoProfileCreated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/saiga/cli/auth/sessions":
			json.NewEncoder(w).Encode(map[string]any{"session_id": "sess1", "authorize_url": "https://example.com/authorize"})
		case "/api/saiga/cli/auth/sessions/sess1/token":
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "uat": "uat_web", "account": "alice@example.com"})
		case "/api/saiga/cli/auth/exchange/store-at":
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"errors":["store not found: bad-store.com"]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	f, out := tempAuthFactory(t, srv.URL)
	if err := execAuth(t, f, out, "login", "--store-domain", "bad-store.com", "--scope", "read_product"); err != nil {
		t.Fatalf("login must still succeed when only the store validation fails: %v", err)
	}
	var env map[string]any
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("output not JSON: %v\n%s", err, out.String())
	}
	status, _ := env["status"].(map[string]any)
	if status["current_store"] != "" {
		t.Errorf("current_store must stay empty on failed store validation, got %v", status["current_store"])
	}

	cfg, err := core.LoadConfig(f.ConfigPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if len(cfg.Profiles) != 0 || cfg.CurrentProfile != "" {
		t.Fatalf("no profile should be created/activated for a rejected store, got profiles=%+v current=%q",
			cfg.Profiles, cfg.CurrentProfile)
	}
}

// Login's --scope check can only run AFTER manager.Login: granted scopes come
// back from the exchange, not known up front. This exercises that post-login
// validation path (storeArg != "" branch in cmd/auth/auth.go).
func TestLogin_StoreScopeNotGranted_Errors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/saiga/cli/auth/me":
			json.NewEncoder(w).Encode(map[string]any{"account": "a@x.com"})
		case "/api/saiga/cli/auth/exchange/store-at":
			json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at_x", "store_domain": "my-store.com",
				"at_expires_at":  "2099-01-01T00:00:00Z",
				"granted_scopes": []string{"read_product"},
			})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	f, _ := tempAuthFactory(t, srv.URL)
	typ, err := execAuthErrType(t, f, "login", "--store-domain", "my-store.com", "--uat", "uat_x", "--scope", "write_product")
	if err == nil || typ != output.TypeValidation {
		t.Errorf("expected type=validation for an out-of-grant --scope, got type=%q err=%v", typ, err)
	}
}

// TestLoginThenGate_StoreTokenReady is the "real login output → Gate input"
// seam that unit fixtures (which seed v2 keys directly) skipped. It reproduces
// BUG-01: `auth login` persisted the UAT under a v1 keychain key while the Gate
// reads the v2 account-namespaced key, so the first store command after login
// failed with "no UAT available". A real login must leave the Gate able to mint
// a store token for the profile it created.
func TestLoginThenGate_StoreTokenReady(t *testing.T) {
	store := "gate-store.myshoplaza.com"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/saiga/cli/auth/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"account": "alice@example.com", "user_id": "u-1"})
		case "/api/saiga/cli/auth/exchange/store-at":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": map[string]any{
				"access_token": "at-gate", "store_id": "100001", "store_domain": store,
				"granted_scopes": []string{"read_product"}, "at_expires_at": "2099-01-01T00:00:00Z",
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f, out := tempAuthFactory(t, srv.URL)
	if err := execAuth(t, f, out, "login", "--uat", "uat-abc", "--store-domain", store); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Reload the config login wrote and resolve the profile it created.
	cfg, err := core.LoadConfig(f.ConfigPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	p := cfg.Current()
	if p == nil {
		t.Fatalf("login did not create/select a profile: %+v", cfg)
	}

	// The Gate path a store command runs: mint/get the profile's store token.
	// This calls AccountUAT(profile.Account) under the hood — the exact read the
	// login write must line up with.
	mgr := internalauth.NewManager(cfg, f.ConfigPath, f.AuthClient)
	tok, err := mgr.AccessTokenReadyForProfile(context.Background(), f.ConfigPath, *p)
	if err != nil {
		t.Fatalf("gate could not ready a store token after login (BUG-01 namespace split): %v", err)
	}
	if tok == "" {
		t.Fatal("gate returned an empty store token")
	}
}

// newGrantStub serves the web login and records the scopes each one requests:
// like the real server, an authorization replaces the grant.
func newGrantStub(t *testing.T, grant *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/saiga/cli/auth/sessions":
			var req struct{ Scopes []string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode session request: %v", err)
			}
			*grant = req.Scopes
			json.NewEncoder(w).Encode(map[string]any{"session_id": "sess1", "authorize_url": "https://example.com/authorize"})
		case "/api/saiga/cli/auth/sessions/sess1/token":
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "uat": "uat_web", "account": "alice@example.com"})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
}

// TestLogin_MergeScopesWithoutStore_KeepsGrant: repeated top-ups without
// --store-domain keep the whole grant and reach only the profile in use.
func TestLogin_MergeScopesWithoutStore_KeepsGrant(t *testing.T) {
	var grant []string
	srv := newGrantStub(t, &grant)
	defer srv.Close()

	cases := []struct {
		name, envProfile   string
		wantMain, wantSide string
	}{
		{"current profile", "", "read_product read_order read_shop", "read_product"},
		{"profile from the environment", "side", "read_product", "read_product read_order read_shop"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, out := tempAuthFactory(t, srv.URL)
			t.Setenv("SHOPLAZZA_CLI_PROFILE", c.envProfile)
			f.Config = core.CliConfig{
				Accounts: []core.AccountConfig{{Name: "alice@example.com", GrantedScopes: []string{"read_product", "write_product"}}},
				Profiles: []core.ProfileConfig{ // "side" shares its store with "main"
					{Name: "main", Account: "alice@example.com", StoreDomain: "a.myshoplazza.com", Scopes: []string{"read_product"}},
					{Name: "side", Account: "alice@example.com", StoreDomain: "a.myshoplazza.com", Scopes: []string{"read_product"}},
					{Name: "full", Account: "alice@example.com", StoreDomain: "b.myshoplazza.com"},
				},
				CurrentProfile: "main", PreviousProfile: "full",
			}
			if err := core.SaveConfig(f.ConfigPath, f.Config); err != nil {
				t.Fatalf("save config: %v", err)
			}
			for _, scope := range []string{"read_order", "read_shop"} {
				if err := execAuth(t, f, out, "login", "--scope", scope, "--merge-scopes"); err != nil {
					t.Fatalf("login --scope %s: %v", scope, err)
				}
				cfg, err := core.LoadConfig(f.ConfigPath)
				if err != nil {
					t.Fatalf("load config: %v", err)
				}
				f.Config = cfg
			}

			const want = "read_shop read_order read_product write_product"
			if got := strings.Join(grant, " "); got != want {
				t.Errorf("server grant = %q, want %q", got, want)
			}
			if got := strings.Join(f.Config.Account().GrantedScopes, " "); got != want {
				t.Errorf("saved grant = %q, want %q", got, want)
			}
			for name, want := range map[string]string{"main": c.wantMain, "side": c.wantSide, "full": ""} {
				if got := strings.Join(f.Config.FindProfile(name).Scopes, " "); got != want {
					t.Errorf("profile %s scopes = %q, want %q", name, got, want)
				}
			}
			if f.Config.CurrentProfile != "main" || f.Config.PreviousProfile != "full" {
				t.Errorf("current/previous = %q/%q, want main/full", f.Config.CurrentProfile, f.Config.PreviousProfile)
			}
		})
	}
}

// TestLogin_MergeScopes_UnrecordedGrant: when the account's grant is not on
// record, the saved store tokens supply it, and a gap is reported.
func TestLogin_MergeScopes_UnrecordedGrant(t *testing.T) {
	var grant []string
	srv := newGrantStub(t, &grant)
	defer srv.Close()

	cases := []struct {
		name          string
		profileScopes []string
		tokenScopes   []string
		want          string
		wantWarning   bool
	}{
		{"unlimited profile", nil, []string{"read_product", "write_product"}, "read_order read_product write_product", false},
		{"limited profile", []string{"read_product"}, []string{"read_product"}, "read_order read_product", true},
		{"no store token", nil, nil, "read_order", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, out := tempAuthFactory(t, srv.URL)
			var errOut bytes.Buffer
			f.IOStreams.ErrOut = &errOut
			f.Config = core.CliConfig{
				Accounts:       []core.AccountConfig{{Name: "alice@example.com"}},
				Profiles:       []core.ProfileConfig{{Name: "main", Account: "alice@example.com", StoreDomain: "a.myshoplazza.com", Scopes: c.profileScopes}},
				CurrentProfile: "main",
			}
			if err := core.SaveConfig(f.ConfigPath, f.Config); err != nil {
				t.Fatalf("save config: %v", err)
			}
			if c.tokenScopes != nil {
				if err := internalauth.SaveProfileMeta(internalauth.AuthDir(f.ConfigPath), "main", internalauth.ProfileMeta{GrantedScopes: c.tokenScopes}); err != nil {
					t.Fatalf("save profile meta: %v", err)
				}
			}
			if err := execAuth(t, f, out, "login", "--scope", "read_order", "--merge-scopes"); err != nil {
				t.Fatalf("login: %v", err)
			}
			if got := strings.Join(grant, " "); got != c.want {
				t.Errorf("server grant = %q, want %q", got, c.want)
			}
			if got := strings.Contains(errOut.String(), "not fully on record"); got != c.wantWarning {
				t.Errorf("warned = %v, want %v:\n%s", got, c.wantWarning, errOut.String())
			}
		})
	}
}
