package appcmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/fnrun"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/fnrun/fnruntest"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/javy"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func writeTemp(t *testing.T, dir, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFunctionRun(t *testing.T) {
	dir := t.TempDir()
	echo := writeTemp(t, dir, "echo.wasm", fnruntest.Echo())
	exit1 := writeTemp(t, dir, "exit1.wasm", fnruntest.Exit(`{}`, 1))
	dynamic := writeTemp(t, dir, "dynamic.wasm", fnruntest.EnvImport())
	input := writeTemp(t, dir, "cart.json", []byte(`{"cart":{"line_items":[]}}`))
	notJSON := writeTemp(t, dir, "bad.json", []byte(`{cart`))
	cases := []struct {
		name        string
		args        []string
		stdin       string
		wantCode    int
		wantType    string
		wantSubtype string
		wantStdout  string
	}{
		{name: "echo via --wasm", args: []string{"--wasm", echo, "--input", input},
			wantStdout: `"line_items"`},
		{name: "input from stdin", args: []string{"--wasm", echo, "--input", "-"}, stdin: `{"a":1}`,
			wantStdout: `"fidelity"`},
		{name: "missing --input", args: []string{"--wasm", echo},
			wantCode: output.ExitValidation, wantType: output.TypeValidation, wantSubtype: "invalid_argument"},
		{name: "--name and --wasm together", args: []string{"--name", "fn", "--wasm", echo, "--input", input},
			wantCode: output.ExitValidation, wantType: output.TypeValidation, wantSubtype: "invalid_argument"},
		{name: "input is not JSON", args: []string{"--wasm", echo, "--input", notJSON},
			wantCode: output.ExitValidation, wantType: output.TypeValidation, wantSubtype: "invalid_argument"},
		{name: "wasm does not exist", args: []string{"--wasm", filepath.Join(dir, "nope.wasm"), "--input", input},
			wantCode: output.ExitValidation, wantType: output.TypeValidation, wantSubtype: "invalid_argument"},
		{name: "dynamic module", args: []string{"--wasm", dynamic, "--input", input},
			wantCode: output.ExitValidation, wantType: output.TypeValidation, wantSubtype: "unsupported_import"},
		{name: "non-zero exit is a function error", args: []string{"--wasm", exit1, "--input", input},
			wantCode: output.ExitAPI, wantType: output.TypeFunction, wantSubtype: "function_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newCmdFunctionRun(&cmdutil.Factory{})
			cmd.SilenceUsage = true // the root command sets it in the real CLI
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetIn(strings.NewReader(tc.stdin))
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if tc.wantCode == 0 {
				if err != nil {
					t.Fatalf("run: %v", err)
				}
				if !strings.Contains(out.String(), tc.wantStdout) {
					t.Fatalf("stdout %q lacks %q", out.String(), tc.wantStdout)
				}
				return
			}
			var ee *output.ExitError
			if !errors.As(err, &ee) || ee.Code != tc.wantCode || ee.Detail == nil ||
				ee.Detail.Type != tc.wantType || ee.Detail.Subtype != tc.wantSubtype {
				t.Fatalf("want exit %d %s/%s, got %v (%+v)", tc.wantCode, tc.wantType, tc.wantSubtype, err, ee)
			}
			if out.Len() != 0 {
				t.Errorf("stdout must stay empty on failure, got %q", out.String())
			}
			if tc.wantType == output.TypeFunction && ee.Detail.Extra["online"] == "" {
				t.Errorf("function error must say what happens online: %+v", ee.Detail.Extra)
			}
		})
	}
}

// runFunctionCmd executes `app function run` with args and returns stdout and
// the error.
func runFunctionCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newCmdFunctionRun(&cmdutil.Factory{})
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestFunctionRun_ArgumentErrors(t *testing.T) {
	dir := t.TempDir()
	input := writeTemp(t, dir, "cart.json", []byte(`{}`))
	big := writeTemp(t, dir, "big.wasm", make([]byte, fnrun.BinaryLimitKB*1024+1))
	cases := []struct {
		name        string
		args        []string
		wantCode    int
		wantSubtype string
		wantMsg     string
		wantOnline  bool
	}{
		{name: "neither --name nor --wasm (non-interactive)", args: []string{"--input", input},
			wantCode: output.ExitValidation, wantMsg: "name"},
		{name: "--name with a path is rejected before any file I/O", args: []string{"--name", "../escape", "--input", input},
			wantCode: output.ExitValidation, wantMsg: "invalid --name"},
		{name: "--name .. is rejected", args: []string{"--name", "..", "--input", input},
			wantCode: output.ExitValidation, wantMsg: "invalid --name"},
		{name: "--input does not exist", args: []string{"--wasm", big, "--input", filepath.Join(dir, "nope.json")},
			wantCode: output.ExitValidation, wantSubtype: fnrun.KindInvalidArgument, wantMsg: "cannot read --input"},
		{name: "wasm over the upload limit says what online does", args: []string{"--wasm", big, "--input", input},
			wantCode: output.ExitValidation, wantSubtype: fnrun.KindWasmTooLarge, wantMsg: "upload limit", wantOnline: true},
		{name: "--name outside a project", args: []string{"--name", "fn", "--input", input, "--path", dir},
			wantCode: output.ExitValidation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runFunctionCmd(t, tc.args...)
			var ee *output.ExitError
			if !errors.As(err, &ee) || ee.Code != tc.wantCode {
				t.Fatalf("want exit %d, got %v", tc.wantCode, err)
			}
			if tc.wantSubtype != "" && (ee.Detail == nil || ee.Detail.Subtype != tc.wantSubtype) {
				t.Fatalf("subtype = %+v, want %q", ee.Detail, tc.wantSubtype)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("error %q lacks %q", err.Error(), tc.wantMsg)
			}
			if tc.wantOnline && ee.Detail.Extra["online"] == nil {
				t.Fatalf("validation error must carry the online outcome: %+v", ee.Detail.Extra)
			}
			if out != "" {
				t.Fatalf("stdout must stay empty on failure, got %q", out)
			}
		})
	}
}

// TestFunctionRun_CompilesByName runs --name end to end against a cached fake
// javy that "compiles" by copying a prebuilt echo module.
func TestFunctionRun_CompilesByName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake javy is a shell script")
	}
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	echo := writeTemp(t, t.TempDir(), "echo.wasm", fnruntest.Echo())
	binDir := filepath.Join(cacheDir, "shoplazza-cli", "bin", "javy-"+javy.Spec().Version)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// javy build <entry> -o <out>
	script := "#!/bin/sh\ncp '" + echo + "' \"$4\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "javy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "shoplazza.app.toml"), []byte("client_id = \"cid_1\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeEntry := func(name string) {
		src := filepath.Join(root, "extensions", name, "src")
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		writeTemp(t, src, "index.js", []byte("export default i => i"))
	}
	writeEntry("discount")
	input := writeTemp(t, t.TempDir(), "cart.json", []byte(`{"cart":{"id":12345678901234567890}}`))

	out, err := runFunctionCmd(t, "--name", "discount", "--input", input, "--path", root)
	if err != nil {
		t.Fatalf("run --name: %v", err)
	}
	if !strings.Contains(out, `12345678901234567890`) || !strings.Contains(out, `"fidelity"`) {
		t.Fatalf("stdout = %s", out)
	}
	if m, _ := filepath.Glob(filepath.Join(root, "app-deploy", "discount.*.wasm")); len(m) != 1 {
		t.Fatalf("compiled wasm not written to app-deploy/: %v", m)
	}

	_, err = runFunctionCmd(t, "--name", "missing", "--input", input, "--path", root)
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Code != output.ExitValidation || !strings.Contains(err.Error(), "function entry not found") {
		t.Fatalf("missing extension: got %v", err)
	}
}

func TestRunFunction_CallerStops(t *testing.T) {
	spin := fnruntest.Spin()
	t.Run("Ctrl-C is a cancel, not a function failure", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		err := runFunction(ctx, functionRunInput{Wasm: spin, Input: []byte(`{}`), Timeout: 10 * time.Second}, &bytes.Buffer{}, "json")
		var ee *output.ExitError
		if !errors.As(err, &ee) || ee.Code != output.ExitCanceled {
			t.Fatalf("got %v, want a cancel", err)
		}
	})
	t.Run("a caller deadline is an internal error", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := runFunction(ctx, functionRunInput{Wasm: spin, Input: []byte(`{}`), Timeout: 10 * time.Second}, &bytes.Buffer{}, "json")
		var ee *output.ExitError
		if !errors.As(err, &ee) || ee.Code != output.ExitInternal {
			t.Fatalf("got %v, want an internal error", err)
		}
	})
}
