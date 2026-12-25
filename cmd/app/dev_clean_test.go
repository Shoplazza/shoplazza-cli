package appcmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestDevClean_Registered(t *testing.T) {
	dev := newCmdDev(&cmdutil.Factory{})
	clean, _, err := dev.Find([]string{"clean"})
	if err != nil || clean.Name() != "clean" {
		t.Fatalf("app dev clean not registered: %v", err)
	}
	for _, name := range []string{"path", "config"} {
		if clean.Flags().Lookup(name) == nil {
			t.Errorf("missing flag --%s", name)
		}
	}
	if clean.PreRunE == nil {
		t.Error("expected PreRunE (requireLogin) to be set")
	}
}

func TestDevClean_RunE_NotAProjectErrors(t *testing.T) {
	cmd := newCmdDevClean(&cmdutil.Factory{})
	if err := cmd.Flags().Set("path", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err == nil {
		t.Fatal("expected an error when --path is not an app project")
	}
}

func TestPrintDevClean_AllCleaned(t *testing.T) {
	res := app.DevCleanResp{Extensions: []app.DevCleanExtension{
		{ExtensionName: "upsell", Result: app.DevCleanRemoved},
		{ExtensionName: "theme", Result: app.DevCleanSkipped},
		{ExtensionName: "fn", Result: app.DevCleanRestored},
	}}
	var stdout bytes.Buffer
	if err := printDevClean(&stdout, res, output.FormatJSON); err != nil {
		t.Fatalf("printDevClean: %v", err)
	}
	var env struct {
		OK   bool             `json:"ok"`
		Data app.DevCleanResp `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if !env.OK || !reflect.DeepEqual(env.Data, res) {
		t.Errorf("envelope = %+v, want ok with %+v", env, res)
	}
}

func TestPrintDevClean_FailureOnlyInErrorEnvelope(t *testing.T) {
	res := app.DevCleanResp{Installed: true, Extensions: []app.DevCleanExtension{
		{ExtensionName: "upsell", ExtensionType: "checkout", Result: app.DevCleanRemoved},
		{ExtensionName: "fn", ExtensionType: "function", Result: app.DevCleanFailed, Message: "down"},
		{ExtensionName: "fn2", ExtensionType: "function", Result: app.DevCleanFailed},
	}}
	for _, format := range []string{output.FormatJSON, output.FormatPretty} {
		t.Run(format, func(t *testing.T) {
			var stdout bytes.Buffer
			err := printDevClean(&stdout, res, format)
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty on failure", stdout.String())
			}
			var exitErr *output.ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != output.ExitAPI {
				t.Fatalf("err = %#v, want an API ExitError", err)
			}
			var stderr bytes.Buffer
			output.WriteErrorEnvelope(&stderr, exitErr)
			var env struct {
				OK    bool `json:"ok"`
				Error struct {
					Message    string                  `json:"message"`
					Installed  bool                    `json:"installed"`
					Extensions []app.DevCleanExtension `json:"extensions"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &env); err != nil {
				t.Fatalf("error envelope is not JSON: %v", err)
			}
			if env.OK || !env.Error.Installed || !reflect.DeepEqual(env.Error.Extensions, res.Extensions) {
				t.Errorf("envelope = %+v, want ok:false with every extension's result", env)
			}
			if want := "could not clean 2 extension(s): fn (function): down; fn2 (function)"; env.Error.Message != want {
				t.Errorf("message = %q, want %q", env.Error.Message, want)
			}
		})
	}
}
