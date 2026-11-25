package watch

import (
	"testing"

	"github.com/fsnotify/fsnotify"
)

func TestMergeOp(t *testing.T) {
	tests := []struct {
		name    string
		prev    fsnotify.Op
		hasPrev bool
		next    fsnotify.Op
		want    string
	}{
		{"no pending event", 0, false, fsnotify.Write, OpUpdate},
		{"create then write stays create", fsnotify.Create, true, fsnotify.Write, OpCreate},
		{"create then chmod stays create", fsnotify.Create, true, fsnotify.Chmod, OpCreate},
		{"create then remove is delete", fsnotify.Create, true, fsnotify.Remove, OpDelete},
		{"create then rename is delete", fsnotify.Create, true, fsnotify.Rename, OpDelete},
		{"write then create is create", fsnotify.Write, true, fsnotify.Create, OpCreate},
		{"write then write is update", fsnotify.Write, true, fsnotify.Write, OpUpdate},
		{"remove then create is create", fsnotify.Remove, true, fsnotify.Create, OpCreate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := changeOp(mergeOp(tt.prev, tt.hasPrev, tt.next)); got != tt.want {
				t.Fatalf("changeOp(mergeOp(%v, %v, %v)) = %q, want %q", tt.prev, tt.hasPrev, tt.next, got, tt.want)
			}
		})
	}
}
