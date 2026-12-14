package tunnel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// fakeStrategy is an in-test Strategy: it either returns tunnel or fails with
// err, and records whether Start was called.
type fakeStrategy struct {
	name    string
	tunnel  *Tunnel
	err     error
	started bool
}

func (f *fakeStrategy) Name() string { return f.name }

func (f *fakeStrategy) Start(_ context.Context, _ int) (*Tunnel, error) {
	f.started = true
	return f.tunnel, f.err
}

func TestOpen_FirstStrategyWins(t *testing.T) {
	first := &fakeStrategy{name: "first", tunnel: &Tunnel{URL: "https://first.example"}}
	second := &fakeStrategy{name: "second", tunnel: &Tunnel{URL: "https://second.example"}}

	tun, xerr := Open(context.Background(), 3000, first, second)
	if xerr != nil {
		t.Fatalf("Open returned error: %v", xerr)
	}
	if tun.URL != "https://first.example" {
		t.Fatalf("got URL %q, want first strategy's URL", tun.URL)
	}
	if !first.started {
		t.Fatal("first strategy was not started")
	}
	if second.started {
		t.Fatal("second strategy was started but first succeeded")
	}
}

func TestOpen_FallbackOnError(t *testing.T) {
	first := &fakeStrategy{name: "first", err: errors.New("boom")}
	second := &fakeStrategy{name: "second", tunnel: &Tunnel{URL: "https://second.example"}}

	tun, xerr := Open(context.Background(), 3000, first, second)
	if xerr != nil {
		t.Fatalf("Open returned error: %v", xerr)
	}
	if tun.URL != "https://second.example" {
		t.Fatalf("got URL %q, want second strategy's URL", tun.URL)
	}
	if !first.started || !second.started {
		t.Fatalf("expected both strategies tried; first=%v second=%v", first.started, second.started)
	}
}

type hintErr struct{ msg, hint string }

func (e hintErr) Error() string { return e.msg }
func (e hintErr) Hint() string  { return e.hint }

func errHint(err error) string {
	var h interface{ Hint() string }
	if errors.As(err, &h) {
		return h.Hint()
	}
	return ""
}

func TestOpen_AllFail(t *testing.T) {
	cases := []struct {
		name     string
		errs     [2]error
		cancel   bool
		wantHint string
	}{
		{name: "no hints", errs: [2]error{errors.New("boom-1"), errors.New("boom-2")}},
		{
			name:     "hints joined",
			errs:     [2]error{hintErr{"boom-1", "retry later"}, fmt.Errorf("wrapped: %w", hintErr{"boom-2", "install ngrok"})},
			wantHint: "retry later, or install ngrok",
		},
		{name: "cancelled", errs: [2]error{hintErr{"boom-1", "retry later"}, hintErr{"boom-2", "install ngrok"}}, cancel: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			first := &fakeStrategy{name: "first", err: tc.errs[0]}
			second := &fakeStrategy{name: "second", err: tc.errs[1]}

			tun, xerr := Open(ctx, 3000, first, second)
			if tun != nil {
				t.Fatalf("expected nil tunnel, got %+v", tun)
			}
			if xerr == nil {
				t.Fatal("expected error when all strategies fail, got nil")
			}
			if xerr.Code != output.ExitNetwork {
				t.Fatalf("expected network exit code %d, got %d", output.ExitNetwork, xerr.Code)
			}
			if xerr.Detail == nil || xerr.Detail.Type != output.TypeNetwork {
				t.Fatalf("expected network-type error detail, got: %+v", xerr.Detail)
			}
			msg := xerr.Error()
			for _, want := range []string{"boom-1", "boom-2", "first", "second"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("joined error %q missing %q", msg, want)
				}
			}
			if xerr.Detail.Hint != tc.wantHint {
				t.Fatalf("hint %q, want %q", xerr.Detail.Hint, tc.wantHint)
			}
		})
	}
}

func TestNgrokStart_Unavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ngrok is a shell script")
	}
	withNgrok := t.TempDir()
	if err := os.WriteFile(filepath.Join(withNgrok, "ngrok"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		token    string
		path     string
		wantErr  string
		wantHint string
	}{
		{name: "no token, no cli", path: t.TempDir(), wantErr: "NGROK_AUTHTOKEN is not set", wantHint: "install the ngrok CLI and pass --ngrok-authtoken <token> to use ngrok"},
		{name: "no token", path: withNgrok, wantErr: "NGROK_AUTHTOKEN is not set", wantHint: "pass --ngrok-authtoken <token> to use ngrok"},
		{name: "no cli", token: "tok", path: t.TempDir(), wantErr: "ngrok CLI not found on PATH", wantHint: "install the ngrok CLI to use ngrok"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NGROK_AUTHTOKEN", "")
			t.Setenv("PATH", tc.path)
			_, err := (&Ngrok{Token: tc.token}).Start(context.Background(), 3000)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err %v, want it to contain %q", err, tc.wantErr)
			}
			if got := errHint(err); got != tc.wantHint {
				t.Fatalf("hint %q, want %q", got, tc.wantHint)
			}
		})
	}
}

func TestParseTrycloudflareURL(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "real-looking cloudflared banner line",
			line: "2024-08-20T10:00:00Z INF +-----+ |  https://foo-bar.trycloudflare.com  | +-----+",
			want: "https://foo-bar.trycloudflare.com",
		},
		{
			name: "inline url",
			line: "Your quick Tunnel has been created! Visit it at: https://abc123-xyz.trycloudflare.com",
			want: "https://abc123-xyz.trycloudflare.com",
		},
		{
			name: "no match",
			line: "2024-08-20T10:00:00Z INF Requesting new quick Tunnel on trycloudflare.com...",
			want: "",
		},
		{
			name: "empty line",
			line: "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseTrycloudflareURL(tc.line); got != tc.want {
				t.Fatalf("parseTrycloudflareURL(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

func TestParseNgrokURL(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "started tunnel json line",
			line: `{"lvl":"info","msg":"started tunnel","obj":"tunnels","name":"command_line","addr":"http://localhost:3000","url":"https://abcd-1-2-3-4.ngrok-free.app"}`,
			want: "https://abcd-1-2-3-4.ngrok-free.app",
		},
		{
			name: "unrelated json line",
			line: `{"lvl":"info","msg":"client session established","obj":"tunnels.session"}`,
			want: "",
		},
		{
			name: "non-json line",
			line: "t=2024-08-20T10:00:00+0000 lvl=info msg=\"started tunnel\"",
			want: "",
		},
		{
			name: "empty line",
			line: "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseNgrokURL(tc.line); got != tc.want {
				t.Fatalf("parseNgrokURL(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

func TestCloudflaredURL(t *testing.T) {
	cases := []struct {
		goos, goarch string
		want         string
		wantErr      bool
	}{
		{"darwin", "arm64", cloudflaredBaseURL + "/cloudflared-darwin-arm64.tgz", false},
		{"darwin", "amd64", cloudflaredBaseURL + "/cloudflared-darwin-amd64.tgz", false},
		{"linux", "amd64", cloudflaredBaseURL + "/cloudflared-linux-amd64", false},
		{"linux", "arm64", cloudflaredBaseURL + "/cloudflared-linux-arm64", false},
		{"windows", "amd64", cloudflaredBaseURL + "/cloudflared-windows-amd64.exe", false},
		{"plan9", "mips", "", true},
		{"linux", "riscv64", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.goos+"/"+tc.goarch, func(t *testing.T) {
			got, err := cloudflaredURL(tc.goos, tc.goarch)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s/%s, got url %q", tc.goos, tc.goarch, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("cloudflaredURL(%s,%s) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
			}
		})
	}
}

func TestCloudflaredSpec_CompressionByOS(t *testing.T) {
	if s := cloudflaredSpec("darwin"); s.Compression != "tgz" {
		t.Fatalf("darwin compression = %q, want tgz", s.Compression)
	}
	if s := cloudflaredSpec("linux"); s.Compression != "" {
		t.Fatalf("linux compression = %q, want empty", s.Compression)
	}
	if s := cloudflaredSpec("windows"); s.Compression != "" {
		t.Fatalf("windows compression = %q, want empty", s.Compression)
	}
	s := cloudflaredSpec("darwin")
	if s.Name != "cloudflared" || s.Version != cloudflaredVersion {
		t.Fatalf("spec name/version = %q/%q, want cloudflared/%s", s.Name, s.Version, cloudflaredVersion)
	}
}

// TestCloudflaredSHA256_CoversEveryURLPlatform is the drift guard: every platform
// cloudflaredURL supports MUST have a pinned, non-empty checksum (so a future
// platform addition can't silently exec an unverified binary), and unsupported
// platforms must be rejected symmetrically.
func TestCloudflaredSHA256_CoversEveryURLPlatform(t *testing.T) {
	cases := []struct{ goos, goarch string }{
		{"darwin", "arm64"}, {"darwin", "amd64"},
		{"linux", "amd64"}, {"linux", "arm64"},
		{"windows", "amd64"},
		{"plan9", "mips"}, {"linux", "riscv64"}, // unsupported
	}
	for _, tc := range cases {
		t.Run(tc.goos+"/"+tc.goarch, func(t *testing.T) {
			_, urlErr := cloudflaredURL(tc.goos, tc.goarch)
			sum, shaErr := cloudflaredSpec(tc.goos).SHA256(tc.goos, tc.goarch)
			if urlErr == nil {
				if shaErr != nil {
					t.Fatalf("URL supports %s/%s but SHA256 errored: %v", tc.goos, tc.goarch, shaErr)
				}
				if sum == "" {
					t.Fatalf("URL supports %s/%s but SHA256 is empty (silent-skip risk)", tc.goos, tc.goarch)
				}
			} else if shaErr == nil {
				t.Fatalf("URL rejects %s/%s but SHA256 returned %q (inconsistent)", tc.goos, tc.goarch, sum)
			}
		})
	}
}

func cloudflaredHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	return home
}

func cloudflaredCacheDir(t *testing.T, version string) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cache, "shoplazza-cli", "bin", "cloudflared-"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func installFakeCloudflared(t *testing.T, home, version string, okOnRun int, failOutput string) {
	t.Helper()
	if failOutput == "" {
		failOutput = "echo 'INF Requesting new quick Tunnel on trycloudflare.com...'\necho 'failed to parse quick Tunnel ID: invalid UUID length: 0' >&2"
	}
	runs := filepath.Join(home, "runs")
	script := fmt.Sprintf(`#!/bin/sh
echo %[3]s >> '%[1]s'
if [ $(wc -l < '%[1]s') -eq %[2]d ]; then
  echo 'INF |  https://fake-tunnel.trycloudflare.com  |'
  exec sleep 30
fi
%[4]s
exit 1
`, runs, okOnRun, version, failOutput)
	if err := os.WriteFile(filepath.Join(cloudflaredCacheDir(t, version), "cloudflared"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCloudflaredStart_EarlyExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake cloudflared is a shell script")
	}
	delay := cloudflaredRetryDelay
	cloudflaredRetryDelay = 0
	t.Cleanup(func() { cloudflaredRetryDelay = delay })
	cases := []struct {
		name       string
		okOnRun    int
		failOutput string
		wantURL    string
		wantErr    string
		wantHint   string
		wantRuns   int
	}{
		{name: "retried until a run reports the url", okOnRun: 2, wantURL: "https://fake-tunnel.trycloudflare.com", wantRuns: 2},
		{
			name:     "every run exits early",
			okOnRun:  0,
			wantErr:  "cloudflared exited before reporting a tunnel URL after 3 attempts: exit status 1: failed to parse quick Tunnel ID: invalid UUID length: 0",
			wantHint: "retry later or from another network",
			wantRuns: 3,
		},
		{
			name:       "exits before requesting a tunnel",
			okOnRun:    0,
			failOutput: "echo 'error parsing YAML in config file at /tmp/config.yml: yaml: line 1' >&2",
			wantErr:    "cloudflared exited before reporting a tunnel URL: exit status 1: error parsing YAML in config file at /tmp/config.yml: yaml: line 1",
			wantRuns:   1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := cloudflaredHome(t)
			installFakeCloudflared(t, home, cloudflaredVersion, tc.okOnRun, tc.failOutput)
			tun, err := (&Cloudflared{}).Start(context.Background(), 3000)
			if tun != nil {
				t.Cleanup(func() { _ = tun.Close() })
			}
			if tc.wantErr == "" {
				if err != nil || tun == nil || tun.URL != tc.wantURL {
					t.Fatalf("got tunnel %+v, err %v; want url %q", tun, err, tc.wantURL)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err %v, want it to contain %q", err, tc.wantErr)
				}
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("err %v does not unwrap to *exec.ExitError", err)
				}
			}
			if got := errHint(err); got != tc.wantHint {
				t.Fatalf("hint %q, want %q", got, tc.wantHint)
			}
			data, _ := os.ReadFile(filepath.Join(home, "runs"))
			if got := strings.Count(string(data), "\n"); got != tc.wantRuns {
				t.Fatalf("cloudflared ran %d times, want %d", got, tc.wantRuns)
			}
		})
	}
}

func TestCloudflaredStart_DownloadFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake cloudflared is a shell script")
	}
	cases := []struct {
		name     string
		cached   []string
		status   int
		cancel   bool
		wantRun  string
		wantErr  string
		wantWarn []string
		wantHint string
		wantHits int32
	}{
		{
			name:    "pinned version cached",
			cached:  []string{cloudflaredVersion, "2024.8.2"},
			status:  http.StatusNotFound,
			wantRun: cloudflaredVersion,
		},
		{
			name:     "download fails, newest older cached version used",
			cached:   []string{"2024.8.2", "2025.9.0", "2025.10.0", "2099.1.0"},
			status:   http.StatusNotFound,
			wantRun:  "2025.10.0",
			wantWarn: []string{"failed to fetch cloudflared " + cloudflaredVersion, "Not Found", "cached cloudflared 2025.10.0", "outdated", "next run"},
			wantHits: 1,
		},
		{
			name:     "checksum mismatch falls back",
			cached:   []string{"2024.8.2"},
			status:   http.StatusOK,
			wantRun:  "2024.8.2",
			wantWarn: []string{"integrity check failed", "cached cloudflared 2024.8.2"},
			wantHits: 1,
		},
		{
			name:     "download fails, no older version cached",
			cached:   []string{"2099.1.0"},
			status:   http.StatusNotFound,
			wantErr:  "failed to fetch cloudflared " + cloudflaredVersion,
			wantHint: "retry later or from another network",
			wantHits: 1,
		},
		{
			name:    "cancelled, no fallback",
			cached:  []string{"2024.8.2"},
			status:  http.StatusNotFound,
			cancel:  true,
			wantErr: "context canceled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("not cloudflared"))
			}))
			t.Cleanup(srv.Close)
			base := cloudflaredBaseURL
			cloudflaredBaseURL = srv.URL
			t.Cleanup(func() { cloudflaredBaseURL = base })

			home := cloudflaredHome(t)
			for _, v := range tc.cached {
				installFakeCloudflared(t, home, v, 1, "")
			}
			for _, junk := range []string{"2026.11", "2026.11.0-rc1", "latest"} {
				installFakeCloudflared(t, home, junk, 1, "")
			}
			if err := os.WriteFile(filepath.Join(cloudflaredCacheDir(t, "2026.11.1"), "cloudflared.part"), nil, 0o755); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			var stderr bytes.Buffer
			tun, err := (&Cloudflared{Stderr: &stderr}).Start(ctx, 3000)
			if tun != nil {
				t.Cleanup(func() { _ = tun.Close() })
			}
			if tc.wantErr == "" {
				if err != nil || tun == nil {
					t.Fatalf("got tunnel %+v, err %v; want a tunnel", tun, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err %v, want it to contain %q", err, tc.wantErr)
			}
			if got := errHint(err); got != tc.wantHint {
				t.Fatalf("hint %q, want %q", got, tc.wantHint)
			}

			data, _ := os.ReadFile(filepath.Join(home, "runs"))
			wantRuns := ""
			if tc.wantRun != "" {
				wantRuns = tc.wantRun + "\n"
			}
			if string(data) != wantRuns {
				t.Fatalf("ran %q, want %q", data, wantRuns)
			}
			if got := hits.Load(); got != tc.wantHits {
				t.Fatalf("download requested %d times, want %d", got, tc.wantHits)
			}
			warn := stderr.String()
			if len(tc.wantWarn) == 0 && warn != "" {
				t.Fatalf("unexpected stderr %q", warn)
			}
			for _, want := range tc.wantWarn {
				if !strings.Contains(warn, want) {
					t.Fatalf("stderr %q missing %q", warn, want)
				}
			}
		})
	}
}
