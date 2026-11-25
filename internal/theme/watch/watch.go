package watch

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
)

// WatchOptions controls the watcher behavior.
type WatchOptions struct {
	// Filter is an optional predicate; when nil, only paths ParseThemeFile
	// accepts are kept. The argument is the forward-slash relative path under srcDir.
	Filter         func(relPath string) bool
	DebounceWindow time.Duration // default 50ms
	// OnBatch, when set, receives every path that settled in the same tick as
	// one batch (sorted by path) instead of the per-file Callback handlers, so
	// one save that touches several files is pushed once.
	OnBatch func([]Change)
}

// maxBatchWaitFactor caps how long batch dispatch waits for quiet: once the
// oldest pending change is this many debounce windows old, the batch is sent
// even though files are still changing (e.g. a build writing continuously).
const maxBatchWaitFactor = 20

// Change ops reported to OnBatch.
const (
	OpCreate = "create"
	OpUpdate = "update"
	OpDelete = "delete"
)

// Change is one settled file change in a batch.
type Change struct {
	Op      string // create | update | delete
	RelPath string
}

// changeOp maps an fsnotify op to a Change op; "" for ops that are not file
// changes.
func changeOp(op fsnotify.Op) string {
	switch {
	case op&fsnotify.Create == fsnotify.Create:
		return OpCreate
	case op&fsnotify.Remove == fsnotify.Remove || op&fsnotify.Rename == fsnotify.Rename:
		return OpDelete
	case op&fsnotify.Write == fsnotify.Write || op&fsnotify.Chmod == fsnotify.Chmod:
		return OpUpdate
	}
	return ""
}

// mergeOp folds a new event into the one still pending for the same path. A
// pending Create survives later Write/Chmod events (a new file's content write
// would otherwise turn it into an update); Remove/Rename still win.
func mergeOp(prev fsnotify.Op, hasPrev bool, next fsnotify.Op) fsnotify.Op {
	if hasPrev && prev&fsnotify.Create == fsnotify.Create &&
		next&(fsnotify.Remove|fsnotify.Rename) == 0 {
		return prev | next
	}
	return next
}

// Callback holds the event handlers. Each fires sequentially from one internal
// goroutine, so keep them quick or events may be dropped. The same relPath may
// fire 1-3 times within the debounce window on editor save-then-rename. OnError
// is optional and fires for fsnotify error-channel events; when nil they are dropped.
type Callback struct {
	OnCreate func(relPath string)
	OnUpdate func(relPath string)
	OnDelete func(relPath string)
	OnError  func(error)
}

// Watch starts an fsnotify-based recursive watcher on the 8 standard theme
// directories under srcDir. Returns a stop func; calling it stops the watcher
// and closes the fsnotify resources. stop() is idempotent.
func Watch(srcDir string, opts WatchOptions, cb Callback) (func(), error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"assets", "blocks", "config", "layout", "locales", "sections", "snippets", "templates"} {
		full := filepath.Join(srcDir, d)
		if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := addDirRecursive(w, full); err != nil {
			_ = w.Close()
			return nil, err
		}
	}

	debounce := opts.DebounceWindow
	if debounce <= 0 {
		debounce = 50 * time.Millisecond
	}
	// Floor: the dispatch ticker runs at debounce/2 and time.NewTicker panics
	// on a non-positive duration, so keep the tick at least 1ms.
	if debounce < 2*time.Millisecond {
		debounce = 2 * time.Millisecond
	}
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = w.Close()
		})
	}

	mu := &sync.Mutex{}
	pendingMap := map[string]pending{}

	go func() {
		ticker := time.NewTicker(debounce / 2)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if ev.Op&fsnotify.Create == fsnotify.Create {
					// A new directory is watch-tree maintenance only: recurse
					// into it but don't dispatch — a dir create is not a file change.
					if fi, err := os.Stat(ev.Name); err == nil && fi.IsDir() {
						if aerr := addDirRecursive(w, ev.Name); aerr != nil && cb.OnError != nil {
							cb.OnError(aerr)
						}
						continue
					}
				}
				rel, err := filepath.Rel(srcDir, ev.Name)
				if err != nil {
					continue
				}
				relSlash := filepath.ToSlash(rel)
				if opts.Filter != nil {
					if !opts.Filter(relSlash) {
						continue
					}
				} else {
					if _, _, err := doc.ParseThemeFile(relSlash); err != nil {
						continue
					}
				}
				mu.Lock()
				prev, ok := pendingMap[relSlash]
				now := time.Now()
				first := now
				if ok {
					first = prev.first
				}
				pendingMap[relSlash] = pending{op: mergeOp(prev.op, ok, ev.Op), t: now, first: first}
				mu.Unlock()
			case <-ticker.C:
				now := time.Now()
				mu.Lock()
				var ready map[string]pending
				if opts.OnBatch != nil {
					ready = takeQuiet(pendingMap, now, debounce)
				} else {
					ready = takeSettled(pendingMap, now, debounce)
				}
				mu.Unlock()
				if opts.OnBatch != nil {
					if batch := toBatch(ready); len(batch) > 0 {
						opts.OnBatch(batch)
					}
					continue
				}
				for relSlash, p := range ready {
					switch changeOp(p.op) {
					case OpCreate:
						if cb.OnCreate != nil {
							cb.OnCreate(relSlash)
						}
					case OpDelete:
						if cb.OnDelete != nil {
							cb.OnDelete(relSlash)
						}
					case OpUpdate:
						if cb.OnUpdate != nil {
							cb.OnUpdate(relSlash)
						}
					}
				}
			case err, ok := <-w.Errors:
				if !ok {
					return
				}
				if cb.OnError != nil {
					cb.OnError(err)
				}
			}
		}
	}()
	return stop, nil
}

// pending is a path change waiting out the debounce window.
type pending struct {
	op    fsnotify.Op
	t     time.Time // last event
	first time.Time // first event since the path became pending
}

// takeSettled removes and returns the paths whose last event is at least
// debounce old (per-file dispatch).
func takeSettled(m map[string]pending, now time.Time, debounce time.Duration) map[string]pending {
	ready := make(map[string]pending)
	for k, v := range m {
		if now.Sub(v.t) >= debounce {
			ready[k] = v
			delete(m, k)
		}
	}
	return ready
}

// takeQuiet removes and returns every pending path once none changed for
// debounce (batch dispatch): a save touching several files is one batch.
// Changes that never go quiet are still sent once the oldest pending one has
// waited maxBatchWaitFactor debounce windows.
func takeQuiet(m map[string]pending, now time.Time, debounce time.Duration) map[string]pending {
	quiet, overdue := true, false
	for _, v := range m {
		if now.Sub(v.t) < debounce {
			quiet = false
		}
		if now.Sub(v.first) >= maxBatchWaitFactor*debounce {
			overdue = true
		}
	}
	if !quiet && !overdue {
		return nil
	}
	ready := make(map[string]pending, len(m))
	for k, v := range m {
		ready[k] = v
		delete(m, k)
	}
	return ready
}

// toBatch turns the settled paths of one tick into a batch sorted by path.
func toBatch(ready map[string]pending) []Change {
	out := make([]Change, 0, len(ready))
	for rel, p := range ready {
		if op := changeOp(p.op); op != "" {
			out = append(out, Change{Op: op, RelPath: rel})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out
}

func addDirRecursive(w *fsnotify.Watcher, root string) error {
	return filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() {
			return nil
		}
		base := filepath.Base(p)
		if strings.HasPrefix(base, ".") && p != root {
			return filepath.SkipDir
		}
		return w.Add(p)
	})
}
