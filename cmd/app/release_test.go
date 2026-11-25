package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const releasesPath = "/api/cli/v2/partners/p1/apps/cid_1/releases"

func writeData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
}

func releaseJSON(status string, items ...map[string]any) map[string]any {
	return map[string]any{"id": "742", "version": "1.3.0", "status": status, "items": items}
}

func TestRunReleaseCreateAndRetry(t *testing.T) {
	failed := map[string]any{"type": "theme", "handle": "banner", "status": "failed",
		"error": map[string]any{"code": "extension_publish_failed", "message": "not linked"}}
	binding := map[string]any{"type": "function", "handle": "discount", "status": "binding",
		"stores": map[string]any{"total": 1200, "succeeded": 300, "failed": 2}}
	cases := []struct {
		name       string
		retry      bool
		status     int
		body       any
		wantPath   string
		wantCode   int // 0 = success
		wantInMsg  string
		wantStdout string
		wantStderr string
	}{
		{name: "release succeeded", status: 200, body: map[string]any{"release": releaseJSON("succeeded")},
			wantPath: releasesPath, wantStdout: `"status": "succeeded"`},
		{name: "release still binding stores exits 0", status: 200, body: map[string]any{"release": releaseJSON("running", binding)},
			wantPath: releasesPath, wantStdout: `"total": 1200`, wantStderr: "app release status 742"},
		{name: "release in progress 409", status: 409,
			body:     map[string]any{"code": "Conflict.ReleaseInProgress", "message": "another release is running"},
			wantPath: releasesPath, wantCode: output.ExitAPI, wantInMsg: "another release is running"},
		{name: "partial_failed exits non-zero naming the extension", status: 200,
			body:     map[string]any{"release": releaseJSON("partial_failed", failed)},
			wantPath: releasesPath, wantCode: output.ExitAPI, wantInMsg: "theme banner (extension_publish_failed)"},
		{name: "retry succeeded", retry: true, status: 200, body: map[string]any{"release": releaseJSON("succeeded")},
			wantPath: releasesPath + "/742/retry", wantStdout: `"status": "succeeded"`},
		{name: "retry superseded 409", retry: true, status: 409,
			body:     map[string]any{"code": "Conflict.ReleaseSuperseded", "message": "a newer release exists"},
			wantPath: releasesPath + "/742/retry", wantCode: output.ExitAPI, wantInMsg: "a newer release exists"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotBody string
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.Method + " " + r.URL.Path
				var b bytes.Buffer
				_, _ = b.ReadFrom(r.Body)
				gotBody = b.String()
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(tc.body)
					return
				}
				writeData(w, tc.body)
			})
			tg := releaseTarget{d: d, pid: "p1", cid: "cid_1"}
			var out, errOut bytes.Buffer
			var err error
			if tc.retry {
				err = runReleaseRetry(context.Background(), tg, "742", &out, &errOut, "json")
			} else {
				err = runReleaseCreate(context.Background(), tg, "1.3.0", &out, &errOut, "json")
			}
			if gotPath != "POST "+tc.wantPath {
				t.Fatalf("request = %q, want POST %s", gotPath, tc.wantPath)
			}
			if !tc.retry && !strings.Contains(gotBody, `"version":"1.3.0"`) {
				t.Fatalf("create body = %q, want version", gotBody)
			}
			if tc.wantCode == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !strings.Contains(out.String(), tc.wantStdout) {
					t.Fatalf("stdout = %s, want %q", out.String(), tc.wantStdout)
				}
				if !strings.Contains(errOut.String(), tc.wantStderr) {
					t.Fatalf("stderr = %q, want %q", errOut.String(), tc.wantStderr)
				}
				return
			}
			var ee *output.ExitError
			if !errors.As(err, &ee) || ee.Code != tc.wantCode || !strings.Contains(ee.Error(), tc.wantInMsg) {
				t.Fatalf("err = %v, want code %d containing %q", err, tc.wantCode, tc.wantInMsg)
			}
			if out.Len() != 0 {
				t.Fatalf("stdout must stay empty on failure, got %s", out.String())
			}
		})
	}
}

func TestRunReleaseStatus(t *testing.T) {
	binding := map[string]any{"type": "function", "handle": "discount", "status": "binding",
		"stores": map[string]any{"total": 1200, "succeeded": 300, "failed": 2}}
	cases := []struct {
		name     string
		id       string
		releases []any
		wantReq  string
		wantOut  string
		wantErr  bool
	}{
		{name: "by id shows store progress", id: "742", wantReq: releasesPath + "/742", wantOut: `"failed": 2`},
		{name: "latest by default", releases: []any{releaseJSON("running", binding)}, wantReq: releasesPath + "?limit=1&offset=0", wantOut: `"succeeded": 300`},
		{name: "no releases yet", releases: []any{}, wantReq: releasesPath + "?limit=1&offset=0", wantErr: true},
		{name: "shows the release failure reason", releases: []any{map[string]any{"id": "9", "status": "failed",
			"error_code": "ScriptCheckFailed", "error_message": "script tag missing"}},
			wantReq: releasesPath + "?limit=1&offset=0", wantOut: `"error_message": "script tag missing"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotReq string
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				gotReq = r.URL.Path
				if r.URL.RawQuery != "" {
					gotReq += "?" + r.URL.RawQuery
				}
				if tc.id != "" {
					writeData(w, map[string]any{"release": releaseJSON("running", binding)})
					return
				}
				writeData(w, map[string]any{"releases": tc.releases, "has_more": false})
			})
			var out bytes.Buffer
			err := runReleaseStatus(context.Background(), releaseTarget{d: d, pid: "p1", cid: "cid_1"}, tc.id, &out, "json")
			if gotReq != tc.wantReq {
				t.Fatalf("request = %q, want %q", gotReq, tc.wantReq)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error when the app has no releases")
				}
				return
			}
			if err != nil || !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("err = %v, stdout = %s, want %q", err, out.String(), tc.wantOut)
			}
		})
	}
}

// TestPreviewRelease covers the confirmation data sources: /versions for the
// released version, extension_versions?app_version= for its extensions and
// extension_versions (no version) for every extension the app has.
func TestPreviewRelease(t *testing.T) {
	current := []any{map[string]any{"id": 2, "version": "1.2.0", "is_current": true}, map[string]any{"id": 1, "version": "1.1.0"}}
	cases := []struct {
		name         string
		versions     []any
		resolve      any // resolve "extensions"; nil = resolve answers 404
		wantErr      bool
		wantOnline   []string
		wantOffline  []string
		wantReonline bool // for function/discount
		wantKnownGet bool // fallback GET extension_versions (no version) issued
		wantWarn     string
	}{
		{
			name:         "old server without resolve falls back to known",
			versions:     current,
			wantOnline:   []string{"checkout/upsell", "function/discount"},
			wantOffline:  []string{"theme/banner"},
			wantReonline: true, wantKnownGet: true, wantWarn: "cannot check which extensions were taken offline",
		},
		{
			name:         "identity_status deactivated marks back online",
			versions:     current,
			resolve:      []any{map[string]any{"type": "function", "handle": "discount", "status": "registered", "identity_status": "deactivated"}},
			wantOnline:   []string{"checkout/upsell", "function/discount"},
			wantOffline:  []string{"theme/banner"},
			wantReonline: true,
		},
		{
			name:        "identity_status active overrides the known fallback",
			versions:    current,
			resolve:     []any{map[string]any{"type": "function", "handle": "discount", "status": "registered", "identity_status": "active"}},
			wantOnline:  []string{"checkout/upsell", "function/discount"},
			wantOffline: []string{"theme/banner"},
		},
		{
			name:         "resolve without identity_status falls back",
			versions:     current,
			resolve:      []any{map[string]any{"type": "function", "handle": "discount", "status": "registered"}},
			wantOnline:   []string{"checkout/upsell", "function/discount"},
			wantOffline:  []string{"theme/banner"},
			wantReonline: true, wantKnownGet: true,
		},
		{
			name:     "no current version (old server) cannot preview",
			versions: []any{map[string]any{"id": 1, "version": "1.1.0"}},
			wantErr:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			knownGet := false
			var resolveBody map[string]any
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/extensions/resolve"):
					_ = json.NewDecoder(r.Body).Decode(&resolveBody)
					if tc.resolve == nil {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					writeData(w, map[string]any{"extensions": tc.resolve})
				case strings.HasSuffix(r.URL.Path, "/versions"):
					writeData(w, map[string]any{"versions": tc.versions, "has_more": false})
				case strings.HasSuffix(r.URL.Path, "/extension_versions"):
					var exts []any
					switch r.URL.Query().Get("app_version") {
					case "1.2.0": // live
						exts = []any{
							map[string]any{"extension_type": "checkout", "extension_name": "upsell", "extension_version": "1.0.3"},
							map[string]any{"extension_type": "theme", "extension_name": "banner", "extension_version": "1.0.2"},
						}
					case "": // everything the app has
						knownGet = true
						exts = []any{map[string]any{"extension_type": "function", "extension_name": "discount"}}
					default:
						t.Errorf("unexpected app_version %q", r.URL.Query().Get("app_version"))
					}
					writeData(w, map[string]any{"extensions": exts})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			})
			target := func([]app.Extension) ([]app.Extension, error) {
				return []app.Extension{
					{ExtensionType: "checkout", ExtensionName: "upsell", ExtensionVersion: "1.0.4"},
					{ExtensionType: "function", ExtensionName: "discount", ExtensionVersion: "1.0.1", ExtensionID: "fn-1"},
				}, nil
			}
			var warn bytes.Buffer
			plan, err := previewRelease(context.Background(), releaseTarget{d: d, pid: "p1", cid: "cid_1", storeID: "365580"}, target, &warn)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error without a current version")
				}
				return
			}
			if err != nil {
				t.Fatalf("previewRelease: %v", err)
			}
			keys := func(ps []app.PlanExt) []string {
				var out []string
				for _, p := range ps {
					out = append(out, p.Type+"/"+p.Name)
				}
				return out
			}
			if strings.Join(keys(plan.Online), ",") != strings.Join(tc.wantOnline, ",") ||
				strings.Join(keys(plan.Offline), ",") != strings.Join(tc.wantOffline, ",") {
				t.Fatalf("plan = %+v", plan)
			}
			if plan.Online[1].Reonline != tc.wantReonline {
				t.Fatalf("discount reonline = %v, want %v", plan.Online[1].Reonline, tc.wantReonline)
			}
			if knownGet != tc.wantKnownGet {
				t.Fatalf("fallback extension_versions call = %v, want %v", knownGet, tc.wantKnownGet)
			}
			// Only the not-live extension is resolved, with the store id and
			// without its id (a preview must not register a local id).
			items, _ := resolveBody["extensions"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["handle"] != "discount" || resolveBody["store_id"] != float64(365580) {
				t.Fatalf("resolve body = %v", resolveBody)
			}
			if id := items[0].(map[string]any)["local_id"]; id != nil && id != "" {
				t.Fatalf("resolve sent local_id %v", id)
			}
			if tc.wantWarn == "" && warn.Len() > 0 || !strings.Contains(warn.String(), tc.wantWarn) {
				t.Fatalf("warnings = %q, want %q", warn.String(), tc.wantWarn)
			}
		})
	}
}

func TestRelease_CommandShape(t *testing.T) {
	cmd := newCmdRelease(&cmdutil.Factory{})
	if cmd.Flags().Lookup("version") == nil {
		t.Fatal("missing --version")
	}
	for _, sub := range []string{"status", "retry"} {
		if c, _, err := cmd.Find([]string{sub}); err != nil || c.Name() != sub {
			t.Fatalf("missing subcommand %q", sub)
		}
	}
	// --version is validated before any project or network access.
	err := cmd.RunE(cmd, nil)
	var ee *output.ExitError
	if !errors.As(err, &ee) || ee.Code != output.ExitValidation {
		t.Fatalf("expected validation error without --version, got %v", err)
	}
}
