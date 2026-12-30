package output

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestNotice(t *testing.T) {
	body := map[string]any{"id": "1"}
	success := func(format, jq string) func(io.Writer) error {
		return func(w io.Writer) error { return PrintAPISuccess(w, body, format, jq) }
	}
	printBody := func(body any, format, jq string) func(io.Writer) error {
		return func(w io.Writer) error { return PrintBody(w, body, format, jq) }
	}
	dryRun := map[string]any{"dry_run": true, "request": map[string]any{"method": "GET"}}
	for _, c := range []struct {
		name  string
		write func(io.Writer) error
		want  bool
	}{
		{"success json", success(FormatJSON, ""), true},
		{"success jq", success(FormatJSON, ".data"), false},
		{"success pretty", success(FormatPretty, ""), false},
		{"success table", success(FormatTable, ""), false},
		{"success ndjson", success(FormatNDJSON, ""), false},
		{"success csv", success(FormatCSV, ""), false},
		{"dry-run json", printBody(dryRun, FormatJSON, ""), true},
		{"dry-run jq", printBody(dryRun, FormatJSON, ".request"), false},
		{"dry-run table", printBody(dryRun, FormatTable, ""), false},
		{"plain body", printBody(body, FormatJSON, ""), false},
		{"error", func(w io.Writer) error { WriteError(w, ErrValidation("bad"), FormatNDJSON); return nil }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(func() { SetNotice(nil) })
			for _, n := range []map[string]any{{"update": map[string]any{"latest": "2.0.0"}}, nil} {
				SetNotice(n)
				var buf bytes.Buffer
				if err := c.write(&buf); err != nil {
					t.Fatal(err)
				}
				want := c.want && n != nil
				if got := strings.Contains(buf.String(), `"_notice"`); got != want || NoticeShown() != want {
					t.Errorf("notice %v: in output = %v, NoticeShown = %v, want %v\n%s", n, got, NoticeShown(), want, buf.String())
				}
			}
			if _, ok := dryRun["_notice"]; ok {
				t.Error("the caller's body was modified")
			}
		})
	}
}
