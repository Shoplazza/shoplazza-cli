package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/binmgr"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// cloudflared pinned release.
const cloudflaredVersion = "2026.12.0"

var cloudflaredBaseURL = "https://github.com/cloudflare/cloudflared/releases/download/" + cloudflaredVersion

var cloudflaredVersionRe = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// trycloudflareRe matches the quick-tunnel URL cloudflared prints on startup.
var trycloudflareRe = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

// startupTimeout bounds how long we wait for cloudflared to print its URL
// before giving up.
const startupTimeout = 10 * time.Second

const cloudflaredAttempts = 3

var cloudflaredRetryDelay = 2 * time.Second

const retryLaterHint = "retry later or from another network"

// Cloudflared is the primary tunnel strategy: it downloads/caches the pinned
// cloudflared binary and runs a quick tunnel (no account required).
type Cloudflared struct {
	// Progress, when non-nil, reports the download and tunnel-startup steps (live
	// elapsed timers) to the user. nil disables reporting.
	Progress *output.Progress
	// Stderr receives warnings; nil means os.Stderr.
	Stderr io.Writer
}

// Name implements Strategy.
func (*Cloudflared) Name() string { return "cloudflared" }

// cloudflaredSpec builds the binmgr.Spec for the given target platform.
// Compression is "tgz" on darwin (the .tgz assets contain a file named
// "cloudflared") and "" elsewhere (raw binaries).
func cloudflaredSpec(goos string) binmgr.Spec {
	compression := ""
	if goos == "darwin" {
		compression = "tgz"
	}
	return binmgr.Spec{
		Name:        "cloudflared",
		Version:     cloudflaredVersion,
		Compression: compression,
		URL:         cloudflaredURL,
		SHA256:      cloudflaredSHA256,
	}
}

// cloudflaredChecksums pins the SHA-256 of each cloudflared 2026.12.0 asset
// (the .tgz on darwin, the raw binary elsewhere), keyed by goos/goarch.
// cloudflare/cloudflared publishes no checksum file, so these were computed
// from the release assets with `shasum -a 256`; bump together with
// cloudflaredVersion.
var cloudflaredChecksums = map[string]string{
	"linux/amd64":   "55a73f40dfac9bee4a3bde83d8e8ff9364ba35816c4921adca949dc4fb9ba3ef",
	"linux/arm64":   "113022beb797eb4bb1fa4a32f451aac7ea013dbfad1a55ee22b59c424bf2d373",
	"darwin/amd64":  "09d1bf18ac1659e14d008e4111be2e312b0227173ace39f96219c8e1fa3bf5a7",
	"darwin/arm64":  "898c3fbb9660b56c1badc03e9cb978e9c503c206dc9ce611126da681de726d60",
	"windows/amd64": "d0e5ea55d46d0d28e5b55029f5a960b08751594634eb75e43652aeeb0082bcba",
}

// cloudflaredSHA256 returns the pinned checksum for a target platform, mirroring
// cloudflaredURL's platform set. Fail-closed: a platform without a pinned hash
// is rejected (so it can never silently exec unverified).
func cloudflaredSHA256(goos, goarch string) (string, error) {
	sum, ok := cloudflaredChecksums[goos+"/"+goarch]
	if !ok {
		return "", fmt.Errorf("no pinned cloudflared checksum for %s/%s", goos, goarch)
	}
	return sum, nil
}

// cloudflaredURL maps a target platform to its pinned cloudflared release asset.
// Unsupported platforms return an error.
func cloudflaredURL(goos, goarch string) (string, error) {
	var asset string
	switch goos {
	case "linux":
		switch goarch {
		case "amd64":
			asset = "cloudflared-linux-amd64"
		case "arm64":
			asset = "cloudflared-linux-arm64"
		}
	case "darwin":
		switch goarch {
		case "amd64":
			asset = "cloudflared-darwin-amd64.tgz"
		case "arm64":
			asset = "cloudflared-darwin-arm64.tgz"
		}
	case "windows":
		if goarch == "amd64" {
			asset = "cloudflared-windows-amd64.exe"
		}
	}
	if asset == "" {
		return "", fmt.Errorf("unsupported platform for cloudflared: %s/%s", goos, goarch)
	}
	return cloudflaredBaseURL + "/" + asset, nil
}

// Start implements Strategy: ensure the cloudflared binary, launch a quick
// tunnel to the local port, and return once the public URL is parsed from the
// process output. The 10s timeout bounds startup only — the returned Tunnel
// stays up under the caller's ctx until Close.
func (c *Cloudflared) Start(ctx context.Context, port int) (*Tunnel, error) {
	bin, err := c.ensureBinary(ctx)
	if err != nil {
		var xerr *output.ExitError
		if errors.As(err, &xerr) && xerr.Code == output.ExitNetwork && ctx.Err() == nil {
			return nil, hinted{err, retryLaterHint}
		}
		return nil, err
	}

	var exit *cloudflaredExit
	for attempt := 1; attempt <= cloudflaredAttempts; attempt++ {
		label := "Starting cloudflared tunnel"
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt-1) * cloudflaredRetryDelay):
			}
			label = fmt.Sprintf("Retrying cloudflared tunnel (%d/%d)", attempt, cloudflaredAttempts)
		}
		tun, err := c.startOnce(ctx, bin, port, label)
		if !errors.As(err, &exit) {
			return tun, err
		}
		if !exit.requested || ctx.Err() != nil {
			return nil, fmt.Errorf("cloudflared exited before reporting a tunnel URL: %w", exit)
		}
	}
	return nil, hinted{fmt.Errorf("cloudflared exited before reporting a tunnel URL after %d attempts: %w", cloudflaredAttempts, exit), retryLaterHint}
}

func (c *Cloudflared) ensureBinary(ctx context.Context) (string, error) {
	spec := cloudflaredSpec(runtime.GOOS)
	spec.Progress = c.Progress
	bin, xerr := binmgr.Ensure(ctx, spec)
	if xerr == nil {
		return bin, nil
	}
	if ctx.Err() != nil {
		return "", xerr
	}
	version, bin := olderCachedCloudflared()
	if bin == "" {
		return "", xerr
	}
	w := c.Stderr
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, "warning: %s; using cached cloudflared %s instead, which is outdated (the next run will try to download %s again)\n",
		xerr.Error(), version, cloudflaredVersion)
	return bin, nil
}

func olderCachedCloudflared() (version, bin string) {
	pinned, _ := parseCloudflaredVersion(cloudflaredVersion)
	var best []int
	for v, p := range binmgr.Installed("cloudflared") {
		n, ok := parseCloudflaredVersion(v)
		if !ok || slices.Compare(n, pinned) >= 0 || slices.Compare(n, best) <= 0 {
			continue
		}
		version, bin, best = v, p, n
	}
	return version, bin
}

func parseCloudflaredVersion(v string) ([]int, bool) {
	m := cloudflaredVersionRe.FindStringSubmatch(v)
	if m == nil {
		return nil, false
	}
	n := make([]int, 3)
	for i := range n {
		x, err := strconv.Atoi(m[i+1])
		if err != nil {
			return nil, false
		}
		n[i] = x
	}
	return n, true
}

type cloudflaredExit struct {
	err       error
	lastLine  string
	requested bool
}

func (e *cloudflaredExit) Error() string {
	if e.lastLine == "" {
		return e.err.Error()
	}
	return e.err.Error() + ": " + e.lastLine
}

func (e *cloudflaredExit) Unwrap() error { return e.err }

func (c *Cloudflared) startOnce(ctx context.Context, bin string, port int, label string) (*Tunnel, error) {
	step := c.Progress.Begin(label)

	cmd := exec.CommandContext(ctx, bin, "tunnel", "--url",
		fmt.Sprintf("http://localhost:%d", port), "--no-autoupdate")

	// cloudflared prints the URL to stderr; merge both streams through one pipe
	// so a single scanner sees everything.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		step.Fail()
		_ = pw.Close()
		return nil, fmt.Errorf("starting cloudflared: %w", err)
	}

	// Reap the process and unblock the scanner when it exits.
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		_ = pw.Close()
	}()

	// Scan merged output for the tunnel URL; hand it off over a channel so the
	// goroutine never shares state with startOnce (clean under -race).
	urlCh := make(chan string, 1)
	exitCh := make(chan cloudflaredExit, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		var out cloudflaredExit
		for sc.Scan() {
			line := sc.Text()
			if u := parseTrycloudflareURL(line); u != "" {
				urlCh <- u
				// Drain the rest so the process isn't blocked on a full pipe.
				_, _ = io.Copy(io.Discard, pr)
				return
			}
			if strings.Contains(strings.ToLower(line), "quick tunnel") {
				out.requested = true
			}
			if s := strings.TrimSpace(line); s != "" {
				out.lastLine = s
			}
		}
		_, _ = io.Copy(io.Discard, pr)
		exitCh <- out
	}()

	kill := func() error { return gracefulKill(cmd.Process) }

	select {
	case u := <-urlCh:
		step.Done()
		return &Tunnel{URL: u, Close: kill}, nil
	case err := <-exited:
		step.Fail()
		var exit cloudflaredExit
		select {
		case exit = <-exitCh:
		case <-urlCh:
			exit.requested = true
		}
		exit.err = err
		return nil, &exit
	case <-time.After(startupTimeout):
		step.Fail()
		_ = kill()
		return nil, hinted{fmt.Errorf("cloudflared did not report a tunnel URL within %s", startupTimeout), retryLaterHint}
	}
}

// parseTrycloudflareURL returns the trycloudflare.com URL embedded in line, or
// "" if none. Factored out for unit testing against sample cloudflared output.
func parseTrycloudflareURL(line string) string {
	return trycloudflareRe.FindString(line)
}
