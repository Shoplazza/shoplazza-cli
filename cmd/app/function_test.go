package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	input := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(input, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, newCmd := range []func(*cmdutil.Factory) *cobra.Command{newCmdFunctionCompile, newCmdFunctionRun, newCmdFunctionRelease} {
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
	t.Setenv("SHOPLAZZA_ACCESS_TOKEN", "")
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

func TestNextPatchVersion(t *testing.T) {
	cases := map[string]string{
		"1.0.0": "1.0.1",
		"1.0.9": "1.0.10",
		"2.3.4": "2.3.5",
		"7":     "8",
		"":      "1.0.0", // empty → seed
		"1.0.x": "1.0.0", // non-numeric tail → seed
	}
	for in, want := range cases {
		if got := nextPatchVersion(in); got != want {
			t.Errorf("nextPatchVersion(%q) = %q, want %q", in, got, want)
		}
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
	for _, sub := range []string{"compile", "run", "release", "list"} {
		if !strings.Contains(out, sub) {
			t.Errorf("expected %q in `app function --help`, got:\n%s", sub, out)
		}
	}
}

func TestRegisterFunctionVersion_PartialDeploy(t *testing.T) {
	cases := []struct {
		name        string
		noRelease   bool
		wantRelease any // nil = key absent
	}{
		{"default releases", false, nil},
		{"no-release registers only", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var body map[string]any
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&body)
				writeData(w, map[string]any{"version": "1.4.0", "released": !tc.noRelease})
			})
			fn := app.NewFunctionExtension("fn_1", "discount", "1.0.3", "88", `{"q":1}`)
			resp, unavailable, ex := registerFunctionVersion(context.Background(), d, "p1", "cid_1", "365580", "1.4.0", fn, tc.noRelease)
			if ex != nil || unavailable {
				t.Fatalf("registerFunctionVersion: %v", ex)
			}
			if gotPath != "/api/cli/v2/partners/p1/apps/cid_1/deploy" {
				t.Fatalf("path = %s, want /deploy", gotPath)
			}
			if body["partial"] != true {
				t.Fatalf("partial = %#v, want true", body["partial"])
			}
			got, present := body["release"]
			if (tc.wantRelease == nil && present) || (tc.wantRelease != nil && got != tc.wantRelease) {
				t.Fatalf("release = %#v (present=%v), want %#v", got, present, tc.wantRelease)
			}
			appBody, _ := body["app"].(map[string]any)
			exts, _ := appBody["extensions"].([]any)
			if appBody["version"] != "1.4.0" || len(exts) != 1 {
				t.Fatalf("app payload = %v, want version 1.4.0 with only the function", appBody)
			}
			e := exts[0].(map[string]any)
			if e["extension_id"] != "fn_1" || e["extension_name"] != "discount" || e["extension_type"] != "function" ||
				e["extension_version"] != "1.0.3" || e["extension_version_id"] != "88" || e["input_query"] != `{"q":1}` {
				t.Fatalf("function entry = %v", e)
			}
			if resp.Released == nil || *resp.Released == tc.noRelease {
				t.Fatalf("released = %v", resp.Released)
			}
		})
	}
}

func TestWithFunction(t *testing.T) {
	live := []app.Extension{
		{ExtensionType: "checkout", ExtensionName: "upsell", ExtensionVersion: "1.0.3"},
		{ExtensionType: "function", ExtensionName: "discount", ExtensionVersion: "1.0.2"},
	}
	cases := []struct {
		name    string
		fn      app.Extension
		wantLen int
		wantVer string
	}{
		{"replaces the live function", app.Extension{ExtensionType: "function", ExtensionName: "discount", ExtensionVersion: "1.0.3"}, 2, "1.0.3"},
		{"appends a new function", app.Extension{ExtensionType: "function", ExtensionName: "shipping", ExtensionVersion: "1.0.0"}, 3, "1.0.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := withFunction(live, tc.fn)
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tc.wantLen)
			}
			found := false
			for _, e := range got {
				if e.ExtensionName == tc.fn.ExtensionName && e.ExtensionVersion == tc.wantVer {
					found = true
				}
			}
			if !found || live[1].ExtensionVersion != "1.0.2" {
				t.Fatalf("got %+v; live must stay unchanged", got)
			}
		})
	}
}

func TestFunctionRelease_NoReleaseFlag(t *testing.T) {
	if newCmdFunctionRelease(&cmdutil.Factory{}).Flags().Lookup("no-release") == nil {
		t.Fatal("missing --no-release")
	}
}

// TestRegisterFunctionVersion_PartialReleaseUnavailable: an app without
// versioned releases answers 400 PartialReleaseUnavailable; that is a fallback
// to the old draft-only behavior, not a failure. Other errors still fail.
func TestRegisterFunctionVersion_PartialReleaseUnavailable(t *testing.T) {
	cases := []struct {
		name            string
		status          int
		body            string
		wantUnavailable bool
		wantErr         bool
	}{
		{"unavailable code falls back", 400, `{"code":"InvalidParameter.PartialReleaseUnavailable","message":"partial release is not enabled"}`, true, false},
		{"other 400 code fails", 400, `{"code":"InvalidParameter","message":"bad version"}`, false, true},
		{"same code on another status fails", 409, `{"code":"InvalidParameter.PartialReleaseUnavailable"}`, false, true},
		{"non-JSON 400 fails", 400, `bad request`, false, true},
		{"500 fails", 500, `{"message":"boom"}`, false, true},
		{"older server ignoring partial fails", 200, `{"code":"Success","data":{"version":"1.4.0"}}`, false, true},
		{"older server empty object fails", 200, `{"code":"Success","data":{}}`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			fn := app.NewFunctionExtension("fn_1", "discount", "1.0.3", "88", "")
			_, unavailable, ex := registerFunctionVersion(context.Background(), d, "p1", "cid_1", "1", "1.4.0", fn, false)
			if unavailable != tc.wantUnavailable || (ex != nil) != tc.wantErr {
				t.Fatalf("unavailable = %v, err = %v; want unavailable %v, err %v", unavailable, ex, tc.wantUnavailable, tc.wantErr)
			}
			if ex != nil && ex.Code == 0 {
				t.Fatalf("a real failure must exit non-zero, got %v", ex)
			}
		})
	}
	if !strings.Contains(partialReleaseUnavailableNotice, "draft") {
		t.Fatalf("notice must say only a draft version was created: %q", partialReleaseUnavailableNotice)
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

func TestWithRegisterHint(t *testing.T) {
	cases := []struct {
		name     string
		ex       *output.ExitError
		wantHint []string
	}{
		{"no server hint", output.ErrHTTP(500, `{"message":"boom"}`, ""),
			[]string{`function "discount" version 1.0.3 was created`, "app deploy", "app release"}},
		{"keeps the server hint", output.ErrHTTP(409, `{"code":"Conflict","message":"busy","hint":"wait"}`, ""),
			[]string{"wait; ", "app deploy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := withRegisterHint(tc.ex, "discount", "1.0.3")
			for _, want := range tc.wantHint {
				if !strings.Contains(got.Detail.Hint, want) {
					t.Errorf("hint %q lacks %q", got.Detail.Hint, want)
				}
			}
		})
	}
	if ex := withRegisterHint(&output.ExitError{Code: output.ExitAPI}, "x", "1"); ex.Detail != nil {
		t.Fatal("an error without detail is returned as is")
	}
}
