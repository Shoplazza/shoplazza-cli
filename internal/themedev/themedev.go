// Package themedev syncs theme extension sources to a store's dev documents
// (the dev-only channel that previews read via ext_debug, never a version):
// per-file dev-doc pushes for watched changes, batched, with a full dev-doctree
// re-push when per-file sync cannot carry a batch. Shared by `te serve` and
// `app dev`.
package themedev

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/app"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/ossupload"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/watch"
	te "github.com/Shoplazza/shoplazza-cli/v2/internal/themeext"
)

const (
	// MaxBatchFailures is how many per-file failures one batch tolerates before
	// the whole tree is re-pushed instead.
	MaxBatchFailures = 3
	// uploadTimeout bounds one OSS upload of the zipped sources.
	uploadTimeout = 60 * time.Second
)

// NewFilter keeps only files the per-file dev-doc API can address: valid
// theme files directly under one type dir (<dir>/<file>); editor temp/swap and
// assets-manifest.json (build output) are dropped. Nested paths are rejected
// because DevDocTarget derives (type, location) from the immediate parent dir,
// so assets/sub/img.png would be sent as type "sub" the API doesn't know; a
// one-time stderr note explains the first skip. The returned func may run on the
// watcher goroutine and the seeding walk, so the note is guarded by a sync.Once.
func NewFilter(stderr io.Writer) func(string) bool {
	var nestedNote sync.Once
	return func(rel string) bool {
		_, loc, err := doc.ParseThemeFile(rel)
		if err != nil {
			return false
		}
		if strings.Contains(loc, "/") {
			nestedNote.Do(func() {
				fmt.Fprintf(stderr, "[skip] %s: nested paths are not supported by the dev-doc API — keep files directly under the type directory\n", rel)
			})
			return false
		}
		if doc.IsEditorTemp(rel) { // skip editor temp/swap/backup (e.g. *.sb-XXXX atomic-save), as themes serve does
			return false
		}
		return path.Base(rel) != "assets-manifest.json"
	}
}

// Seed records every file under srcDir that filter keeps as already synced,
// right after a full dev-doctree push, so metadata-only events whose content
// is unchanged are not pushed again.
func Seed(dedup *doc.Deduper, srcDir string, filter func(string) bool) {
	_ = filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(srcDir, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if !filter(relSlash) {
			return nil
		}
		if b, e := os.ReadFile(p); e == nil {
			dedup.Record(relSlash, b)
		}
		return nil
	})
}

type syncResult int

const (
	syncDone      syncResult = iota // pushed
	syncUnchanged                   // content identical to the last push
	syncBinary                      // not UTF-8: the per-file API cannot carry it
	syncFailed
)

// syncFile pushes one change through the per-file dev-doc API. Failures are
// written to errW; nothing is printed for a binary file (callers decide).
func syncFile(ctx context.Context, store *client.Client, extensionID, srcDir, op, rel string, dedup *doc.Deduper, errW io.Writer) syncResult {
	fileType, location := te.DevDocTarget(rel)
	var ex *output.ExitError
	switch op {
	case watch.OpCreate, watch.OpUpdate:
		content, rErr := os.ReadFile(filepath.Join(srcDir, filepath.FromSlash(rel)))
		if rErr != nil {
			_, _ = fmt.Fprintf(errW, "read %s: %v\n", rel, rErr)
			return syncFailed
		}
		// Checked first so an unchanged binary file (a metadata-only event)
		// does not force a full re-push.
		if dedup.Unchanged(rel, content) {
			return syncUnchanged
		}
		// Invalid UTF-8 (binary asset) must NEVER ride the JSON dev-doc body —
		// every non-UTF-8 byte would be mangled to U+FFFD on the wire.
		if !utf8.Valid(content) {
			return syncBinary
		}
		// Upsert: PATCH, and create-on-missing. The watcher can't reliably tell
		// create from update for atomic-save editors, and the bulk dev-doctree push
		// doesn't seed the per-file dev-doc store — so a plain PATCH 404s on first touch.
		ex = te.UpsertDevDocFile(ctx, store, extensionID, fileType, location, string(content))
		if ex == nil {
			dedup.Record(rel, content) // record only on success so failures retry
		}
	case watch.OpDelete:
		ex = te.DeleteDevDocFile(ctx, store, extensionID, fileType, location)
		if ex == nil {
			dedup.Forget(rel)
		}
	}
	if ex != nil {
		_, _ = fmt.Fprintf(errW, "%s %s failed: %v\n", op, rel, ex)
		return syncFailed
	}
	return syncDone
}

// SyncFile pushes one watched change (te serve). Errors are reported and
// swallowed — the dev loop must survive a transient per-file failure. The
// success line goes to okW, failures and skip notes to errW.
func SyncFile(ctx context.Context, store *client.Client, extensionID, srcDir, op, rel string, dedup *doc.Deduper, okW, errW io.Writer) {
	switch syncFile(ctx, store, extensionID, srcDir, op, rel, dedup, errW) {
	case syncBinary:
		_, _ = fmt.Fprintf(errW, "[skip] %s: binary file — restart 'te serve' (or run 'te build') to push it via the bundle upload\n", rel)
	case syncDone:
		_, _ = fmt.Fprintf(okW, "synced (%s): %s\n", op, rel)
	}
}

// Target is one theme extension whose sources sync to its dev documents.
type Target struct {
	Store       *client.Client
	HTTPClient  *http.Client // for the OSS upload of a full re-push
	ExtensionID string       // the private source id on the current store
	Name        string
	SrcDir      string // the directory the extension is built from
	OutDir      string // where full re-push zips go
	Dedup       *doc.Deduper
	Filter      func(string) bool
	// PollInterval/MaxPolls bound the dev-doctree task wait of a full re-push.
	PollInterval time.Duration
	MaxPolls     int
}

// SyncBatch pushes one batch of changes and reports whether the dev documents
// changed (the preview should reload). A binary file in the batch, or more
// than MaxBatchFailures failed files, falls back to a full re-push.
func SyncBatch(ctx context.Context, t Target, changes []watch.Change, w io.Writer) bool {
	var pushed, failed int
	needFull := false
	for _, c := range changes {
		switch syncFile(ctx, t.Store, t.ExtensionID, t.SrcDir, c.Op, c.RelPath, t.Dedup, w) {
		case syncDone:
			pushed++
		case syncFailed:
			failed++
		case syncBinary:
			needFull = true
		}
	}
	if needFull || failed > MaxBatchFailures {
		if ex := PushFull(ctx, t); ex != nil {
			_, _ = fmt.Fprintf(w, "%s: full re-push failed: %v\n", t.Name, ex)
			return pushed > 0
		}
		Seed(t.Dedup, t.SrcDir, t.Filter)
		_, _ = fmt.Fprintf(w, "%s: re-pushed all files\n", t.Name)
		return true
	}
	if pushed > 0 {
		_, _ = fmt.Fprintf(w, "%s: synced %d file(s)\n", t.Name, pushed)
	}
	return pushed > 0
}

// PushFull zips the extension sources, uploads them and pushes the whole dev
// tree (no version is created).
func PushFull(ctx context.Context, t Target) *output.ExitError {
	zipPath, err := app.ZipTheme(t.SrcDir, t.OutDir, t.Name)
	if err != nil {
		return output.ErrInternal("zip theme extension %q: %v", t.Name, err)
	}
	defer func() { _ = os.Remove(zipPath) }()
	httpc := t.HTTPClient
	if httpc == nil {
		httpc = &http.Client{Timeout: uploadTimeout}
	}
	up := &ossupload.Uploader{Client: t.Store, HTTPClient: httpc}
	resourceURL, ex := up.Upload(ctx, zipPath)
	if ex != nil {
		return ex
	}
	return app.PushDevDoctree(ctx, t.Store, t.ExtensionID, resourceURL, t.PollInterval, t.MaxPolls)
}
