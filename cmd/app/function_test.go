package appcmd

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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

func TestFunctionRelease_PointsToDeploy(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	for _, args := range [][]string{
		{},
		{"--name", "fn"},
		{"--name", "fn", "--path", t.TempDir(), "--client-id", "cid", "--config", "staging", "--debug"},
	} {
		cmd := newCmdFunctionRelease(&cmdutil.Factory{AuthClient: client.New(srv.URL)})
		cmd.SetArgs(args)
		err := cmd.Execute()
		var ee *output.ExitError
		if !errors.As(err, &ee) || ee.Code != output.ExitValidation || ee.Detail == nil || !strings.Contains(ee.Detail.Hint, "shoplazza app deploy") {
			t.Errorf("release %v = %v, want a validation error whose hint names shoplazza app deploy", args, err)
		}
	}
	if hits != 0 {
		t.Errorf("release sent %d request(s)", hits)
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
	input := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(input, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, newCmd := range []func(*cmdutil.Factory) *cobra.Command{newCmdFunctionCompile, newCmdFunctionRun} {
		cmd := newCmd(&cmdutil.Factory{})
		args := []string{"--name", "../../etc", "--path", t.TempDir()}
		if cmd.Use == "run" {
			args = append(args, "--input", input)
		}
		cmd.SetArgs(args)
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
	for _, sub := range []string{"compile", "run", "release", "list", "shoplazza app deploy"} {
		if !strings.Contains(out, sub) {
			t.Errorf("expected %q in `app function --help`, got:\n%s", sub, out)
		}
	}
	if strings.Contains(out, "--extension") {
		t.Errorf("`app function --help` must not mention --extension:\n%s", out)
	}
	release := newCmdFunctionRelease(f)
	if release.Hidden || !strings.Contains(release.Short, "shoplazza app deploy") || !strings.Contains(release.Long, "shoplazza app deploy") {
		t.Errorf("release must stay listed and point to shoplazza app deploy: hidden=%v %q / %q", release.Hidden, release.Short, release.Long)
	}
}

func TestRequireExtensionName(t *testing.T) {
	cases := []struct {
		name    string
		wantErr bool
	}{
		{"my-function", false},
		{"", true},
		{".", true},
		{"..", true},
		{"a/b", true},
		{`a\b`, true},
		{"../x", true},
		{"/abs", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := requireExtensionName(tc.name)
			if (err != nil) != tc.wantErr {
				t.Fatalf("requireExtensionName(%q) = %v, wantErr %v", tc.name, err, tc.wantErr)
			}
			if err != nil && exitCode(err) != output.ExitValidation {
				t.Fatalf("want a validation error, got %v", err)
			}
		})
	}
}
