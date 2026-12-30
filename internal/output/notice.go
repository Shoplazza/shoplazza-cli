package output

import "maps"

// pendingNotice is the agent-facing "_notice" block merged into the top level
// of json success, error and dry-run envelopes (never pretty/table/ndjson —
// those aren't the machine envelope).
var (
	pendingNotice map[string]any
	noticeShown   bool
)

// SetNotice registers the _notice block. A nil or empty map clears it. Call
// once, before command execution.
func SetNotice(n map[string]any) {
	if len(n) == 0 {
		n = nil
	}
	pendingNotice, noticeShown = n, false
}

// NoticeShown reports whether an envelope has carried the notice.
func NoticeShown() bool { return noticeShown }

func withNotice(envelope map[string]any) map[string]any {
	if pendingNotice == nil {
		return envelope
	}
	envelope = maps.Clone(envelope)
	envelope["_notice"] = pendingNotice
	return envelope
}
