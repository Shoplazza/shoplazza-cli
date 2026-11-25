package appcmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/extbuild/fnrun/fnruntest"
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
