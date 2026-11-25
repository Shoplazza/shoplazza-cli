package watch

import (
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestTakeQuiet(t *testing.T) {
	const debounce = 10 * time.Millisecond
	now := time.Unix(1000, 0)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	tests := []struct {
		name    string
		pending map[string]pending
		want    int // paths taken
	}{
		{name: "empty", pending: map[string]pending{}, want: 0},
		{name: "all quiet", pending: map[string]pending{
			"a": {op: fsnotify.Write, t: ago(debounce), first: ago(debounce)},
			"b": {op: fsnotify.Write, t: ago(2 * debounce), first: ago(3 * debounce)},
		}, want: 2},
		{name: "one still changing holds the batch", pending: map[string]pending{
			"a": {op: fsnotify.Write, t: ago(debounce), first: ago(debounce)},
			"b": {op: fsnotify.Write, t: ago(debounce / 2), first: ago(5 * debounce)},
		}, want: 0},
		{name: "never quiet is sent after the max wait", pending: map[string]pending{
			"a": {op: fsnotify.Write, t: ago(debounce / 2), first: ago(maxBatchWaitFactor * debounce)},
			"b": {op: fsnotify.Write, t: ago(0), first: ago(0)},
		}, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := len(tt.pending)
			got := takeQuiet(tt.pending, now, debounce)
			if len(got) != tt.want {
				t.Fatalf("took %d paths, want %d", len(got), tt.want)
			}
			if len(tt.pending) != n-tt.want {
				t.Fatalf("%d paths left pending, want %d", len(tt.pending), n-tt.want)
			}
		})
	}
}
