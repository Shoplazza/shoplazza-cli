package themedev

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/doc"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/theme/watch"
)

// recordDevDocMethods spins a server that records every method hitting the
// dev-doc endpoint and answers {}.
func recordDevDocMethods(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	methods := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*methods = append(*methods, r.Method)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, methods
}

// TestSyncFile_BinaryContentSkipped: invalid UTF-8 (binary assets) must
// NEVER ride the JSON dev-doc body — every non-UTF-8 byte would be mangled to
// U+FFFD on the wire (live-verified). The change is skipped, NO dev-doc call
// is made, and a one-line [skip] warning points at the bundle-upload path
// (mirrors themes serve's handleSync guard).
func TestSyncFile_BinaryContentSkipped(t *testing.T) {
	themeApp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(themeApp, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	binary := []byte{0x89, 0x50, 0x4e, 0x47, 0xff, 0xfe, 0x00, 0x80} // PNG-ish, invalid UTF-8
	if err := os.WriteFile(filepath.Join(themeApp, "assets", "logo.png"), binary, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, methods := recordDevDocMethods(t)
	var out, errLog strings.Builder
	for _, op := range []string{"create", "update"} {
		SyncFile(context.Background(), client.New(srv.URL), "tex_1", themeApp,
			op, "assets/logo.png", doc.NewDeduper(), &out, &errLog)
	}

	if len(*methods) != 0 {
		t.Errorf("binary file must not hit the dev-doc API; methods=%v", *methods)
	}
	if !strings.Contains(errLog.String(), "[skip]") || !strings.Contains(errLog.String(), "binary") {
		t.Errorf("expected a [skip] ... binary warning, got: %q", errLog.String())
	}
	if !strings.Contains(errLog.String(), "te build") {
		t.Errorf("warning should point at the bundle-upload path ('te build'), got: %q", errLog.String())
	}
	if strings.Contains(out.String(), "synced") {
		t.Errorf("skipped file must not be reported as synced: %q", out.String())
	}
}

// TestSyncFile_TextStillSyncs: the guard must not block normal text files.
func TestSyncFile_TextStillSyncs(t *testing.T) {
	themeApp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(themeApp, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themeApp, "assets", "x.css"), []byte("/* ok */"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, methods := recordDevDocMethods(t)
	var out, errLog strings.Builder
	SyncFile(context.Background(), client.New(srv.URL), "tex_1", themeApp,
		"update", "assets/x.css", doc.NewDeduper(), &out, &errLog)
	if len(*methods) != 1 || (*methods)[0] != http.MethodPatch {
		t.Fatalf("expected one PATCH for a text file, got %v (stderr: %q)", *methods, errLog.String())
	}
	if !strings.Contains(out.String(), "synced (update): assets/x.css") {
		t.Errorf("expected synced line, got %q", out.String())
	}
}

// TestNewFilter_NestedPathSkippedWithNote: paths deeper than <dir>/<file>
// pass ParseThemeFile but DevDocTarget (v1 parity, pinned) would derive an
// unknown type from the middle directory — the filter must reject them, with
// a single stderr note for the first occurrence.
func TestNewFilter_NestedPathSkippedWithNote(t *testing.T) {
	var note strings.Builder
	filter := NewFilter(&note)

	if filter("assets/sub/img.png") {
		t.Fatal("nested path must be filtered out")
	}
	if !strings.Contains(note.String(), "assets/sub/img.png") || !strings.Contains(note.String(), "[skip]") {
		t.Fatalf("expected a one-line note naming the nested path, got %q", note.String())
	}
	before := note.Len()
	if filter("snippets/deep/x.liquid") {
		t.Fatal("nested path must be filtered out")
	}
	if note.Len() != before {
		t.Fatalf("note must be printed once, got more output: %q", note.String())
	}

	// flat paths keep flowing; build output and non-theme files stay filtered
	if !filter("assets/app.css") || !filter("blocks/foo.liquid") {
		t.Fatal("flat theme files must pass the filter")
	}
	if filter("assets/assets-manifest.json") {
		t.Fatal("assets-manifest.json is build output and must be filtered")
	}
	if filter("README.md") {
		t.Fatal("non-theme files must be filtered")
	}
}

// devDocServer answers dev-doc calls, failing the paths in fail, and records
// "METHOD location" per call plus whether a full dev-doctree push happened.
type devDocServer struct {
	mu       sync.Mutex
	calls    []string
	doctree  int
	failLocs map[string]bool
}

func (s *devDocServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/dev-doctree"):
			s.doctree++
			_, _ = w.Write([]byte(`{}`)) // no task_id: synchronous success
		case strings.HasSuffix(r.URL.Path, "/file/sign"):
			_, _ = w.Write([]byte(`{"write_host":"` + "http://" + r.Host + `/upload","read_host":"https://read/","policy":"P","access_id":"A","sign":"S"}`))
		case r.URL.Path == "/upload":
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/dev-doc"):
			loc := r.URL.Query().Get("location")
			if loc == "" {
				var b struct {
					Location string `json:"location"`
				}
				_ = jsonDecode(r, &b)
				loc = b.Location
			}
			s.calls = append(s.calls, r.Method+" "+loc)
			if s.failLocs[loc] {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}
}

func TestSyncBatch(t *testing.T) {
	binary := []byte{0xff, 0xfe, 0x00}
	cases := []struct {
		name        string
		files       map[string][]byte
		synced      map[string][]byte // recorded as already pushed
		changes     []watch.Change
		failLocs    map[string]bool
		wantCalls   int
		wantDoctree int
		wantRefresh bool
	}{
		{name: "two files, one push each, one refresh",
			files:     map[string][]byte{"blocks/a.liquid": []byte("a"), "assets/b.css": []byte("b")},
			changes:   []watch.Change{{Op: watch.OpUpdate, RelPath: "assets/b.css"}, {Op: watch.OpCreate, RelPath: "blocks/a.liquid"}},
			wantCalls: 2, wantRefresh: true},
		{name: "delete",
			changes:   []watch.Change{{Op: watch.OpDelete, RelPath: "blocks/gone.liquid"}},
			wantCalls: 1, wantRefresh: true},
		{name: "binary file re-pushes the whole tree",
			files:     map[string][]byte{"assets/logo.png": binary, "blocks/a.liquid": []byte("a")},
			changes:   []watch.Change{{Op: watch.OpUpdate, RelPath: "assets/logo.png"}, {Op: watch.OpUpdate, RelPath: "blocks/a.liquid"}},
			wantCalls: 1, wantDoctree: 1, wantRefresh: true},
		{name: "unchanged binary file is skipped",
			files:     map[string][]byte{"assets/logo.png": binary, "blocks/a.liquid": []byte("a")},
			synced:    map[string][]byte{"assets/logo.png": binary},
			changes:   []watch.Change{{Op: watch.OpUpdate, RelPath: "assets/logo.png"}, {Op: watch.OpUpdate, RelPath: "blocks/a.liquid"}},
			wantCalls: 1, wantRefresh: true},
		{name: "changed binary file still re-pushes",
			files:       map[string][]byte{"assets/logo.png": binary},
			synced:      map[string][]byte{"assets/logo.png": {0xff}},
			changes:     []watch.Change{{Op: watch.OpUpdate, RelPath: "assets/logo.png"}},
			wantDoctree: 1, wantRefresh: true},
		{name: "too many failures re-push the whole tree",
			files: map[string][]byte{"blocks/1.liquid": []byte("1"), "blocks/2.liquid": []byte("2"),
				"blocks/3.liquid": []byte("3"), "blocks/4.liquid": []byte("4")},
			changes: []watch.Change{{Op: watch.OpUpdate, RelPath: "blocks/1.liquid"}, {Op: watch.OpUpdate, RelPath: "blocks/2.liquid"},
				{Op: watch.OpUpdate, RelPath: "blocks/3.liquid"}, {Op: watch.OpUpdate, RelPath: "blocks/4.liquid"}},
			failLocs:  map[string]bool{"1.liquid": true, "2.liquid": true, "3.liquid": true, "4.liquid": true},
			wantCalls: 4, wantDoctree: 1, wantRefresh: true},
		{name: "a few failures stay per-file, nothing pushed means no refresh",
			files:     map[string][]byte{"blocks/1.liquid": []byte("1")},
			changes:   []watch.Change{{Op: watch.OpUpdate, RelPath: "blocks/1.liquid"}},
			failLocs:  map[string]bool{"1.liquid": true},
			wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			for rel, b := range tc.files {
				p := filepath.Join(src, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s := &devDocServer{failLocs: tc.failLocs}
			srv := httptest.NewServer(s.handler(t))
			defer srv.Close()
			var log strings.Builder
			dedup := doc.NewDeduper()
			for rel, b := range tc.synced {
				dedup.Record(rel, b)
			}
			tg := Target{Store: client.New(srv.URL), HTTPClient: srv.Client(), ExtensionID: "tex_1", Name: "banner",
				SrcDir: src, OutDir: t.TempDir(), Dedup: dedup, Filter: NewFilter(&log)}
			got := SyncBatch(context.Background(), tg, tc.changes, &log)
			if got != tc.wantRefresh {
				t.Errorf("refresh = %v, want %v (log %q)", got, tc.wantRefresh, log.String())
			}
			if len(s.calls) != tc.wantCalls || s.doctree != tc.wantDoctree {
				t.Errorf("calls = %v, doctree = %d; want %d calls, %d doctree (log %q)", s.calls, s.doctree, tc.wantCalls, tc.wantDoctree, log.String())
			}
		})
	}
}

func jsonDecode(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }

// TestPushFull_RemovesZip: the zip of a full re-push is removed whether the
// push succeeds or fails.
func TestPushFull_RemovesZip(t *testing.T) {
	cases := []struct {
		name    string
		failAt  string // path suffix answering 500; "" = success
		wantErr bool
	}{
		{name: "success"},
		{name: "upload sign fails", failAt: "/file/sign", wantErr: true},
		{name: "dev-doctree fails", failAt: "/dev-doctree", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			if err := os.MkdirAll(filepath.Join(src, "blocks"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, "blocks", "a.liquid"), []byte("a"), 0o644); err != nil {
				t.Fatal(err)
			}
			s := &devDocServer{}
			ok := s.handler(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.failAt != "" && strings.HasSuffix(r.URL.Path, tc.failAt) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
					return
				}
				ok(w, r)
			}))
			defer srv.Close()
			out := t.TempDir()
			tg := Target{Store: client.New(srv.URL), HTTPClient: srv.Client(), ExtensionID: "tex_1", Name: "banner",
				SrcDir: src, OutDir: out, MaxPolls: 1}
			if ex := PushFull(context.Background(), tg); (ex != nil) != tc.wantErr {
				t.Fatalf("PushFull = %v, wantErr %v", ex, tc.wantErr)
			}
			left, _ := filepath.Glob(filepath.Join(out, "*.zip"))
			if len(left) != 0 {
				t.Fatalf("zip left behind: %v", left)
			}
		})
	}
}
