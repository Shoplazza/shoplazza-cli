package themes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/shortcuts/common"
)

func pageFlags(t *testing.T, vals map[string]any) common.FlagSet {
	return shortcutFlags(t, pageShortcut, vals)
}

// pageServerCounters tracks which endpoints the fake server saw.
type pageServerCounters struct {
	list, createSession, schemasList, pbGet, listTemplates, docGet atomic.Int32

	mu       sync.Mutex
	pbScopes map[string]string // summary request: template id → "type"
}

// scopeOf returns the scope the summary endpoint was asked for a template id.
func (c *pageServerCounters) scopeOf(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pbScopes[id]
}

// pageServer fakes the full +page endpoint family. sectionsPayload is served
// verbatim for schemas-list (defaults to the real dev-store sample).
func pageServer(t *testing.T, counters *pageServerCounters, sectionsPayload []byte) *httptest.Server {
	t.Helper()
	if sectionsPayload == nil {
		raw, err := os.ReadFile(filepath.Join(testdataDir(), "schemas_list_sample.json"))
		if err != nil {
			t.Fatalf("read sample: %v", err)
		}
		sectionsPayload = raw
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/openapi/2026-01/themes":
			counters.list.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"themes": []any{map[string]any{"id": "t_pub"}}})
		case strings.HasSuffix(p, "/doctree"):
			_ = json.NewEncoder(w).Encode(map[string]any{"templates": []any{
				map[string]any{"id": "d_index", "location": "index.liquid"},
				map[string]any{"id": "d_custom", "location": "page.summer.liquid"},
				map[string]any{"id": "d_landing", "location": "p.landing-707472896611598091.liquid"},
				map[string]any{"id": "d_checkout", "location": "p.checkout-707472896611598091.liquid"},
				map[string]any{"id": "d_detail", "location": "p.detail-707472896611598091.liquid"},
				map[string]any{"id": "d_blueprint", "location": "p.default-landing.liquid"},
			}})
		case strings.HasSuffix(p, "/edit-sessions") && r.Method == http.MethodPost:
			counters.createSession.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"oseid": "ose_test"})
		case strings.HasSuffix(p, "/sections"):
			counters.schemasList.Add(1)
			_, _ = w.Write(sectionsPayload)
		case strings.HasSuffix(p, "/page-builder/summary") && r.Method == http.MethodPost:
			counters.pbGet.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id, _ := body["id"].(string)
			counters.mu.Lock()
			if counters.pbScopes == nil {
				counters.pbScopes = map[string]string{}
			}
			counters.pbScopes[id], _ = body["type"].(string)
			counters.mu.Unlock()
			if id == "9500" { // sentinel id: this card 500s (fan-out isolation)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"record not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"text": "#0 root \"Canvas\""}})
		case strings.HasSuffix(p, "/doc"):
			counters.docGet.Add(1)
			src, ok := testBlockFiles[r.URL.Query().Get("location")]
			if r.URL.Query().Get("type") != "blocks" || !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"file not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"theme_file": map[string]any{"content": src}})
		case strings.HasSuffix(p, "/theme-templates"):
			counters.listTemplates.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"theme_templates": []any{
				map[string]any{"id": json.Number("9007199254740993"), "type": "page", "suffix": "summer", "title": "夏日大促", "obj_title": "夏日大促页", "updated_at": "2026-07-01T10:00:00Z"},
			}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, p)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func pageExec(t *testing.T, srv *httptest.Server, vals map[string]any) (map[string]any, error) {
	t.Helper()
	res, err := pageExecute(context.Background(), common.ExecInput{
		Flags:  pageFlags(t, vals),
		Tool:   "page",
		Client: client.New(srv.URL),
	})
	return res.Body, err
}

func TestPage_MainRead_CreatesSessionAndFlattens(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nil)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "area": "page"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	if body["oseid"] != "ose_test" || body["session_created"] != true {
		t.Fatalf("session echo = (%v, %v), want (ose_test, true)", body["oseid"], body["session_created"])
	}
	if c.createSession.Load() != 1 {
		t.Errorf("create-session calls = %d, want 1", c.createSession.Load())
	}
	rows := body["sections"].([]map[string]any)
	if len(rows) != 4 { // trimmed sample keeps 4 page cards
		t.Fatalf("sections = %d, want 4", len(rows))
	}
	first := rows[0]
	if first["section_id"] != "1638950411341" || first["type"] != "hero_slideshow" || first["visible"] != true {
		t.Errorf("first row = %v", first)
	}
	blocks := first["blocks"].([]map[string]any)
	if len(blocks) != 2 {
		t.Fatalf("first row blocks = %d, want 2", len(blocks))
	}
	if _, err := parseTarget(blocks[0]["target"].(string)); err != nil {
		t.Errorf("pre-built target does not parse: %v", err)
	}
	areas := body["areas"].(map[string]any)
	if areas["header"] != 1 || areas["footer"] != 1 || areas["global"] != 1 {
		t.Errorf("areas = %v, want 1/1/1", areas)
	}
}

func TestPage_SessionReuseSkipsCreate(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nil)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "session": "ose_given"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	if body["oseid"] != "ose_given" || body["session_created"] != false {
		t.Fatalf("session echo = (%v, %v), want (ose_given, false)", body["oseid"], body["session_created"])
	}
	if c.createSession.Load() != 0 {
		t.Errorf("create-session calls = %d, want 0", c.createSession.Load())
	}
}

func TestPage_AreaSelection(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nil)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "area": "header"})
	if err != nil {
		t.Fatalf("area header: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	if len(rows) != 1 || rows[0]["section_id"] != "header" {
		t.Fatalf("header rows = %v", rows)
	}

	body, err = pageExec(t, srv, map[string]any{"template": "index", "area": "all"})
	if err != nil {
		t.Fatalf("area all: %v", err)
	}
	all := body["sections"].([]map[string]any) // flat, each row carries its area
	seen := map[string]bool{}
	for _, r := range all {
		seen[getString(r, "area")] = true
	}
	for _, a := range []string{"page", "header", "footer", "global"} {
		if !seen[a] {
			t.Errorf("area all: no section tagged area=%q (rows=%v)", a, all)
		}
	}
	areas := body["areas"].(map[string]any)
	if areas["page"] == nil || areas["header"] != 1 || areas["footer"] != 1 || areas["global"] != 1 {
		t.Errorf("area all areas count = %v", areas)
	}
}

func TestBuildSectionRow_Visibility(t *testing.T) {
	cases := []struct {
		m    map[string]any
		want bool
	}{
		{map[string]any{"id": 1, "display": true}, true},                    // default visible
		{map[string]any{"id": 1, "display": true, "disabled": true}, false}, // set_visibility hides via disabled
		{map[string]any{"id": 1, "display": false}, false},                  // display off
	}
	for _, c := range cases {
		if got := buildSectionRow(c.m, nil)["visible"]; got != c.want {
			t.Errorf("visible for %v = %v, want %v", c.m, got, c.want)
		}
	}
}

// TestBuildSectionRow_Name pins the per-kind name source: pb cards read
// schema.name, theme/app cards read name, both passed through verbatim;
// fixed cards have none and the field is omitted.
func TestBuildSectionRow_Name(t *testing.T) {
	bilingual := map[string]any{"en-US": "Static text 2", "zh-CN": "组合轮播2"}
	cases := []struct {
		label string
		m     map[string]any
		want  any // nil = field absent
	}{
		{"pb card takes schema.name", map[string]any{
			"id": 1, "type": "shoplazza://apps/page-builder/blocks/global-666/abc",
			"name": "image_with_text", "schema": map[string]any{"name": bilingual},
		}, bilingual},
		{"app card takes name", map[string]any{
			"id": 2, "type": "shoplazza://apps/public/blocks/video_hero/41113",
			"name": map[string]any{"en-US": "Video hero", "zh-CN": "视频背景"},
		}, map[string]any{"en-US": "Video hero", "zh-CN": "视频背景"}},
		{"theme card takes name", map[string]any{
			"id": 3, "type": "hero_slideshow", "name": "hero_slideshow",
		}, "hero_slideshow"},
		{"fixed card has no name", map[string]any{
			"id": "header", "type": "header",
		}, nil},
	}
	for _, c := range cases {
		got, ok := buildSectionRow(c.m, nil)["name"]
		if c.want == nil {
			if ok {
				t.Errorf("%s: name = %v, want field absent", c.label, got)
			}
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: name = %v, want %v", c.label, got, c.want)
		}
	}
}

// TestSectionsByArea_GlobalSectionsKey covers the renamed fixed-cards group:
// newer schemas-list responses use "global_sections" instead of "sections".
func TestSectionsByArea_GlobalSectionsKey(t *testing.T) {
	inner := map[string]any{"sections": map[string]any{
		"page_sections": []any{map[string]any{"id": 111.0, "type": "rich_text"}},
		"global_sections": []any{
			map[string]any{"id": "announcement", "type": "announcement"},
			map[string]any{"id": "header", "type": "header"},
			map[string]any{"id": "footer", "type": "footer"},
		},
	}}
	ba := sectionsByArea(inner)
	if len(ba["page"]) != 1 || len(ba["header"]) != 1 || len(ba["footer"]) != 1 || len(ba["global"]) != 1 {
		t.Fatalf("area sizes = page:%d header:%d footer:%d global:%d, want 1/1/1/1",
			len(ba["page"]), len(ba["header"]), len(ba["footer"]), len(ba["global"]))
	}
	if anyToString(ba["global"][0]["id"]) != "announcement" {
		t.Errorf("global bucket = %v", ba["global"])
	}
}

func TestPage_IncludeSchemaProjection(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nil)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "schema"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	schema := body["schema"].(map[string]any)
	hero := schema["hero_slideshow"].(map[string]any)
	if fmt.Sprint(hero["max_blocks"]) != "5" { // client decodes numbers as json.Number
		t.Errorf("max_blocks = %v, want 5", hero["max_blocks"])
	}
	settings := hero["settings"].([]map[string]any)
	if len(settings) == 0 || settings[0]["label"] != "全屏宽度" {
		t.Errorf("zh-CN projection failed: %v", settings)
	}
	if _, ok := hero["blocks"].(map[string]any)["slide"]; !ok {
		t.Errorf("sub-block schema missing: %v", hero["blocks"])
	}
}

// realSchemasPayload mirrors the production schemas-list shape: a card's blocks
// list only declares types, and each sub-block's fields and display name live
// under its own sibling top-level key.
func realSchemasPayload() []byte {
	payload := map[string]any{"data": map[string]any{
		"schemas": map[string]any{
			"footer": map[string]any{
				"limit": 1.0, "deletable": false, "collapse": true, "max_blocks": 12.0,
				"blocks": []any{
					map[string]any{"type": "@app"},
					map[string]any{"static": true, "type": "blocks/footer_copyright"},
					map[string]any{"type": "blocks/footer_social_media"}, // no schema shipped
				},
			},
			"blocks/footer_copyright": map[string]any{
				"limit":     1.0,
				"name":      "footer_copyright",
				"templates": []any{},
				"presets": []any{map[string]any{
					"cname": map[string]any{"en-US": "Copyright information", "zh-CN": "版权信息"},
				}},
				"settings": []any{
					map[string]any{"id": "copyright_text", "type": "text",
						"label": map[string]any{"zh-CN": "附加版权文案"}},
					map[string]any{"id": "position", "type": "select", "default": "left",
						"label": map[string]any{"zh-CN": "位置"},
						"info":  map[string]any{"zh-CN": "移动端位置仅支持居左居中"},
						"options": []any{
							map[string]any{"value": "left", "label": map[string]any{"zh-CN": "页尾左侧"}},
						},
					},
				},
			},
		},
		"sections": map[string]any{
			"page_sections": []any{},
			"sections": []any{
				map[string]any{"id": "footer", "type": "footer", "display": true,
					"settings": map[string]any{}, "blocks": []any{
						map[string]any{"type": "blocks/footer_copyright", "settings": map[string]any{"text": "(c) 2026"}},
						map[string]any{"type": "blocks/footer_social_media", "settings": map[string]any{}}, // no schema shipped
					}},
			},
		},
	}}
	b, _ := json.Marshal(payload)
	return b
}

// TestPage_IncludeSchemaResolvesDeclaredBlocks: a card's blocks list only names
// its sub-blocks, so the projection has to follow the type into the sibling
// schema for the fields, the display name, and the per-block constraints.
func TestPage_IncludeSchemaResolvesDeclaredBlocks(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, realSchemasPayload())
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "schema", "area": "footer"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	footer := body["schema"].(map[string]any)["footer"].(map[string]any)

	// Card-level constraints +edit checks before deleting or adding.
	for k, want := range map[string]string{"limit": "1", "deletable": "false", "collapse": "true", "max_blocks": "12"} {
		if got := fmt.Sprint(footer[k]); got != want {
			t.Errorf("footer[%s] = %v, want %s", k, footer[k], want)
		}
	}

	blocks := footer["blocks"].(map[string]any)
	cr := blocks["blocks/footer_copyright"].(map[string]any)
	if cr["label"] != "版权信息" { // presets[0].cname, not the type slug
		t.Errorf("label = %v, want 版权信息", cr["label"])
	}
	if cr["static"] != true || fmt.Sprint(cr["limit"]) != "1" {
		t.Errorf("static/limit = %v/%v, want true/1", cr["static"], cr["limit"])
	}
	settings, _ := cr["settings"].([]map[string]any)
	if len(settings) != 2 {
		t.Fatalf("settings = %v, want the 2 fields of the sibling schema", cr["settings"])
	}
	if settings[1]["info"] != "移动端位置仅支持居左居中" || settings[1]["label"] != "位置" {
		t.Errorf("field projection lost zh-CN text: %v", settings[1])
	}

	// The two non-block entries stay distinguishable from "takes no fields".
	if blocks["@app"].(map[string]any)["app_blocks"] != true {
		t.Errorf("@app entry = %v, want app_blocks marker", blocks["@app"])
	}
	if blocks["blocks/footer_social_media"].(map[string]any)["schema_missing"] != true {
		t.Errorf("unshipped schema = %v, want schema_missing marker", blocks["blocks/footer_social_media"])
	}
}

// nestedSchemasPayload mirrors the Funnel theme footer: lp_site_footer declares
// the container lp_column, which declares its own children (lp_link shipped,
// lp_menu not placed so not shipped); lp_column also declares itself.
func nestedSchemasPayload() []byte {
	payload := map[string]any{"data": map[string]any{
		"schemas": map[string]any{
			"lp_site_footer": map[string]any{
				"blocks": []any{map[string]any{"type": "blocks/lp_column"}},
			},
			"blocks/lp_column": map[string]any{
				"name": "lp_column",
				"blocks": []any{
					map[string]any{"type": "blocks/lp_link"},
					map[string]any{"type": "blocks/lp_menu"},
					map[string]any{"type": "blocks/lp_column"},
				},
			},
			"blocks/lp_link": map[string]any{
				"name": "lp_link",
				"settings": []any{
					map[string]any{"id": "link_type", "type": "select", "default": "page",
						"label": map[string]any{"zh-CN": "链接类型"}},
					map[string]any{"id": "page", "type": "page",
						"label": map[string]any{"zh-CN": "选择页面"}},
				},
			},
		},
		"sections": map[string]any{
			"page_sections": []any{
				map[string]any{"id": 1.0, "type": "lp_site_footer", "display": true,
					"settings": map[string]any{}, "blocks": []any{
						map[string]any{"type": "blocks/lp_column", "blocks": []any{
							map[string]any{"type": "blocks/lp_link", "settings": map[string]any{"text": "Privacy Policy"}},
						}},
					}},
			},
			"sections": []any{},
		},
	}}
	b, _ := json.Marshal(payload)
	return b
}

// testBlockFiles are the blocks/*.liquid sources the test server serves by
// location; lp_menu declares lp_icon, which only exists as a file too.
var testBlockFiles = map[string]string{
	"lp_menu.liquid": `<nav></nav>
{% schema %}
{"name": "lp_menu", "limit": 4,
 "settings": [{"type": "link_list", "id": "menu", "label": {"zh-CN": "菜单"}}],
 "blocks": [{"type": "blocks/lp_icon"}],
 "presets": [{"cname": {"zh-CN": "菜单"}}]}
{% endschema %}`,
	"lp_icon.liquid": `{% schema %}{"name": "lp_icon", "settings": [{"type": "image_picker", "id": "icon", "label": {"zh-CN": "图标"}}]}{% endschema %}`,
}

// TestPage_IncludeSchemaNestedBlocks: a container block's own declarations are
// projected under it, so the grandchild's fields reach the agent; a block that
// declares itself is listed once but not expanded again.
func TestPage_IncludeSchemaNestedBlocks(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nestedSchemasPayload())
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "schema", "area": "page"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	card := body["schema"].(map[string]any)["lp_site_footer"].(map[string]any)
	col := card["blocks"].(map[string]any)["blocks/lp_column"].(map[string]any)
	kids, ok := col["blocks"].(map[string]any)
	if !ok {
		t.Fatalf("lp_column = %v, want its declared children under blocks", col)
	}

	link := kids["blocks/lp_link"].(map[string]any)
	settings, _ := link["settings"].([]map[string]any)
	if len(settings) != 2 || settings[1]["id"] != "page" || settings[1]["type"] != "page" {
		t.Errorf("lp_link settings = %v, want link_type + page", link["settings"])
	}
	// lp_menu is declared but not placed: its schema comes from blocks/lp_menu.liquid,
	// and so does the lp_icon it declares in turn.
	menu := kids["blocks/lp_menu"].(map[string]any)
	if menu["schema_missing"] != nil || menu["label"] != "菜单" || fmt.Sprint(menu["limit"]) != "4" {
		t.Errorf("lp_menu = %v, want the file schema (label 菜单, limit 4)", menu)
	}
	if ms, _ := menu["settings"].([]map[string]any); len(ms) != 1 || ms[0]["type"] != "link_list" {
		t.Errorf("lp_menu settings = %v, want the menu link_list field", menu["settings"])
	}
	icon, _ := menu["blocks"].(map[string]any)["blocks/lp_icon"].(map[string]any)
	if is, _ := icon["settings"].([]map[string]any); len(is) != 1 || is[0]["id"] != "icon" {
		t.Errorf("lp_icon = %v, want its file schema", icon)
	}
	if got := c.docGet.Load(); got != 2 {
		t.Errorf("doc reads = %d, want 2 (lp_menu, lp_icon; lp_link and lp_column ship in the payload)", got)
	}
	self := kids["blocks/lp_column"].(map[string]any)
	if _, expanded := self["blocks"]; expanded {
		t.Errorf("self-declared lp_column expanded again: %v", self)
	}
}

// pbSectionsPayload crafts a sections payload with one PB custom card.
func pbSectionsPayload() []byte {
	payload := map[string]any{"data": map[string]any{
		"schemas": map[string]any{},
		"sections": map[string]any{
			"page_sections": []any{
				map[string]any{"id": 111.0, "type": "hero_slideshow", "display": true, "settings": map[string]any{}, "blocks": []any{}},
				map[string]any{"id": 222.0, "type": "shoplazza://apps/page-builder/blocks/custom-9527", "display": true, "settings": map[string]any{}, "blocks": []any{}},
			},
			"sections": []any{},
		},
	}}
	b, _ := json.Marshal(payload)
	return b
}

func TestPage_IncludePbExpandsCanvas(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, pbSectionsPayload())
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "pb"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	pb := rows[1]
	if pb["kind"] != "pb" {
		t.Fatalf("pb row not tagged: %v", pb)
	}
	if pb["canvas"] != "#0 root \"Canvas\"" {
		t.Errorf("canvas = %v", pb["canvas"])
	}
	if c.pbGet.Load() != 1 {
		t.Errorf("pb-blocks-get calls = %d, want 1", c.pbGet.Load())
	}
	if rows[0]["canvas"] != nil {
		t.Errorf("theme card must not get a canvas")
	}
}

// TestPage_PbFanoutIsolation covers the concurrent pb-blocks-get fan-out:
// every PB card is fetched, and one card's failure degrades to canvas_error
// on that row only.
func TestPage_PbFanoutIsolation(t *testing.T) {
	payload := map[string]any{"data": map[string]any{
		"schemas": map[string]any{},
		"sections": map[string]any{
			"page_sections": []any{
				map[string]any{"id": 222.0, "type": "shoplazza://apps/page-builder/blocks/custom-9527", "display": true, "settings": map[string]any{}, "blocks": []any{}},
				map[string]any{"id": 333.0, "type": "shoplazza://apps/page-builder/blocks/custom-9528", "display": true, "settings": map[string]any{}, "blocks": []any{}},
				map[string]any{"id": 444.0, "type": "shoplazza://apps/page-builder/blocks/custom-9500", "display": true, "settings": map[string]any{}, "blocks": []any{}},
			},
			"sections": []any{},
		},
	}}
	raw, _ := json.Marshal(payload)

	var c pageServerCounters
	srv := pageServer(t, &c, raw)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "pb"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	if len(rows) != 3 {
		t.Fatalf("sections = %d, want 3", len(rows))
	}
	for _, row := range rows[:2] {
		if row["canvas"] != "#0 root \"Canvas\"" || row["canvas_error"] != nil {
			t.Errorf("row %v: canvas = %v, canvas_error = %v", row["section_id"], row["canvas"], row["canvas_error"])
		}
	}
	if rows[2]["canvas"] != nil || rows[2]["canvas_error"] == nil {
		t.Errorf("failing card: canvas = %v, canvas_error = %v", rows[2]["canvas"], rows[2]["canvas_error"])
	}
	if c.pbGet.Load() != 3 {
		t.Errorf("pb-blocks-get calls = %d, want 3", c.pbGet.Load())
	}
}

// TestPage_PbGlobalCardCanvas: global- presets are PB cards too. They used to
// be skipped outright (the id regex only matched custom-), leaving them without
// a canvas AND without a canvas_error; summary routes them by type=global.
func TestPage_PbGlobalCardCanvas(t *testing.T) {
	payload := map[string]any{"data": map[string]any{
		"schemas": map[string]any{},
		"sections": map[string]any{
			"page_sections": []any{
				map[string]any{"id": 222.0, "type": "shoplazza://apps/page-builder/blocks/custom-9527", "display": true, "settings": map[string]any{}, "blocks": []any{}},
				map[string]any{"id": 333.0, "type": "shoplazza://apps/page-builder/blocks/global-8801", "display": true, "settings": map[string]any{}, "blocks": []any{}},
			},
			"sections": []any{},
		},
	}}
	raw, _ := json.Marshal(payload)

	var c pageServerCounters
	srv := pageServer(t, &c, raw)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "include": "pb"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	for _, row := range rows {
		if row["kind"] != "pb" {
			t.Errorf("row %v: kind = %v, want pb", row["section_id"], row["kind"])
		}
		if row["canvas"] != "#0 root \"Canvas\"" {
			t.Errorf("row %v: canvas = %v", row["section_id"], row["canvas"])
		}
	}
	if got := c.scopeOf("9527"); got != "custom" {
		t.Errorf("custom-9527 routed as type=%q", got)
	}
	if got := c.scopeOf("8801"); got != "global" {
		t.Errorf("global-8801 routed as type=%q", got)
	}
}

// TestPage_ListDoctreeErrorPrecedence pins the error priority of the
// concurrent --list pair: a doctree failure surfaces even when
// list-templates succeeds (matching the former serial order).
func TestPage_ListDoctreeErrorPrecedence(t *testing.T) {
	var listTemplates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/openapi/2026-01/themes":
			_ = json.NewEncoder(w).Encode(map[string]any{"themes": []any{map[string]any{"id": "t_pub"}}})
		case strings.HasSuffix(r.URL.Path, "/doctree"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"doctree-boom"}`))
		case strings.HasSuffix(r.URL.Path, "/theme-templates"):
			listTemplates.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"theme_templates": []any{}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	_, err := pageExec(t, srv, map[string]any{"list": true})
	if err == nil || !strings.Contains(err.Error(), "doctree-boom") {
		t.Fatalf("err = %v, want the doctree error to win", err)
	}
	if listTemplates.Load() != 1 {
		t.Errorf("list-templates calls = %d, want 1 (pair still fires)", listTemplates.Load())
	}
}

func TestPage_SectionFocusPbNeedsInclude(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, pbSectionsPayload())
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "section": "222"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	if len(rows) != 1 || rows[0]["section_id"] != "222" || rows[0]["kind"] != "pb" {
		t.Fatalf("focus rows = %v", rows)
	}
	// The canvas is a POST the dry-run plan doesn't list; without --include pb
	// a focused read must stay GET-only.
	if c.pbGet.Load() != 0 || rows[0]["canvas"] != nil || rows[0]["canvas_error"] != nil {
		t.Errorf("focusing a PB card without --include pb must not read its canvas: summary calls = %d, row = %v", c.pbGet.Load(), rows[0])
	}

	body, err = pageExec(t, srv, map[string]any{"template": "index", "section": "222", "include": "pb"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	if rows := body["sections"].([]map[string]any); rows[0]["canvas"] == nil {
		t.Error("--section with --include pb must expand the canvas")
	}
}

func TestPage_List(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, nil)
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"list": true})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	templates := body["templates"].([]map[string]any)
	var std, custom, landing, detail, checkout map[string]any
	for _, tpl := range templates {
		switch tpl["template"] {
		case "index":
			std = tpl
		case "page.summer":
			custom = tpl
		case "p.landing-707472896611598091":
			landing = tpl
		case "p.detail-707472896611598091":
			detail = tpl
		case "p.checkout-707472896611598091":
			checkout = tpl
		case "p.default-landing":
			t.Errorf("p.default-* blueprints must not be listed: %v", tpl)
		}
	}
	// Funnel pages live in the Funnel extension theme as p.<handle> files; they
	// list as type funnel with the /funnel storefront path.
	if landing == nil || landing["type"] != "funnel" || landing["title"] != "漏斗落地页" || landing["url"] != "/funnel/landing-707472896611598091" {
		t.Errorf("funnel landing entry = %v", landing)
	}
	if detail == nil || detail["title"] != "漏斗详情页" || detail["url"] != "/funnel/detail-707472896611598091" {
		t.Errorf("funnel detail entry = %v", detail)
	}
	if checkout == nil || checkout["title"] != "漏斗结账页" || checkout["url"] != "/funnel/checkout-707472896611598091" {
		t.Errorf("funnel checkout entry = %v", checkout)
	}
	if std == nil || std["type"] != "system" || std["title"] != "首页" || std["url"] != "/" {
		t.Errorf("standard entry = %v", std)
	}
	if custom == nil || custom["title"] != "夏日大促" || custom["updated_at"] == nil {
		t.Errorf("custom entry = %v", custom)
	}
	if custom["template_id"] != "9007199254740993" { // above 2^53: must not round through float64
		t.Errorf("template_id = %v, want 9007199254740993", custom["template_id"])
	}
	if c.listTemplates.Load() != 1 {
		t.Errorf("list-templates calls = %d, want 1", c.listTemplates.Load())
	}
}

func TestPage_ListMutualExclusion(t *testing.T) {
	res, err := pageExecute(context.Background(), common.ExecInput{
		Flags: pageFlags(t, map[string]any{"list": true, "area": "header"}),
	})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
		t.Fatalf("err = %v (res=%v), want validation ExitError", err, res)
	}
}

// Dry-run must plan every intended request with placeholders and touch no
// network (nil Client proves zero-call).
func TestPage_DryRunZeroCall(t *testing.T) {
	res, err := pageExecute(context.Background(), common.ExecInput{
		Flags:  pageFlags(t, map[string]any{"template": "index", "include": "schema,pb"}),
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	if len(res.Plans) != 6 {
		t.Fatalf("plans = %d, want 6", len(res.Plans))
	}
	joined := ""
	for _, p := range res.Plans {
		joined += fmt.Sprintf("%s %s %v\n", p.Method, p.Path, p.Body) // pb summary carries its id in the body
	}
	for _, ph := range []string{phThemeID, phDocID, phOseid, phCustomID} {
		if !strings.Contains(joined, ph) {
			t.Errorf("plans missing placeholder %s:\n%s", ph, joined)
		}
	}
}

func TestSnapshot_PageDryRun(t *testing.T) {
	res, err := pageExecute(context.Background(), common.ExecInput{
		Flags:  pageFlags(t, map[string]any{"template": "index", "include": "schema,pb"}),
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	snapshot(t, "page_dry_run", plansToMap(res.Plans))
}

func TestHelp_Page(t *testing.T) {
	out := helpFor(t, "themes", "+page")
	for _, want := range []string{"+page", "--template", "--session", "--area", "--include", "--list", "target"} {
		if !strings.Contains(out, want) {
			t.Errorf("+page help missing %q:\n%s", want, out)
		}
	}
}

// Theme-baked PB cards reference designer-side templates that 404 on the
// merchant store — canvas expansion must degrade per card, not fail the read.
func TestPage_IncludePbDegradesOnMissingTemplate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/doctree"):
			_ = json.NewEncoder(w).Encode(map[string]any{"templates": []any{map[string]any{"id": "d_index", "location": "index.liquid"}}})
		case strings.HasSuffix(r.URL.Path, "/page-builder/summary"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"拉取模版失败（status=404）: record not found"}`))
		case strings.HasSuffix(r.URL.Path, "/sections"):
			_, _ = w.Write(pbSectionsPayload())
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "theme": "t_x", "session": "ose_x", "include": "pb"})
	if err != nil {
		t.Fatalf("degrade must not fail the read: %v", err)
	}
	rows := body["sections"].([]map[string]any)
	pb := rows[1]
	if pb["canvas"] != nil {
		t.Errorf("canvas must be absent, got %v", pb["canvas"])
	}
	// The card is identified, then the server's status and body pass through
	// verbatim — the CLI adds no interpretation of its own.
	ce, _ := pb["canvas_error"].(string)
	for _, want := range []string{"pb custom template 9527", "status=500", "拉取模版失败（status=404）"} {
		if !strings.Contains(ce, want) {
			t.Errorf("canvas_error = %q, missing %q", ce, want)
		}
	}
}

// TestPage_BlockRowsCarryCName: a block row carries presets[0].cname from the
// sibling schemas map, and omits it rather than falling back to the type slug.
func TestPage_BlockRowsCarryCName(t *testing.T) {
	var c pageServerCounters
	srv := pageServer(t, &c, realSchemasPayload())
	defer srv.Close()

	body, err := pageExec(t, srv, map[string]any{"template": "index", "area": "footer"})
	if err != nil {
		t.Fatalf("pageExecute: %v", err)
	}
	sections := body["sections"].([]map[string]any)
	if len(sections) != 1 {
		t.Fatalf("sections = %v, want the footer card", sections)
	}
	rows := sections[0]["blocks"].([]map[string]any)
	if len(rows) != 2 {
		t.Fatalf("block rows = %v, want 2", rows)
	}

	cname, ok := rows[0]["cname"].(map[string]any)
	if !ok {
		t.Fatalf("first row carries no cname: %v", rows[0])
	}
	if cname["zh-CN"] != "版权信息" || cname["en-US"] != "Copyright information" {
		t.Errorf("cname = %v, want the bilingual presets[0].cname", cname)
	}
	// The type stays the identifier +edit addresses; cname is only for matching.
	if rows[0]["type"] != "blocks/footer_copyright" || rows[0]["target"] != "footer.blocks[0]" {
		t.Errorf("row lost its identity: %v", rows[0])
	}
	if _, present := rows[1]["cname"]; present {
		t.Errorf("a block with no preset must omit cname, got %v", rows[1]["cname"])
	}
}
