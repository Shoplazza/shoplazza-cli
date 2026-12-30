package cmd

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/testenv"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/updatecheck"
)

func TestBuildNotice_OptOut(t *testing.T) {
	t.Setenv(EnvNoNotice, "1")
	if got := buildNotice(&updatecheck.Info{Current: "1.0.0", Latest: "2.0.0"}); got != nil {
		t.Errorf("opt-out must return nil, got %v", got)
	}
}

func TestBuildNotice_UpdateEntry(t *testing.T) {
	t.Setenv(EnvNoNotice, "") // ensure not opted out
	n := buildNotice(&updatecheck.Info{Current: "1.0.0", Latest: "2.0.0"})
	if n == nil {
		t.Fatal("expected a notice with an update entry")
	}
	up, ok := n["update"].(map[string]any)
	if !ok {
		t.Fatalf("expected update block, got %v", n["update"])
	}
	if up["latest"] != "2.0.0" || up["current"] != "1.0.0" {
		t.Errorf("update block = %v", up)
	}
}

// The skills entry nudges an install; a plugin install counts as one.
func TestBuildNotice_SkillsEntry(t *testing.T) {
	t.Setenv(EnvNoNotice, "")
	testenv.IsolateSkillsDir(t)
	n := buildNotice(nil)
	sk, ok := n["skills"].(map[string]any)
	if !ok || !strings.Contains(sk["message"].(string), "plugin") {
		t.Fatalf("expected a skills entry naming the plugin install, got %v", n)
	}
	testenv.SeedPluginSkill(t)
	if n := buildNotice(nil); n != nil {
		if _, ok := n["skills"]; ok {
			t.Errorf("a plugin install must silence the skills entry, got %v", n["skills"])
		}
	}
}

func TestBuildNotice_NilUpdate_NoUpdateEntry(t *testing.T) {
	t.Setenv(EnvNoNotice, "")
	n := buildNotice(nil)
	// n may still carry a skills entry depending on host state; it must never
	// carry an update entry when there's no pending update.
	if n != nil {
		if _, ok := n["update"]; ok {
			t.Errorf("no update entry expected, got %v", n["update"])
		}
	}
}

func TestUpdateLine(t *testing.T) {
	update := &updatecheck.Info{Current: "1.0.0", Latest: "2.0.0"}
	line := update.Message() + "\n"
	failed := errors.New("boom")
	for _, c := range []struct {
		name   string
		update *updatecheck.Info
		err    error
		tty    bool
		optOut string
		shown  bool
		want   string
	}{
		{name: "agent, output without the notice", update: update, want: line},
		{name: "agent, notice already in the envelope", update: update, shown: true},
		{name: "agent, error", update: update, err: failed},
		{name: "agent, opted out", update: update, optOut: "1"},
		{name: "agent, up to date"},
		{name: "terminal", update: update, tty: true, want: "\n" + line},
		{name: "terminal, notice already in the envelope", update: update, tty: true, shown: true, want: "\n" + line},
		{name: "terminal, error", update: update, tty: true, err: failed, want: "\n" + line},
		{name: "terminal, canceled", update: update, tty: true, err: output.ErrCanceled()},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvNoNotice, c.optOut)
			t.Cleanup(func() { output.SetNotice(nil) })
			output.SetNotice(map[string]any{"update": true})
			if c.shown {
				if err := output.PrintAPISuccess(io.Discard, nil, output.FormatJSON, ""); err != nil {
					t.Fatal(err)
				}
			}
			if got := updateLine(c.update, c.err, c.tty); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
