package themes

import (
	"strings"
	"testing"
)

// legacyPage is a theme whose header/footer are layout-fixed cards (literal
// ids) — Nova-style; groupPage keeps them as group members — Reformia-style.
func legacyPage(header, footer []any) map[string]any {
	return map[string]any{"sections": map[string]any{
		"page_sections":   []any{map[string]any{"id": "p1"}},
		"header_sections": header,
		"footer_sections": footer,
		"sections":        []any{map[string]any{"id": "header"}, map[string]any{"id": "footer"}, map[string]any{"id": "announcement"}},
	}}
}

func groupPage() map[string]any {
	return map[string]any{"sections": map[string]any{
		"page_sections":   []any{map[string]any{"id": "p1"}},
		"header_sections": []any{map[string]any{"id": "1752722305773"}},
		"footer_sections": []any{map[string]any{"id": "1751348230442"}},
		"sections":        []any{map[string]any{"id": "cart_drawer"}},
	}}
}

func ids(list []map[string]any) string {
	var out []string
	for _, m := range list {
		out = append(out, anyToString(m["id"]))
	}
	return strings.Join(out, ",")
}

func TestSectionsByAreaRenderOrder(t *testing.T) {
	ba := sectionsByArea(legacyPage([]any{map[string]any{"id": "g1"}}, []any{map[string]any{"id": "g2"}}))
	if got := ids(ba["header"]); got != "header,g1" {
		t.Errorf("header area = %s, want fixed header before the group", got)
	}
	if got := ids(ba["footer"]); got != "g2,footer" {
		t.Errorf("footer area = %s, want the group before the fixed footer", got)
	}
	if got := ids(ba["global"]); got != "announcement" {
		t.Errorf("global area = %s", got)
	}
}

func TestFixedGroupAnchor(t *testing.T) {
	g1 := []any{map[string]any{"id": "g1"}, map[string]any{"id": "g2"}}
	cases := []struct {
		name, pos             string
		inner                 map[string]any
		target, position, err string
		hit                   bool
	}{
		{"empty header group appends", "after:header", legacyPage(nil, nil), "header_sections", "", "", true},
		{"header group head", "after:header", legacyPage(g1, nil), "g1", "before", "", true},
		{"footer group tail", "before:footer", legacyPage(nil, g1), "footer_sections", "", "", true},
		{"dry-run", "after:header", nil, "header_sections", "", "", true},
		{"group-member theme rejects literal", "after:header", groupPage(), "", "", "group member", true},
		{"other anchor untouched", "after:p1", legacyPage(nil, nil), "", "", "", false},
		{"first untouched", "first", legacyPage(nil, nil), "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, pos, hit, err := fixedGroupAnchor(tc.inner, tc.pos)
			if hit != tc.hit || target != tc.target || pos != tc.position {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", target, pos, hit, tc.target, tc.position, tc.hit)
			}
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err = %v, want containing %q", err, tc.err)
			}
		})
	}
}

func TestContainerAddOpFixedGroup(t *testing.T) {
	op, err := containerAddOp(legacyPage([]any{map[string]any{"id": "g1"}}, nil), "s1", "after:header")
	if err != nil || op["target"] != "g1" || op["position"] != "before" {
		t.Fatalf("op = %v, err = %v; want before the header group's head", op, err)
	}
	op, err = containerAddOp(legacyPage(nil, nil), "s1", "before:footer")
	if _, has := op["position"]; err != nil || op["target"] != "footer_sections" || has {
		t.Fatalf("op = %v, err = %v; want a bare append into footer_sections", op, err)
	}
	if _, err = containerAddOp(groupPage(), "s1", "after:header"); err == nil {
		t.Fatal("want an error when the header is a group member")
	}
	op, _ = containerAddOp(groupPage(), "s1", "after:1752722305773")
	if op["target"] != "1752722305773" || op["position"] != "after" {
		t.Fatalf("member anchor op = %v", op)
	}
}

func TestMovableInSkipsFixedEdge(t *testing.T) {
	ba := sectionsByArea(legacyPage([]any{map[string]any{"id": "g1"}}, nil))
	if got := ids(movableIn(ba["header"])); got != "g1" {
		t.Errorf("movable header = %s, want only the group member", got)
	}
	if got := ids(ba["header"]); got != "header,g1" {
		t.Errorf("movableIn mutated the area list: %s", got)
	}
}
