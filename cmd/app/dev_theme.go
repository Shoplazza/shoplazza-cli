package appcmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/app/project"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/watch"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/themedev"
)

const (
	// devLiveReloadPort avoids themes serve's 21647 so both can run at once.
	devLiveReloadPort = 21648
	// The preview only injects the livereload script for ports in this range.
	liveReloadPortMin = 1024
	liveReloadPortMax = 65535
	// devWatchDebounce covers editors that write a temp file then rename, and
	// formatters that write a second time.
	devWatchDebounce = 150 * time.Millisecond
	devUploadTimeout = 60 * time.Second
)

func validateLiveReloadPort(port int) *output.ExitError {
	if port < liveReloadPortMin || port > liveReloadPortMax {
		return output.ErrWithHint(output.ExitValidation, output.TypeValidation,
			fmt.Sprintf("--livereload-port %d is out of range", port),
			fmt.Sprintf("use a port between %d and %d", liveReloadPortMin, liveReloadPortMax)).WithParam("livereload-port")
	}
	return nil
}

// devPreviewURL is the storefront preview that reads the extension's dev
// documents (ext_debug = its private source id on this store) and reloads on
// every push (ext_livereload = the local livereload port).
func devPreviewURL(domain, themeID, extensionID string, port int) string {
	if themeID == "" {
		themeID = "<theme-id>"
	}
	return fmt.Sprintf("https://%s?preview_theme_id=%s&ext_debug=%s&ext_livereload=%d", domain, themeID, extensionID, port)
}

// themeDevSession is the running hot-reload for app dev's theme extensions.
type themeDevSession struct {
	lr    *watch.LiveReloadServer
	stops []func()
	errs  chan error // fatal watcher errors
}

func (s *themeDevSession) Stop() {
	for _, stop := range s.stops {
		stop()
	}
	if s.lr != nil {
		_ = s.lr.Close()
	}
}

// themeDevTargets pairs each theme extension app dev reported with its local
// source directory (theme-app/ when present, like the build).
func themeDevTargets(root string, locals []app.LocalExt, exts []app.DeployedExt, store *client.Client, w io.Writer) []themedev.Target {
	dirByName := make(map[string]string, len(locals))
	for _, l := range locals {
		if l.Type == "theme" {
			dirByName[l.Name] = l.Dir
		}
	}
	var out []themedev.Target
	for _, e := range exts {
		dir, ok := dirByName[e.Name]
		if e.Type != "theme" || !ok || e.ExtensionID == "" {
			continue
		}
		src := filepath.Join(root, project.ExtensionsDir, dir)
		if sub := filepath.Join(src, "theme-app"); isDirPath(sub) {
			src = sub
		}
		out = append(out, themedev.Target{
			Store: store, HTTPClient: &http.Client{Timeout: devUploadTimeout},
			ExtensionID: e.ExtensionID, Name: e.Name, SrcDir: src,
			OutDir: filepath.Join(root, "app-deploy"), Dedup: doc.NewDeduper(), Filter: themedev.NewFilter(w),
			PollInterval: app.ThemeVersionTaskPollInterval, MaxPolls: app.ThemeVersionTaskMaxPolls,
		})
	}
	return out
}

// startThemeDev serves livereload on port and watches each target: one save
// is pushed as one batch to the dev documents, then the preview reloads once.
// Nothing starts without targets.
func startThemeDev(ctx context.Context, targets []themedev.Target, port int, w io.Writer) (*themeDevSession, error) {
	s := &themeDevSession{errs: make(chan error, 1)}
	if len(targets) == 0 {
		return s, nil
	}
	s.lr = watch.NewLiveReloadServer(port)
	if err := s.lr.Start(ctx); err != nil {
		return nil, theme.ErrLiveReloadBindFailed(port, err)
	}
	for _, t := range targets {
		// The dev-doctree push just uploaded everything: start from that state.
		themedev.Seed(t.Dedup, t.SrcDir, t.Filter)
		stop, err := watch.Watch(t.SrcDir, watch.WatchOptions{
			Filter:         t.Filter,
			DebounceWindow: devWatchDebounce,
			OnBatch: func(changes []watch.Change) {
				if themedev.SyncBatch(ctx, t, changes, w) {
					_ = s.lr.Refresh("")
				}
			},
		}, watch.Callback{OnError: func(werr error) {
			select {
			case s.errs <- werr:
			default:
			}
		}})
		if err != nil {
			s.Stop()
			return nil, theme.ErrWatcherFatal(err)
		}
		s.stops = append(s.stops, stop)
	}
	return s, nil
}

// printThemeDevBanner lists each theme extension's preview URL.
func printThemeDevBanner(w io.Writer, domain, themeID string, targets []themedev.Target, port int) {
	if len(targets) == 0 {
		return
	}
	fmt.Fprintln(w, "\nTheme extensions: saved files are pushed to the dev preview only (store buyers do not see them).")
	for _, t := range targets {
		fmt.Fprintf(w, "  %s: %s\n", t.Name, devPreviewURL(domain, themeID, t.ExtensionID, port))
	}
	if themeID == "" {
		fmt.Fprintln(w, "  Replace <theme-id> with a theme of this store (shoplazza themes list), or re-run with --theme-id.")
	}
	fmt.Fprintln(w, "  Dev documents are one per extension: two people running app dev on it overwrite each other.")
}

func isDirPath(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
