package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

func TestReleaseOutcome(t *testing.T) {
	failedTheme := ReleaseItem{Type: "theme", Handle: "banner", Status: ReleaseFailed, Error: &ReleaseError{Code: "extension_publish_failed"}}
	cases := []struct {
		name       string
		rel        *Release
		wantErr    bool
		wantMsg    string
		wantNotice bool
	}{
		{"nil release (old server)", nil, false, "", false},
		{"succeeded", &Release{ID: "1", Status: ReleaseSucceeded}, false, "", false},
		{"running points to status", &Release{ID: "1", Status: ReleaseRunning}, false, "", true},
		{"partial_failed names the failed extension", &Release{ID: "1", Version: "1.3.0", Status: ReleasePartialFailed,
			Items: []ReleaseItem{{Type: "checkout", Handle: "upsell", Status: ReleaseSucceeded}, failedTheme}},
			true, "theme banner (extension_publish_failed)", false},
		{"failed without items still fails", &Release{ID: "1", Version: "1.3.0", Status: ReleaseFailed}, true, "failed", false},
		{"release-level code and message", &Release{ID: "1", Version: "1.3.0", Status: ReleaseFailed,
			ErrorCode: "ScriptCheckFailed", ErrorMessage: "script tag missing"}, true, "failed (ScriptCheckFailed: script tag missing)", false},
		{"release-level code only", &Release{ID: "1", Status: ReleaseFailed, ErrorCode: "Timeout"}, true, "failed (Timeout)", false},
		{"release-level message only", &Release{ID: "1", Status: ReleasePartialFailed, ErrorMessage: "stores failed",
			Items: []ReleaseItem{failedTheme}}, true, "partial_failed (stores failed): theme banner", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var warn bytes.Buffer
			ex := ReleaseOutcome(tc.rel, &warn)
			if (ex != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", ex, tc.wantErr)
			}
			if ex != nil {
				if ex.Code != output.ExitAPI || !strings.Contains(ex.Error(), tc.wantMsg) {
					t.Fatalf("got code %d msg %q, want ExitAPI containing %q", ex.Code, ex.Error(), tc.wantMsg)
				}
				if ex.Detail.Extra["release"] == nil {
					t.Fatal("failure envelope must carry the release")
				}
			}
			if got := strings.Contains(warn.String(), "app release status 1"); got != tc.wantNotice {
				t.Fatalf("notice = %q, want notice=%v", warn.String(), tc.wantNotice)
			}
		})
	}
}

func ext(typ, name, version string) Extension {
	return Extension{ExtensionType: typ, ExtensionName: name, ExtensionVersion: version}
}

func TestPlanRelease(t *testing.T) {
	live := []Extension{ext("checkout", "upsell", "1.0.3"), ext("theme", "old-banner", "1.0.2")}
	known := []Extension{ext("checkout", "upsell", ""), ext("function", "discount", "")}
	cases := []struct {
		name        string
		target      []Extension
		identity    map[string]string
		wantOnline  []PlanExt
		wantOffline []PlanExt
	}{
		{
			name:   "identity status decides back online over the fallback",
			target: []Extension{ext("function", "discount", "1.0.1"), ext("theme", "banner", "1.0.0"), ext("theme", "hero", "1.0.0")},
			// discount is known but active (never offline); banner is unknown to
			// extension_versions but deactivated; hero has no status → fallback.
			identity: map[string]string{"function/discount": "active", "theme/banner": "deactivated", "theme/hero": ""},
			wantOnline: []PlanExt{
				{Type: "function", Name: "discount", ToVersion: "1.0.1"},
				{Type: "theme", Name: "banner", ToVersion: "1.0.0", Reonline: true},
				{Type: "theme", Name: "hero", ToVersion: "1.0.0"},
			},
			wantOffline: []PlanExt{{Type: "checkout", Name: "upsell", FromVersion: "1.0.3"}, {Type: "theme", Name: "old-banner", FromVersion: "1.0.2"}},
		},
		{
			name:   "update, back online, new, offline",
			target: []Extension{ext("checkout", "upsell", "1.0.4"), ext("function", "discount", "1.0.1"), ext("theme", "banner", "1.0.0")},
			wantOnline: []PlanExt{
				{Type: "checkout", Name: "upsell", FromVersion: "1.0.3", ToVersion: "1.0.4"},
				{Type: "function", Name: "discount", ToVersion: "1.0.1", Reonline: true},
				{Type: "theme", Name: "banner", ToVersion: "1.0.0"},
			},
			wantOffline: []PlanExt{{Type: "theme", Name: "old-banner", FromVersion: "1.0.2"}},
		},
		{
			name:       "same type, different name is a different extension",
			target:     []Extension{ext("checkout", "upsell", "1.0.3"), ext("theme", "old-banner", "1.0.2")},
			wantOnline: []PlanExt{{Type: "checkout", Name: "upsell", FromVersion: "1.0.3", ToVersion: "1.0.3"}, {Type: "theme", Name: "old-banner", FromVersion: "1.0.2", ToVersion: "1.0.2"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanRelease(tc.target, live, known, tc.identity)
			if !reflect.DeepEqual(got.Online, tc.wantOnline) {
				t.Fatalf("online = %+v\nwant %+v", got.Online, tc.wantOnline)
			}
			if !reflect.DeepEqual(got.Offline, tc.wantOffline) {
				t.Fatalf("offline = %+v\nwant %+v", got.Offline, tc.wantOffline)
			}
		})
	}
}

func TestReleasePlan_Render(t *testing.T) {
	var buf bytes.Buffer
	PlanRelease([]Extension{ext("function", "discount", "")}, []Extension{ext("theme", "banner", "1.0.2")},
		[]Extension{ext("function", "discount", "")}, nil).Render(&buf)
	out := buf.String()
	for _, want := range []string{"Will go online:", "function discount (back online; currently offline)", "Will go offline:", "theme banner 1.0.2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("render missing %q:\n%s", want, out)
		}
	}
}

func TestNotLive(t *testing.T) {
	live := []Extension{ext("checkout", "upsell", "1.0.3"), ext("theme", "banner", "1.0.2")}
	cases := []struct {
		name   string
		target []Extension
		want   []Extension
	}{
		{"all live", []Extension{ext("checkout", "upsell", "1.0.4")}, nil},
		{"same name, other type is not live", []Extension{ext("function", "upsell", "1.0.0")},
			[]Extension{ext("function", "upsell", "1.0.0")}},
		{"mixed keeps target order", []Extension{ext("theme", "hero", ""), ext("theme", "banner", ""), ext("function", "discount", "")},
			[]Extension{ext("theme", "hero", ""), ext("function", "discount", "")}},
		{"empty target", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NotLive(tc.target, live); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("NotLive = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := PlanKey(ext("theme", "banner", "1.0.0")); got != "theme/banner" {
		t.Fatalf("PlanKey = %q", got)
	}
}

func TestReleasePlan_RenderNotes(t *testing.T) {
	cases := []struct {
		name string
		plan ReleasePlan
		want []string
	}{
		{"empty plan", ReleasePlan{}, []string{"Will go online:\n  (none)\nWill go offline:\n  (none)\n"}},
		{"version change", ReleasePlan{Online: []PlanExt{{Type: "checkout", Name: "upsell", FromVersion: "1.0.3", ToVersion: "1.0.4"}}},
			[]string{"  checkout upsell 1.0.3 -> 1.0.4\n"}},
		{"deploy preview: live, target version unknown", ReleasePlan{Online: []PlanExt{{Type: "checkout", Name: "upsell", FromVersion: "1.0.3"}}},
			[]string{"  checkout upsell (update from 1.0.3)\n"}},
		{"back online with a version", ReleasePlan{Online: []PlanExt{{Type: "function", Name: "discount", ToVersion: "1.0.1", Reonline: true}}},
			[]string{"  function discount 1.0.1 (back online; currently offline)\n"}},
		{"new with and without a version", ReleasePlan{Online: []PlanExt{{Type: "theme", Name: "hero", ToVersion: "1.0.0"}, {Type: "theme", Name: "promo"}}},
			[]string{"  theme hero 1.0.0 (new)\n", "  theme promo (new)\n"}},
		{"offline only", ReleasePlan{Offline: []PlanExt{{Type: "theme", Name: "banner", FromVersion: "1.0.2"}}},
			[]string{"Will go online:\n  (none)\n", "  theme banner 1.0.2\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			tc.plan.Render(&buf)
			for _, w := range tc.want {
				if !strings.Contains(buf.String(), w) {
					t.Fatalf("render missing %q:\n%s", w, buf.String())
				}
			}
		})
	}
}

func TestDashboard_Releases(t *testing.T) {
	const prefix = "/api/cli/v2/partners/p1/apps/cid_1/releases"
	rel := map[string]any{"id": 742, "version": "1.3.0", "status": "running"}
	cases := []struct {
		name       string
		call       func(d *Dashboard) (Release, error)
		wantMethod string
		wantPath   string
		wantQuery  string
		wantBody   string
	}{
		{"create", func(d *Dashboard) (Release, error) {
			return d.CreateRelease(context.Background(), "p1", "cid_1", "1.3.0")
		},
			http.MethodPost, prefix, "", `{"version":"1.3.0"}`},
		{"get", func(d *Dashboard) (Release, error) { return d.GetRelease(context.Background(), "p1", "cid_1", "742") },
			http.MethodGet, prefix + "/742", "", ""},
		{"retry", func(d *Dashboard) (Release, error) { return d.RetryRelease(context.Background(), "p1", "cid_1", "742") },
			http.MethodPost, prefix + "/742/retry", "", ""},
		{"list", func(d *Dashboard) (Release, error) {
			out, err := d.GetReleases(context.Background(), "p1", "cid_1", 0, 1)
			if err != nil || len(out.Releases) == 0 {
				return Release{}, err
			}
			return out.Releases[0], nil
		}, http.MethodGet, prefix, "limit=1&offset=0", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.Method != tc.wantMethod || r.URL.Path != tc.wantPath || r.URL.RawQuery != tc.wantQuery {
					t.Errorf("got %s %s?%s, want %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery, tc.wantMethod, tc.wantPath, tc.wantQuery)
				}
				if strings.TrimSpace(string(b)) != tc.wantBody {
					t.Errorf("body = %q, want %q", b, tc.wantBody)
				}
				data := map[string]any{"release": rel}
				if tc.name == "list" {
					data = map[string]any{"releases": []any{rel}, "has_more": false}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
			}))
			defer srv.Close()
			got, err := tc.call(NewDashboard(client.New(srv.URL), "ptok"))
			if err != nil {
				t.Fatalf("call: %v", err)
			}
			if got.ID != "742" || got.Status != ReleaseRunning {
				t.Fatalf("release = %+v (numeric id must decode)", got)
			}
		})
	}
}
