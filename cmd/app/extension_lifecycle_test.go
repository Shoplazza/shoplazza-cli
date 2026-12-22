package appcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/cmdutil"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

const extensionsPath = "/api/cli/v2/partners/p1/apps/cid_1/extensions"

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *output.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return -1
}

func TestResolveLifecycleTarget(t *testing.T) {
	locals := []app.LocalExt{
		{Dir: "upsell", Name: "upsell-banner", Type: "checkout"},
		{Dir: "dup-a", Name: "dup", Type: "theme"},
		{Dir: "dup-b", Name: "dup", Type: "function"},
		{Dir: "post", Name: "upsell", Type: "checkout_post_purchase"},
	}
	cases := []struct {
		name, typ string
		wantType  string
		wantDir   string
		wantCode  int
	}{
		{name: "upsell-banner", wantType: "checkout", wantDir: "upsell"},
		{name: "upsell-banner", typ: "checkout", wantType: "checkout", wantDir: "upsell"},
		{name: "gone", typ: "function", wantType: "function"},
		{name: "gone", wantCode: output.ExitValidation},
		{name: "dup", wantCode: output.ExitValidation},
		{name: "dup", typ: "function", wantType: "function", wantDir: "dup-b"},
		{name: "upsell-banner", typ: "script", wantCode: output.ExitValidation},
		{name: " ", wantCode: output.ExitValidation},
		{name: "upsell", wantType: "checkout_post_purchase", wantDir: "post"},
		{name: "upsell", typ: "checkout_post_purchase", wantType: "checkout_post_purchase", wantDir: "post"},
		{name: "gone", typ: "checkout_post_purchase", wantType: "checkout_post_purchase"},
		// --name becomes a URL path segment: anything off the server's name
		// rule is refused before a request is built.
		{name: "..", typ: "checkout", wantCode: output.ExitValidation},
		{name: "a/b", typ: "checkout", wantCode: output.ExitValidation},
		{name: "", typ: "checkout", wantCode: output.ExitValidation},
		{name: strings.Repeat("a", 129), typ: "checkout", wantCode: output.ExitValidation},
		{name: strings.Repeat("a", 128), typ: "checkout", wantType: "checkout"},
	}
	for _, c := range cases {
		got, ex := resolveLifecycleTarget(locals, c.name, c.typ)
		if c.wantCode != 0 {
			if ex == nil || ex.Code != c.wantCode {
				t.Errorf("%q/%q: want exit %d, got %v", c.name, c.typ, c.wantCode, ex)
			}
			continue
		}
		if ex != nil || got.Type != c.wantType || got.Dir != c.wantDir {
			t.Errorf("%q/%q: got %+v, %v", c.name, c.typ, got, ex)
		}
	}
}

// Non-interactive callers must pass --yes; the gate runs before any request.
func TestConfirmLifecycle_NonInteractiveNeedsYes(t *testing.T) {
	f := &cmdutil.Factory{}
	if code := exitCode(confirmLifecycle(f, false, "q")); code != output.ExitValidation {
		t.Fatalf("without --yes: want exit %d, got %d", output.ExitValidation, code)
	}
	if err := confirmLifecycle(f, true, "q"); err != nil {
		t.Fatalf("with --yes: %v", err)
	}
}

func TestRunExtensionDeactivate(t *testing.T) {
	succeeded := map[string]any{"release": releaseJSON("succeeded")}
	failed := map[string]any{"release": releaseJSON("partial_failed", map[string]any{
		"type": "function", "handle": "discount", "status": "failed", "action": "deactivate",
		"error": map[string]any{"code": "UnbindFailed"}})}
	running := map[string]any{"release": releaseJSON("running", map[string]any{
		"type": "function", "handle": "discount", "status": "binding",
		"stores": map[string]any{"total": 10, "succeeded": 4, "failed": 0}})}
	cases := []struct {
		name       string
		ext        lifecycleTarget
		wait       bool
		status     int
		body       any
		polls      []any // successive GET release bodies
		wantPath   string
		wantCode   int
		wantStdout string
		wantStderr string
		wantHint   string
	}{
		{name: "checkout succeeds at once", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "app_version": "1.4.0", "status": "succeeded"},
			wantPath: "POST " + extensionsPath + "/checkout/upsell-banner/deactivate", wantStdout: `"app_version": "1.4.0"`},
		{name: "function polls running then succeeded", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "app_version": "1.4.0", "status": "running"},
			polls:    []any{running, succeeded},
			wantPath: "GET " + releasesPath + "/742", wantStdout: `"status": "succeeded"`, wantStderr: "stores 4/10 done"},
		{name: "function partial_failed exits 1", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			polls:    []any{failed},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI},
		{name: "no-wait returns running", ext: lifecycleTarget{Type: "function", Name: "discount"},
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			wantPath: "POST " + extensionsPath + "/function/discount/deactivate", wantStdout: `"status": "running"`,
			wantStderr: "app release status 742"},
		{name: "failed at once fetches the release and exits 1", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "app_version": "1.4.0", "status": "failed"},
			polls:    []any{failed},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI},
		{name: "no-wait partial_failed exits 1", ext: lifecycleTarget{Type: "function", Name: "discount"},
			status: 200, body: map[string]any{"release_id": "742", "status": "partial_failed"},
			polls:    []any{failed},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI},
		{name: "failed release that cannot be fetched still exits 1", ext: lifecycleTarget{Type: "function", Name: "discount"},
			status: 200, body: map[string]any{"release_id": "742", "status": "failed"},
			polls:    []any{http.StatusInternalServerError},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI, wantStderr: "cannot fetch release 742"},
		{name: "poll rides out transient errors", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			polls:    []any{http.StatusServiceUnavailable, http.StatusTooManyRequests, running, succeeded},
			wantPath: "GET " + releasesPath + "/742", wantStdout: `"status": "succeeded"`, wantStderr: "(2/3), retrying"},
		{name: "poll gives up after repeated transient errors", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			polls:    []any{http.StatusBadGateway},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI, wantHint: "app release status 742"},
		{name: "poll fails at once on a client error", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			polls:    []any{http.StatusNotFound, succeeded},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAPI, wantHint: "app release status 742"},
		{name: "a 401 while polling keeps the login hint and names the release", ext: lifecycleTarget{Type: "function", Name: "discount"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "running"},
			polls:    []any{http.StatusUnauthorized},
			wantPath: "GET " + releasesPath + "/742", wantCode: output.ExitAuth,
			wantHint: "re-authenticate; release 742 was started; check its progress with: shoplazza app release status 742"},
		{name: "progress without store counts prints the status only", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner"}, wait: true,
			status: 200, body: map[string]any{"release_id": "742", "status": "pending"},
			polls:    []any{map[string]any{"release": releaseJSON("running", map[string]any{"type": "checkout", "handle": "upsell-banner", "status": "running"})}, succeeded},
			wantPath: "GET " + releasesPath + "/742", wantStdout: `"status": "succeeded"`, wantStderr: "release 742: running\n"},
		{name: "already offline has no release", ext: lifecycleTarget{Type: "theme", Name: "banner"}, wait: true,
			status: 200, body: map[string]any{"status": "deactivated"},
			wantPath: "POST " + extensionsPath + "/theme/banner/deactivate", wantStdout: `"status": "deactivated"`},
		{name: "handle is path-escaped", ext: lifecycleTarget{Type: "theme", Name: "a b"}, wait: true,
			status: 200, body: map[string]any{"status": "deactivated"},
			wantPath: "POST " + extensionsPath + "/theme/a b/deactivate"},
		{name: "release in progress 409", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner"}, wait: true,
			status: 409, body: map[string]any{"code": "Conflict.ReleaseInProgress", "message": "another release is running"},
			wantPath: "POST " + extensionsPath + "/checkout/upsell-banner/deactivate", wantCode: output.ExitAPI},
		{name: "not found 404", ext: lifecycleTarget{Type: "checkout", Name: "nope"}, wait: true,
			status: 404, body: map[string]any{"code": "ResourceNotFound.Extension", "message": "extension not found"},
			wantPath: "POST " + extensionsPath + "/checkout/nope/deactivate", wantCode: output.ExitAPI},
		{name: "401 is an auth error", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner"}, wait: true,
			status: 401, body: map[string]any{"code": "Unauthorized", "message": "token expired"},
			wantPath: "POST " + extensionsPath + "/checkout/upsell-banner/deactivate", wantCode: output.ExitAuth},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var lastPath string
			polls := tc.polls
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				lastPath = r.Method + " " + r.URL.Path
				if r.Method == http.MethodGet {
					body := polls[0]
					if len(polls) > 1 {
						polls = polls[1:]
					}
					if code, ok := body.(int); ok { // an int poll answers with that status
						w.WriteHeader(code)
						return
					}
					writeData(w, body)
					return
				}
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(tc.body)
					return
				}
				writeData(w, tc.body)
			})
			tg := releaseTarget{d: d, pid: "p1", cid: "cid_1"}
			var out, errOut bytes.Buffer
			opts := pollOptions{Wait: tc.wait, Interval: time.Millisecond, Timeout: time.Second}
			err := runExtensionDeactivate(context.Background(), tg, tc.ext, opts, &out, &errOut, "json")
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)", code, tc.wantCode, err)
			}
			if lastPath != tc.wantPath {
				t.Errorf("last request = %q, want %q", lastPath, tc.wantPath)
			}
			if !strings.Contains(out.String(), tc.wantStdout) {
				t.Errorf("stdout %q lacks %q", out.String(), tc.wantStdout)
			}
			if !strings.Contains(errOut.String(), tc.wantStderr) {
				t.Errorf("stderr %q lacks %q", errOut.String(), tc.wantStderr)
			}
			if tc.wantHint != "" {
				var ee *output.ExitError
				if !errors.As(err, &ee) || ee.Detail == nil || !strings.Contains(ee.Detail.Hint, tc.wantHint) {
					t.Errorf("hint of %v lacks %q", err, tc.wantHint)
				}
			}
		})
	}
}

func TestRunExtensionDelete(t *testing.T) {
	cases := []struct {
		name       string
		ext        lifecycleTarget
		status     int
		body       any
		wantCode   int
		wantHint   string
		wantStderr string
	}{
		{name: "deleted", ext: lifecycleTarget{Type: "function", Name: "old"}, status: 200,
			body: map[string]any{"status": "deleted"}},
		{name: "local dir still there", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner", Dir: "upsell"}, status: 200,
			body: map[string]any{"status": "deleted"}, wantStderr: "extensions/upsell"},
		{name: "not deactivated 409 points at deactivate", ext: lifecycleTarget{Type: "checkout", Name: "upsell-banner"}, status: 409,
			body:     map[string]any{"code": "Conflict.ExtensionNotDeactivated", "message": "deactivate it first"},
			wantCode: output.ExitAPI, wantHint: "shoplazza app extension deactivate --name upsell-banner"},
		{name: "deactivation incomplete 409", ext: lifecycleTarget{Type: "function", Name: "old"}, status: 409,
			body:     map[string]any{"code": "Conflict.DeactivationIncomplete", "message": "stores still bound", "hint": "run app release retry 742"},
			wantCode: output.ExitAPI, wantHint: "app release retry 742"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			d := dashFor(t, func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.Method + " " + r.URL.Path
				if tc.status != 200 {
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(tc.body)
					return
				}
				writeData(w, tc.body)
			})
			tg := releaseTarget{d: d, pid: "p1", cid: "cid_1"}
			var out, errOut bytes.Buffer
			err := runExtensionDelete(context.Background(), tg, tc.ext, &out, &errOut, "json")
			if want := "DELETE " + extensionsPath + "/" + tc.ext.Type + "/" + tc.ext.Name; gotPath != want {
				t.Errorf("request = %q, want %q", gotPath, want)
			}
			if code := exitCode(err); code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (err %v)", code, tc.wantCode, err)
			}
			if tc.wantHint != "" {
				var ee *output.ExitError
				_ = errors.As(err, &ee)
				if ee.Detail == nil || !strings.Contains(ee.Detail.Hint, tc.wantHint) {
					t.Errorf("hint = %+v, want %q", ee.Detail, tc.wantHint)
				}
			}
			if tc.wantCode == 0 && !strings.Contains(out.String(), `"status": "deleted"`) {
				t.Errorf("stdout = %q", out.String())
			}
			if !strings.Contains(errOut.String(), tc.wantStderr) {
				t.Errorf("stderr %q lacks %q", errOut.String(), tc.wantStderr)
			}
		})
	}
}

// TestWaitRelease_Stops covers how a deactivate stops following its release
// besides a final status: the timeout, the caller's cancel and a server that
// cannot be reached.
func TestWaitRelease_Stops(t *testing.T) {
	running := map[string]any{"release": releaseJSON("running")}
	alwaysRunning := func(w http.ResponseWriter, r *http.Request) { writeData(w, running) }

	t.Run("timeout returns the last state", func(t *testing.T) {
		tg := releaseTarget{d: dashFor(t, alwaysRunning), pid: "p1", cid: "cid_1"}
		rel, ex := waitRelease(context.Background(), tg, "742", pollOptions{Wait: true, Interval: time.Millisecond}, &bytes.Buffer{})
		if ex != nil || rel == nil || rel.Status != app.ReleaseRunning {
			t.Fatalf("got %+v, %v; want the running release", rel, ex)
		}
	})
	t.Run("caller cancel while waiting", func(t *testing.T) {
		tg := releaseTarget{d: dashFor(t, alwaysRunning), pid: "p1", cid: "cid_1"}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(100*time.Millisecond, cancel)
		_, ex := waitRelease(ctx, tg, "742", pollOptions{Wait: true, Interval: time.Hour, Timeout: time.Hour}, &bytes.Buffer{})
		if ex == nil || ex.Code != output.ExitCanceled {
			t.Fatalf("got %v, want a cancel", ex)
		}
	})
	t.Run("unreachable server is retried then reported", func(t *testing.T) {
		tg := releaseTarget{d: app.NewDashboard(client.New(deadServerURL(t)), "ptok"), pid: "p1", cid: "cid_1"}
		var errW bytes.Buffer
		_, ex := waitRelease(context.Background(), tg, "742", pollOptions{Wait: true, Interval: time.Millisecond, Timeout: time.Minute}, &errW)
		if ex == nil || ex.Detail == nil || !strings.Contains(ex.Detail.Hint, "app release status 742") {
			t.Fatalf("got %v, want an error pointing at the release", ex)
		}
		if !strings.Contains(errW.String(), "(2/3), retrying") {
			t.Fatalf("network errors must be retried, stderr %q", errW.String())
		}
	})
}

func TestTransientPollError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"429", &client.HTTPError{StatusCode: http.StatusTooManyRequests}, true},
		{"503", &client.HTTPError{StatusCode: http.StatusServiceUnavailable}, true},
		{"404", &client.HTTPError{StatusCode: http.StatusNotFound}, false},
		{"401", &client.HTTPError{StatusCode: http.StatusUnauthorized}, false},
		{"other error", errors.New("boom"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := transientPollError(tc.err); got != tc.want {
				t.Fatalf("transientPollError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
