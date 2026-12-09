package themes

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
)

// batch-ops translation layer for themes +edit: --ops entries map to
// ThemeOperation entries of one batch-operations request; ops apply and
// persist independently server-side.
//
// Server grammar constraints:
//   - block paths use dot indexes ("sid.blocks.0"), not brackets
//   - block props merge via replace_props with a block dot-path (the server's
//     update_slot swaps child slots — a different op)
//   - add_section appends to the page flow, or with target + position inserts
//     next to target in its group; move_section never crosses groups
//   - the server assigns section ids; client-supplied ids are ignored

// serverOp is one translated ThemeOperation plus its source op index.
type serverOp struct {
	entry  map[string]any
	source int
}

// dotBlockPath renders a parsed block target in the server's dot-index grammar.
func dotBlockPath(ref targetRef) string {
	var b strings.Builder
	b.WriteString(ref.SectionID)
	for _, i := range ref.ParentPath {
		fmt.Fprintf(&b, ".blocks.%d", i)
	}
	fmt.Fprintf(&b, ".blocks.%d", ref.BlockIndex)
	return b.String()
}

// dotContainerPath renders a parsed container target in dot-index grammar.
func dotContainerPath(ref targetRef) string {
	var b strings.Builder
	b.WriteString(ref.SectionID)
	for _, i := range ref.ParentPath {
		fmt.Fprintf(&b, ".blocks.%d", i)
	}
	b.WriteString(".blocks")
	return b.String()
}

// resolveMoveRef translates a position or numeric to_index into the server's
// {position, move_target} pair; inner==nil (dry-run) yields placeholders.
func resolveMoveRef(inner map[string]any, op editOp) (string, string) {
	if op.Position != "" {
		if kind, sid, ok := splitPosition(op.Position); ok { // after:<sid> / before:<sid>
			return kind, sid
		}
		// first / last resolve against the area layout
		if inner == nil {
			if op.Position == "first" {
				return "before", "<first_section_id>"
			}
			return "after", "<last_section_id>"
		}
		grp := sectionArea(inner, op.ref.SectionID)
		if grp == "" {
			grp = "page"
		}
		list := movableIn(sectionsByArea(inner)[grp])
		if len(list) == 0 {
			return "", ""
		}
		if op.Position == "first" {
			return "before", anyToString(list[0]["id"])
		}
		return "after", anyToString(list[len(list)-1]["id"])
	}
	// numeric to_index: approximate as "before the section currently at n"
	// (tail indexes clamp to after-last).
	if op.ToIndex == nil {
		return "", ""
	}
	if inner == nil {
		return "before", "<section_id_at_to_index>"
	}
	grp := sectionArea(inner, op.ref.SectionID)
	if grp == "" {
		grp = "page"
	}
	list := movableIn(sectionsByArea(inner)[grp])
	n := *op.ToIndex
	switch {
	case len(list) == 0:
		return "", ""
	case n <= 0:
		return "before", anyToString(list[0]["id"])
	case n >= len(list)-1:
		return "after", anyToString(list[len(list)-1]["id"])
	default:
		return "before", anyToString(list[n]["id"])
	}
}

// movableIn drops the layout-fixed header/footer from an area list: it is not
// an anchor the server resolves, so first/last and to_index skip it.
func movableIn(list []map[string]any) []map[string]any {
	return slices.DeleteFunc(slices.Clone(list), isFixedEdge)
}

// sectionValue builds the add_section value object for a plain (non-pb) add;
// settings and blocks come from the op's value when given (the server fills
// schema defaults for the rest).
func sectionValue(op editOp) map[string]any {
	value := map[string]any{"type": op.Name, "name": op.Name, "settings": map[string]any{}, "blocks": []any{}}
	for _, k := range []string{"settings", "blocks"} {
		if v, ok := op.Value[k]; ok {
			value[k] = v
		}
	}
	return value
}

// predecessorOf returns the section before sid in its area, ignoring skip ("" if none).
func predecessorOf(inner map[string]any, sid, skip string) string {
	if inner == nil {
		return ""
	}
	grp := sectionArea(inner, sid)
	if grp == "" {
		grp = "page"
	}
	list := sectionsByArea(inner)[grp]
	for i, m := range list {
		if anyToString(m["id"]) != sid {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if id := anyToString(list[j]["id"]); id != skip {
				return id
			}
		}
		return ""
	}
	return ""
}

// toIndexIDOf turns a {position, move_target} pair into to_index_id ("" = first).
func toIndexIDOf(inner map[string]any, position, moveTarget, moved string) (string, bool) {
	switch position {
	case "after":
		return moveTarget, true
	case "before":
		if inner == nil {
			return "", false
		}
		return predecessorOf(inner, moveTarget, moved), true
	}
	return "", false
}

// translateOps maps validated +edit ops onto server ThemeOperation entries.
func translateOps(ops []editOp, inner map[string]any) ([]serverOp, map[int]string, error) {
	var entries []serverOp
	newTargets := map[int]string{}
	// Appends earlier in this batch, per container dot-path: the page snapshot
	// is pre-batch, so two appends into one container would otherwise both
	// report — and count against max_blocks at — the same index.
	appended := map[string]int{}
	fail := func(i int, format string, args ...any) error {
		e := output.ErrValidation("op #%d (%s): %s", i, ops[i].Op, fmt.Sprintf(format, args...)).
			WithField("invalid_op", i)
		if ex := opExamples[ops[i].Op]; ex != "" {
			e = e.WithField("example", ex)
		}
		return e
	}

	for i, op := range ops {
		switch op.Op {
		case "update_slot":
			// Block props go through replace_props with a block dot-path;
			// the server's own update_slot swaps child slots.
			entries = append(entries, serverOp{map[string]any{
				"op": "replace_props", "target": dotBlockPath(op.ref), "props": op.Props,
			}, i})
		case "replace_props":
			entries = append(entries, serverOp{map[string]any{
				"op": "replace_props", "target": op.ref.SectionID, "props": op.Props,
			}, i})
		case "append_array_item":
			path := dotContainerPath(op.ref)
			if inner != nil { // schema gate + new_target echo need page data
				section := findSectionByID(inner, op.ref.SectionID)
				if section == nil {
					return nil, nil, fail(i, "section %q not found on this page", op.ref.SectionID)
				}
				container, children, err := containerAt(section, op.ref.ParentPath)
				if err != nil {
					return nil, nil, fail(i, "%v", err)
				}
				at := len(children) + appended[path]
				if err := validateAppend(inner, container, op.Value, at); err != nil {
					return nil, nil, fail(i, "%v", err)
				}
				newTargets[i] = fmt.Sprintf("%s[%d]", op.Target, at)
				appended[path]++
			}
			entries = append(entries, serverOp{map[string]any{
				"op": "append_array_item", "target": path, "value": op.Value,
			}, i})
		case "remove_array_item":
			entries = append(entries, serverOp{map[string]any{
				"op": "remove_array_item", "target": dotBlockPath(op.ref),
			}, i})
		case "move_array_item":
			at, ierr := moveItemIndex(&ops[i])
			if ierr != nil {
				return nil, nil, fail(i, "%v", ierr)
			}
			if inner != nil { // range-check the container before spending a call
				section := findSectionByID(inner, op.ref.SectionID)
				if section == nil {
					return nil, nil, fail(i, "section %q not found on this page", op.ref.SectionID)
				}
				_, siblings, cerr := containerAt(section, op.ref.ParentPath)
				if cerr != nil {
					return nil, nil, fail(i, "%v", cerr)
				}
				if at >= len(siblings) {
					return nil, nil, fail(i, "to_index %d is out of range: the container holds %d blocks, so 0..%d",
						at, len(siblings), len(siblings)-1)
				}
			}
			// The endpoint addresses the container, not the block: move_target
			// is where the block sits now, position where it goes, both as
			// strings. Passing the block path as target answers param_required.
			entries = append(entries, serverOp{map[string]any{
				"op": "move_array_item", "target": dotContainerPath(op.ref),
				"move_target": strconv.Itoa(op.ref.BlockIndex), "position": strconv.Itoa(at),
			}, i})
		case "add_section":
			entry := map[string]any{"op": "add_section", "value": sectionValue(op)}
			// after:header / before:footer on a fixed header/footer add into its group.
			if target, pos, hit, err := fixedGroupAnchor(inner, op.Position); hit {
				if err != nil {
					return nil, nil, fail(i, "%v", err)
				}
				entry["target"] = target
				if pos != "" {
					entry["position"] = pos
				}
				entries = append(entries, serverOp{entry, i})
				continue
			}
			// With a position the add inserts next to target in its group; "last" appends.
			if op.Position != "" && op.Position != "last" || op.ToIndex != nil {
				if pos, ref := resolveMoveRef(inner, op); pos != "" && ref != "" {
					entry["target"], entry["position"] = ref, pos
				}
			}
			entries = append(entries, serverOp{entry, i})
		case "remove_section":
			entries = append(entries, serverOp{map[string]any{
				"op": "remove_section", "target": op.ref.SectionID,
			}, i})
		case "move_section":
			pos, ref := resolveMoveRef(inner, op)
			if pos == "" || ref == "" {
				return nil, nil, fail(i, "cannot resolve position %q on this page", op.Position)
			}
			entries = append(entries, serverOp{map[string]any{
				"op": "move_section", "target": op.ref.SectionID, "position": pos, "move_target": ref,
			}, i})
		case "set_visibility":
			entries = append(entries, serverOp{map[string]any{
				"op": "set_visibility", "target": op.ref.SectionID, "visible": *op.Visible,
			}, i})
		default:
			return nil, nil, fail(i, "unknown op")
		}
	}
	return entries, newTargets, nil
}

// batchResultItems returns the ordered per-entry results of a batch-ops response.
func batchResultItems(resp map[string]any) []map[string]any {
	root := resp
	for range 2 {
		if d := mapField(root, "data"); d != nil {
			root = d
		}
	}
	items := root["data"]
	if items == nil {
		items = root["results"]
	}
	return mapSlice(items)
}

// batchResultStrings is batchResultItems projected to each entry's result.
func batchResultStrings(resp map[string]any) []string {
	var out []string
	for _, it := range batchResultItems(resp) {
		out = append(out, getString(it, "result"))
	}
	return out
}

// batchOutcome is one source op's folded result and its per-entry revert ids.
type batchOutcome struct {
	result    string
	revertIDs []string
}

// mapBatchResults folds per-entry results back onto source ops.
func mapBatchResults(n int, entries []serverOp, resp map[string]any) []batchOutcome {
	items := batchResultItems(resp)
	perOp := make([]batchOutcome, n)
	for j, e := range entries {
		r, rid := "unknown", ""
		if j < len(items) {
			r, rid = getString(items[j], "result"), anyToString(items[j]["revert_id"])
		}
		if perOp[e.source].result == "" || perOp[e.source].result == "success" {
			perOp[e.source].result = r
		}
		if rid != "" {
			perOp[e.source].revertIDs = append(perOp[e.source].revertIDs, rid)
		}
	}
	for i := range perOp {
		if perOp[i].result == "" {
			perOp[i].result = "success" // ops that expand to zero entries
		}
	}
	return perOp
}

// hasAdds reports whether the batch created sections (new ids to recover).
func hasAdds(entries []serverOp) bool {
	for _, e := range entries {
		if e.entry["op"] == "add_section" {
			return true
		}
	}
	return false
}

// recoverSectionIDs re-reads the session for added sections' ids and neighbours;
// a failed read only warns.
func recoverSectionIDs(ctx context.Context, c *client.Client, oseid, docID string, entries []serverOp, preIDs map[string]bool, applied []map[string]any) string {
	inner, err := fetchSections(ctx, c, oseid, docID)
	if err != nil {
		return "could not re-read the session to recover new section ids: " + err.Error()
	}
	// New ids ascend in batch order, unlike their layout positions.
	newIDs := newSectionIDs(inner, preIDs)
	sort.Slice(newIDs, func(i, j int) bool { return idLess(newIDs[i], newIDs[j]) })
	k := 0
	for _, e := range entries {
		if e.entry["op"] != "add_section" || k >= len(newIDs) {
			continue
		}
		id := newIDs[k]
		k++
		if e.source < len(applied) {
			applied[e.source]["new_section_id"] = id
			applied[e.source]["to_index_id"] = predecessorOf(inner, id, "")
		}
	}
	return ""
}

// batchFailErr reports a batch with failed ops: the rest already applied and
// persisted (ops are independent — no abort, no rollback).
func batchFailErr(oseid string, created bool, results []map[string]any, failed []int) *output.ExitError {
	return output.Errorf(output.ExitAPI, output.TypeAPI, "%d of %d ops failed", len(failed), len(results)).
		WithField("results", results).
		WithField("failed", failed).
		WithField("oseid", oseid).
		WithField("session_created", created).
		WithHint("ops apply independently (no rollback) — the other ops are already persisted; fix the failed ops and resend ONLY them with --session " + oseid)
}

// idLess compares section ids numerically, falling back to string order.
func idLess(a, b string) bool {
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	if errA == nil && errB == nil {
		return x < y
	}
	return a < b
}
