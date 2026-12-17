package appcmd

import (
	"bytes"
	"errors"
	"strings"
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

func TestDevCleanResult(t *testing.T) {
	tests := []struct {
		name     string
		res      app.DevCleanResp
		wantErr  bool
		wantWarn string
	}{
		{
			name: "all cleaned",
			res: app.DevCleanResp{Extensions: []app.DevCleanExtension{
				{ExtensionName: "upsell", Result: app.DevCleanRemoved},
				{ExtensionName: "theme", Result: app.DevCleanSkipped},
				{ExtensionName: "fn", Result: app.DevCleanRestored},
			}},
		},
		{
			name: "one failed",
			res: app.DevCleanResp{Extensions: []app.DevCleanExtension{
				{ExtensionName: "upsell", Result: app.DevCleanRemoved},
				{ExtensionName: "fn", ExtensionType: "function", Result: app.DevCleanFailed, Message: "down"},
			}},
			wantErr: true, wantWarn: "warning: fn (function): down",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := devCleanResult(&stderr, tt.res)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !strings.Contains(stderr.String(), tt.wantWarn) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantWarn)
			}
			var exitErr *output.ExitError
			if tt.wantErr && (!errors.As(err, &exitErr) || exitErr.Code != output.ExitAPI) {
				t.Errorf("err = %#v, want an API ExitError", err)
			}
		})
	}
}
