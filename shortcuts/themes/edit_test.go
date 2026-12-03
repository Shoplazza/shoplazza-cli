package themes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/shortcuts/common"
)

func editFlags(t *testing.T, vals map[string]any) common.FlagSet {
	return shortcutFlags(t, editShortcut, vals)
}

// editServer fakes the whole +edit endpoint family and records every write
// request (method+path+decoded body) in order.
type editServer struct {
	srv *httptest.Server

	mu           sync.Mutex
	writes       []map[string]any
	failResults  map[int]string   // batch entry index → non-success result string
	added        []string         // section ids "created" by add_section entries
	moves        []map[string]any // move_section entries applied to the page area, in order
	conflict     bool             // promote responds conflict=true
	publishFails bool             // publish responds 500
}

func newEditServer(t *testing.T) *editServer {
	t.Helper()
	es := &editServer{}
	es.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/openapi/2026-01/themes" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"themes": []any{map[string]any{"id": "t_pub"}}})
		case p == "/openapi/2026-01/shop":
			_ = json.NewEncoder(w).Encode(map[string]any{"shop": map[string]any{"domain": "unit.myshoplaza.com"}})
		case strings.HasSuffix(p, "/doctree"):
			_ = json.NewEncoder(w).Encode(map[string]any{"templates": []any{
				map[string]any{"id": "d_index", "location": "index.liquid"},
				map[string]any{"id": "d_product", "location": "product.liquid"},
				map[string]any{"id": "d_product_custom", "location": "product.custom.liquid"},
				map[string]any{"id": "d_landing", "location": "p.landing-707.liquid"},
			}})
		case p == "/openapi/2026-01/products" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"products": []any{map[string]any{"handle": "demo-product"}}})
		case strings.HasSuffix(p, "/edit-sessions") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"oseid": "ose_new"})
		case strings.HasSuffix(p, "/sections") && r.Method == http.MethodGet:
			pageSections := []any{
				map[string]any{"id": 111, "type": "hero_slideshow", "display": true, "settings": map[string]any{},
					"blocks": []any{map[string]any{"type": "slide", "settings": map[string]any{}}}},
				map[string]any{"id": 222, "type": "shoplazza://apps/page-builder/blocks/custom-9527", "display": true,
					"settings": map[string]any{}, "blocks": []any{}},
				// global- preset: same pb family, different scope
				map[string]any{"id": 444, "type": "shoplazza://apps/page-builder/blocks/global-8801/155b71ef", "display": true,
					"settings": map[string]any{}, "blocks": []any{}},
				// nested container shape (real product.liquid): the group, not
				// the section, is what declares "@app".
				map[string]any{"id": 333, "type": "product", "display": true, "settings": map[string]any{},
					"blocks": []any{map[string]any{"type": "blocks/pd_info_group", "settings": map[string]any{},
						"blocks": []any{map[string]any{"type": "blocks/pd_info_title", "settings": map[string]any{}}}}}},
			}
			es.mu.Lock()
			for _, id := range es.added { // sections "created" by earlier batch adds
				pageSections = append(pageSections, map[string]any{"id": id, "type": "rich_text", "display": true,
					"settings": map[string]any{}, "blocks": []any{}})
			}
			// An add targeting a header member lands in the header group.
			headerSections := []any{
				map[string]any{"id": "hsec1", "type": "header_bar", "display": true, "settings": map[string]any{}, "blocks": []any{}},
			}
			for _, mv := range es.moves {
				if anyToString(mv["move_target"]) != "hsec1" {
					continue
				}
				rest := make([]any, 0, len(pageSections))
				var moved any
				for _, sec := range pageSections {
					if anyToString(sec.(map[string]any)["id"]) == anyToString(mv["target"]) {
						moved = sec
					} else {
						rest = append(rest, sec)
					}
				}
				if moved == nil {
					continue
				}
				pageSections = rest
				if mv["position"] == "before" {
					headerSections = append([]any{moved}, headerSections...)
				} else {
					headerSections = append(headerSections, moved)
				}
			}
			// Replay recorded move_sections so a re-read sees the final layout.
			for _, mv := range es.moves {
				var moved map[string]any
				rest := make([]any, 0, len(pageSections))
				for _, sec := range pageSections {
					if anyToString(sec.(map[string]any)["id"]) == anyToString(mv["target"]) {
						moved = sec.(map[string]any)
					} else {
						rest = append(rest, sec)
					}
				}
				if moved == nil {
					continue
				}
				pageSections = nil
				for _, sec := range rest {
					if mv["position"] == "before" && anyToString(sec.(map[string]any)["id"]) == anyToString(mv["move_target"]) {
						pageSections = append(pageSections, moved)
					}
					pageSections = append(pageSections, sec)
					if mv["position"] == "after" && anyToString(sec.(map[string]any)["id"]) == anyToString(mv["move_target"]) {
						pageSections = append(pageSections, moved)
					}
				}
			}
			es.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"schemas": map[string]any{
					"hero_slideshow": map[string]any{
						"max_blocks": 2,
						"blocks":     []any{map[string]any{"type": "slide", "name": map[string]any{"zh-CN": "幻灯"}}},
					},
					"product": map[string]any{
						"blocks": []any{map[string]any{"type": "blocks/pd_info_group"}},
					},
					"blocks/pd_info_group": map[string]any{
						"max_blocks": 3,
						"blocks": []any{
							map[string]any{"type": "blocks/pd_info_title"},
							map[string]any{"type": "@app"},
						},
					},
				},
				"sections": map[string]any{
					"page_sections": pageSections,
					// dedicated header group (real df423620 shape — numeric ids, not the
					// semantic-id fixed group). Exercises sectionsByArea's group path.
					"header_sections": headerSections,
					"sections":        []any{}, // truly-fixed cards (cart_drawer etc.)
				},
			}})
		case strings.HasSuffix(p, "/operations") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			es.mu.Lock()
			es.writes = append(es.writes, map[string]any{"method": r.Method, "path": p, "body": body})
			ops, _ := body["operations"].([]any)
			results := make([]any, 0, len(ops))
			for i, o := range ops {
				om, _ := o.(map[string]any)
				res := "success"
				if fr, ok := es.failResults[i]; ok {
					res = fr
				} else if om["op"] == "add_section" {
					id := fmt.Sprintf("sec_new%d", len(es.added)+1)
					es.added = append(es.added, id)
					// Insert next to target in its group, replayed as a move.
					if om["target"] != nil {
						es.moves = append(es.moves, map[string]any{"op": "move_section", "target": id,
							"position": om["position"], "move_target": om["target"]})
					}
				} else if om["op"] == "move_section" {
					es.moves = append(es.moves, om)
				}
				// One revert_id per entry.
				results = append(results, map[string]any{"op": om["op"], "result": res, "revert_id": fmt.Sprintf("rv%d", i)})
			}
			es.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": results}})
		case strings.HasSuffix(p, "/theme-templates") && r.Method == http.MethodGet:
			// One unbound custom template; its 19-digit id must stay digits.
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"theme_templates": []any{
				map[string]any{"id": json.Number("1234567890123456789"), "type": r.URL.Query().Get("type"), "suffix": "custom", "obj_id": nil},
			}}})
		case strings.HasSuffix(p, "/page-builder/blocks") && r.Method == http.MethodGet:
			sid := r.URL.Query().Get("source_ids")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"blocks": map[string]any{
				sid: map[string]any{
					"type": "shoplazza://apps/page-builder/blocks/" + sid + "/hash9527",
					"name": map[string]any{"en-US": "Mixed media", "zh-CN": "混合图文"},
				},
			}}})
		case strings.HasSuffix(p, "/page-builder/blocks") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			es.mu.Lock()
			es.writes = append(es.writes, map[string]any{"method": r.Method, "path": p, "body": body})
			es.mu.Unlock()
			// Real shape: the new card's URI at data.type, and data.block.settings
			// as a schema definition LIST (not a value map).
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"id":   "9999",
				"type": "shoplazza://apps/page-builder/blocks/custom-9999/regenerated",
				"block": map[string]any{
					"name": map[string]any{"en-US": "Regenerated", "zh-CN": "重生成"},
					"settings": []any{
						map[string]any{"type": "page_builder"},
						map[string]any{"id": "uuid-a", "type": "textarea", "default": "A"},
						map[string]any{"id": "uuid-b", "type": "text", "default": "B"},
					},
				},
			}})
		case strings.HasSuffix(p, "/publish") && r.Method == http.MethodPatch:
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			es.mu.Lock()
			es.writes = append(es.writes, map[string]any{"method": r.Method, "path": p, "body": body})
			fails := es.publishFails
			es.mu.Unlock()
			if fails {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"internal server error"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"theme": map[string]any{"id": "t_pub", "revoke_publish_id": "t_old"}}})
		case strings.HasSuffix(p, "/promote"):
			body := map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			es.mu.Lock()
			es.writes = append(es.writes, map[string]any{"method": r.Method, "path": p, "body": body})
			es.mu.Unlock()
			if es.conflict { // real behavior: HTTP 409, not a {conflict:true} body
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"message":"edit session has conflict with draft, retry with force=true to overwrite"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"promoted": true})
		default: // anything else is unexpected under the batch-ops flow
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			es.mu.Lock()
			es.writes = append(es.writes, map[string]any{"method": r.Method, "path": p, "body": body})
			es.mu.Unlock()
			t.Errorf("unexpected request: %s %s", r.Method, p)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return es
}

func editExec(t *testing.T, es *editServer, vals map[string]any) (map[string]any, error) {
	t.Helper()
	res, err := editExecute(context.Background(), common.ExecInput{
		Flags:  editFlags(t, vals),
		Tool:   "edit",
		Client: client.New(es.srv.URL),
	})
	return res.Body, err
}

func TestEdit_FirstEditFlow(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index",
		"ops": `[{"op":"replace_props","target":"111","props":{"heading":"X"}},
		         {"op":"update_slot","target":"111.blocks[0]","props":{"title":"Y"}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	if body["oseid"] != "ose_new" || body["session_created"] != true || body["promoted"] != false {
		t.Fatalf("body = %v", body)
	}
	applied := body["applied"].([]map[string]any)
	if len(applied) != 2 || applied[0]["result"] != "success" || applied[1]["result"] != "success" {
		t.Fatalf("applied = %v", applied)
	}
	preview := body["preview_url"].(string)
	if !strings.Contains(preview, "unit.myshoplaza.com") || !strings.Contains(preview, "oseid=ose_new") {
		t.Errorf("preview_url = %q", preview)
	}
	// The whole batch travels in ONE request; update_slot translates to the
	// server's replace_props with a dot-index block path.
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if batch == nil {
		t.Fatal("batch-ops never sent")
	}
	ops := batch["operations"].([]any)
	if len(ops) != 2 {
		t.Fatalf("operations = %v", ops)
	}
	first := ops[0].(map[string]any)
	second := ops[1].(map[string]any)
	if first["op"] != "replace_props" || first["target"] != "111" {
		t.Errorf("op[0] = %v", first)
	}
	if second["op"] != "replace_props" || second["target"] != "111.blocks.0" {
		t.Errorf("op[1] = %v, want translated update_slot with dot path", second)
	}
}

func TestEdit_SessionReuseAndImplicitReadOnlyWhenNeeded(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	// Pure block-level props batch with --session: no create-session, no schemas-list.
	_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_given",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"b"}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	for _, wr := range es.writes {
		p := wr["path"].(string)
		if strings.HasSuffix(p, "/edit-sessions") || strings.HasSuffix(p, "/sections") && wr["method"] == "GET" {
			t.Errorf("unexpected call: %v", p)
		}
		if !strings.Contains(p, "ose_given") {
			t.Errorf("write not addressed to the given session: %v", p)
		}
	}
}

// TestEdit_PreviewPathByTemplate pins the preview_url path resolution:
// resource templates point at a representative item, static/index at /.
func TestEdit_PreviewPathByTemplate(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"b"}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	preview := body["preview_url"].(string)
	if !strings.Contains(preview, "/products/demo-product?") {
		t.Errorf("preview_url = %q, want /products/demo-product path", preview)
	}

	body, err = editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"b"}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	if preview := body["preview_url"].(string); !strings.Contains(preview, "unit.myshoplaza.com/?") {
		t.Errorf("index preview_url = %q, want homepage path", preview)
	}
}

// TestPreviewPageName covers the template/file → (page name, custom suffix) split.
func TestPreviewPageName(t *testing.T) {
	cases := []struct{ template, file, page, suffix string }{
		{"index", "", "index", ""},
		{"product.custom", "", "product", "custom"},
		{"page.20260909144720", "", "page", "20260909144720"},
		{"", "templates/page.summer.liquid", "page", "summer"},
		{"p.landing-707472896611598091", "", "p.landing-707472896611598091", ""}, // funnel page: one name, no suffix split
		{"", "templates/p.checkout-707472896611598091.liquid", "p.checkout-707472896611598091", ""},
		{"p.detail-707472896611598091", "", "p.detail-707472896611598091", ""},
		{"", "sections/foo.liquid", "", ""}, // non-templates group: no storefront page
		{"", "", "", ""},
	}
	for _, c := range cases {
		page, suffix := previewPageName(c.template, c.file)
		if page != c.page || suffix != c.suffix {
			t.Errorf("previewPageName(%q, %q) = (%q, %q), want (%q, %q)", c.template, c.file, page, suffix, c.page, c.suffix)
		}
	}
}

// TestResolvePreviewPath_LocalOnly covers the paths that never touch the
// network: static pages and unknown templates (nil client proves it).
func TestResolvePreviewPath_LocalOnly(t *testing.T) {
	cases := []struct{ template, want string }{
		{"index", ""},
		{"cart", "cart"},
		{"search", "search"},
		{"404", "404"},
		{"order_verify", "account/order-lookup"}, // only lookup has a fixed address
		{"password", "password"},
		{"customers/order", "account/order"},
		{"customers/addresses", "account/addresses"},
		{"customers/login", "account/login"},
		{"customers/reset_password", "account/resetpw"},
		{"p.landing-707472896611598091", "funnel/landing-707472896611598091"},
		{"p.detail-707472896611598091", "funnel/detail-707472896611598091"},
		{"p.checkout-707472896611598091", "funnel/checkout-707472896611598091"},
		{"p.default-landing", ""}, // blueprint, no storefront page
		{"whatever", ""},
	}
	for _, c := range cases {
		if got := resolvePreviewPath(context.Background(), nil, "", c.template, ""); got != c.want {
			t.Errorf("resolvePreviewPath(%q) = %q, want %q", c.template, got, c.want)
		}
	}
}

// TestResolvePreviewPath_CustomPageTemplate resolves a page template from a
// url-only list item, with and without a custom suffix.
func TestResolvePreviewPath_CustomPageTemplate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openapi/2026-01/pages" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"pages": []any{
			map[string]any{"id": 12065579, "title": "About Us", "url": "/pages/about-us"},
		}}})
	}))
	defer srv.Close()
	c := client.New(srv.URL)

	if got := resolvePreviewPath(context.Background(), c, "", "page.20260909144720", ""); got != "pages/about-us?template=20260909144720" {
		t.Errorf("custom page template = %q, want pages/about-us?template=20260909144720", got)
	}
	if got := resolvePreviewPath(context.Background(), c, "", "page", ""); got != "pages/about-us" {
		t.Errorf("default page template = %q, want pages/about-us", got)
	}
}

// TestFirstPathIn covers list-response shapes: named key, data wrapper, generic
// slice, url-only items, handle winning over url, and the empty fallback.
func TestFirstPathIn(t *testing.T) {
	cases := []struct {
		resp   map[string]any
		prefix string
		want   string
	}{
		{map[string]any{"products": []any{map[string]any{"handle": "p1"}}}, "products", "products/p1"},
		{map[string]any{"data": map[string]any{"collections": []any{map[string]any{"handle": "c1"}}}}, "collections", "collections/c1"},
		{map[string]any{"whatever": []any{map[string]any{"handle": "x1"}}}, "products", "products/x1"},
		{map[string]any{"pages": []any{map[string]any{"url": "/pages/about-us"}}}, "pages", "pages/about-us"},
		{map[string]any{"pages": []any{map[string]any{"handle": "h", "url": "/pages/u"}}}, "pages", "pages/h"},
		{map[string]any{"products": []any{}}, "products", ""},
		{map[string]any{}, "products", ""},
	}
	for _, c := range cases {
		if got := firstPathIn(c.resp, c.prefix); got != c.want {
			t.Errorf("firstPathIn(%v, %q) = %q, want %q", c.resp, c.prefix, got, c.want)
		}
	}
}

func TestEdit_MixedBatchRoutesPbAndBackfillsBody(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"b"}},
		         {"op":"update_pb","target":"222","ops":[{"action":"update","targetId":"0","settings":{}}]}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	applied := body["applied"].([]map[string]any)
	if len(applied) != 2 || applied[1]["result"] != "success" {
		t.Fatalf("applied = %v", applied)
	}
	// update_pb expands to remove+add, so it echoes both undo handles.
	if applied[0]["revert_id"] != "rv0" || fmt.Sprint(applied[1]["revert_ids"]) != "[rv1 rv2]" {
		t.Errorf("revert handles = %v / %v, want rv0 / [rv1 rv2]", applied[0]["revert_id"], applied[1]["revert_ids"])
	}
	// pb-block-save runs first and generates the replacement card.
	pb := editWriteBody(es, http.MethodPost, "/page-builder/blocks")
	if pb == nil {
		t.Fatal("update_pb never hit pb-block-save")
	}
	for k, want := range map[string]string{
		"event_type": "theme", "action": "save", "origin_template_id": "9527", "origin": "custom",
		"oseid": "ose_x", "doc_id": "d_index", "section_id": "222", "theme_id": "t_pub",
	} {
		if fmt.Sprint(pb[k]) != want {
			t.Errorf("pb body %s = %v, want %s", k, pb[k], want)
		}
	}
	// The batch swaps the card: remove_section old + add_section generated.
	batch := editWriteBody(es, http.MethodPost, "/operations")
	ops := batch["operations"].([]any)
	if len(ops) != 3 {
		t.Fatalf("operations = %v", ops)
	}
	rm := ops[1].(map[string]any)
	add := ops[2].(map[string]any)
	if rm["op"] != "remove_section" || rm["target"] != "222" {
		t.Errorf("op[1] = %v, want remove_section 222", rm)
	}
	card, _ := add["value"].(map[string]any)
	if add["op"] != "add_section" || card == nil || !strings.Contains(fmt.Sprint(card["type"]), "custom-9999/regenerated") {
		t.Errorf("op[2] = %v, want add_section with the regenerated card URI", add)
	}
	// settings must be a uuid→value map rebuilt from the schema defaults —
	// passing pb's schema LIST through verbatim makes the server reject the
	// numeric indexes as field names (invalid_field:0,1,2).
	cs, ok := card["settings"].(map[string]any)
	if !ok || cs["uuid-a"] != "A" || cs["uuid-b"] != "B" || len(cs) != 2 {
		t.Errorf("card settings = %#v, want {uuid-a:A, uuid-b:B}", card["settings"])
	}
	if _, isList := card["settings"].([]any); isList {
		t.Error("settings must never be the schema list")
	}
	if sch := card["schema"].(map[string]any); sch["settings"] == nil {
		t.Errorf("schema must carry the definition list: %v", sch)
	}
	// The generated section's id is recovered from the re-read.
	if applied[1]["new_section_id"] != "sec_new1" {
		t.Errorf("new_section_id = %v", applied[1]["new_section_id"])
	}
}

func TestEdit_AppendValidatesAndEchoesNewTarget(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"append_array_item","target":"111.blocks","value":{"type":"slide","settings":{}}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	applied := body["applied"].([]map[string]any)
	if applied[0]["new_target"] != "111.blocks[1]" { // container already holds 1 block
		t.Errorf("new_target = %v", applied[0]["new_target"])
	}

	// Second append would exceed max_blocks=2 (schema gate, client-side).
	_, err = editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"append_array_item","target":"111.blocks","value":{"type":"slide","settings":{}}},
		         {"op":"append_array_item","target":"111.blocks","value":{"type":"__bogus__","settings":{}}}]`})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
		t.Fatalf("err = %v, want validation", err)
	}
}

// TestValidateAppend_ContainerScope pins the schema gate to the container the
// append targets, not the enclosing section, and keeps app blocks out of the
// type check: "@app" never equals a block's URI type, and cards that accept
// app blocks (product) do not always declare it.
func TestValidateAppend_ContainerScope(t *testing.T) {
	inner := map[string]any{"schemas": map[string]any{
		"product": map[string]any{"blocks": []any{
			map[string]any{"type": "blocks/pd_info_group"},
		}},
		"blocks/pd_info_group": map[string]any{"max_blocks": float64(2), "blocks": []any{ // as JSON-decoded
			map[string]any{"type": "blocks/pd_info_title"},
			map[string]any{"type": "@app"},
		}},
		"blocks/pd_info_title": map[string]any{"blocks": []any{}},
	}}
	section := map[string]any{"id": "333", "type": "product", "blocks": []any{
		map[string]any{"type": "blocks/pd_info_group", "blocks": []any{
			map[string]any{"type": "blocks/pd_info_title"},
		}},
	}}
	const appBlock = "shoplazza://apps/publicapp/blocks/giftcard-index/2476"

	cases := []struct {
		name       string
		parentPath []int
		blockType  string
		wantErr    string
	}{
		{"app block into a group that declares @app", []int{0}, appBlock, ""},
		{"app block into the section itself", nil, appBlock, ""},
		{"native block scoped to the group", []int{0}, "blocks/pd_info_title", ""},
		{"group-only type rejected at section level", nil, "blocks/pd_info_title",
			`not allowed in "product"`},
		{"section-only type rejected inside the group", []int{0}, "blocks/pd_info_group",
			`not allowed in "blocks/pd_info_group"`},
		{"leaf takes nothing", []int{0, 0}, "blocks/pd_info_title",
			`"blocks/pd_info_title" takes no sub-blocks`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			container, children, err := containerAt(section, tc.parentPath)
			if err != nil {
				t.Fatalf("containerAt: %v", err)
			}
			err = validateAppend(inner, container, map[string]any{"type": tc.blockType}, len(children))
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("validateAppend = %v, want allowed", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("validateAppend = %v, want %q", err, tc.wantErr)
			}
		})
	}

	// max_blocks comes from the container too: the group's 2, not product's none.
	container, _, err := containerAt(section, []int{0})
	if err != nil {
		t.Fatalf("containerAt: %v", err)
	}
	if err := validateAppend(inner, container, map[string]any{"type": appBlock}, 2); err == nil {
		t.Error("append past the group's max_blocks was allowed")
	}
}

// TestEdit_AppendAppBlockIntoNestedGroup is the end-to-end of the above: the
// batch reaches the server with the container's dot path.
func TestEdit_AppendAppBlockIntoNestedGroup(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"append_array_item","target":"333.blocks[0].blocks",
		          "value":{"type":"shoplazza://apps/publicapp/blocks/giftcard-index/2476","settings":{}}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if batch == nil {
		t.Fatal("batch-ops never sent")
	}
	entry := batch["operations"].([]any)[0].(map[string]any)
	if entry["op"] != "append_array_item" || entry["target"] != "333.blocks.0.blocks" {
		t.Errorf("entry = %v, want append into the group's dot path", entry)
	}
	if got := body["applied"].([]map[string]any)[0]["new_target"]; got != "333.blocks[0].blocks[1]" {
		t.Errorf("new_target = %v", got)
	}
}

// TestEdit_RepeatedAppendsAdvanceTheIndex: the page snapshot is pre-batch, so
// two appends into one container must not both report the snapshot's length.
func TestEdit_RepeatedAppendsAdvanceTheIndex(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"append_array_item","target":"333.blocks[0].blocks","value":{"type":"blocks/pd_info_title"}},
		         {"op":"append_array_item","target":"333.blocks[0].blocks","value":{"type":"blocks/pd_info_title"}}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	applied := body["applied"].([]map[string]any)
	if applied[0]["new_target"] != "333.blocks[0].blocks[1]" || applied[1]["new_target"] != "333.blocks[0].blocks[2]" {
		t.Errorf("new_targets = %v / %v, want [1] then [2]", applied[0]["new_target"], applied[1]["new_target"])
	}

	// max_blocks (3 on the group) counts the batch's own appends: a third
	// append onto a container already holding one block overflows.
	_, err = editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"append_array_item","target":"333.blocks[0].blocks","value":{"type":"blocks/pd_info_title"}},
		         {"op":"append_array_item","target":"333.blocks[0].blocks","value":{"type":"blocks/pd_info_title"}},
		         {"op":"append_array_item","target":"333.blocks[0].blocks","value":{"type":"blocks/pd_info_title"}}]`})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
		t.Fatalf("err = %v, want validation on the batch's own max_blocks overflow", err)
	}
}

// TestEdit_UpdatePbGlobalCard: global- presets are page-builder cards too. The
// scope travels as pb-block-save's "origin" and the id goes in bare, without
// its family prefix.
func TestEdit_UpdatePbGlobalCard(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"update_pb","target":"444","ops":[{"action":"update","targetId":"0.1.0","settings":{"textColor":"rgb(0,128,0)"}}]}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	if applied := body["applied"].([]map[string]any); applied[0]["result"] != "success" {
		t.Fatalf("applied = %v", applied)
	}
	pb := editWriteBody(es, http.MethodPost, "/page-builder/blocks")
	if pb == nil {
		t.Fatal("update_pb never hit pb-block-save")
	}
	if pb["origin_template_id"] != "8801" || pb["origin"] != "global" {
		t.Errorf("pb body origin_template_id/origin = %v/%v, want 8801/global",
			pb["origin_template_id"], pb["origin"])
	}
}

// TestEdit_MoveArrayItem pins the block-reorder op: a bracket target goes in,
// the server's dot path plus a stringified destination index comes out, and the
// index is range-checked against the container before any call.
func TestEdit_MoveArrayItem(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	if _, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"move_array_item","target":"333.blocks[0]","to_index":0}]`}); err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	// The endpoint addresses the container and carries both indexes as strings.
	entry := editWriteBody(es, http.MethodPost, "/operations")["operations"].([]any)[0].(map[string]any)
	if entry["op"] != "move_array_item" || entry["target"] != "333.blocks" ||
		entry["move_target"] != "0" || entry["position"] != "0" {
		t.Errorf(`entry = %v, want move_array_item / 333.blocks / move_target "0" / position "0"`, entry)
	}

	// The endpoint's own spelling of the index is accepted too.
	if _, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x",
		"ops": `[{"op":"move_array_item","target":"333.blocks[0]","position":"0"}]`}); err != nil {
		t.Errorf("numeric position string rejected: %v", err)
	}

	for name, ops := range map[string]string{
		"out of range":     `[{"op":"move_array_item","target":"333.blocks[0].blocks[0]","to_index":7}]`,
		"index missing":    `[{"op":"move_array_item","target":"333.blocks[0]"}]`,
		"negative":         `[{"op":"move_array_item","target":"333.blocks[0]","to_index":-1}]`,
		"section target":   `[{"op":"move_array_item","target":"333","to_index":0}]`,
		"word position":    `[{"op":"move_array_item","target":"333.blocks[0]","position":"first"}]`,
		"container target": `[{"op":"move_array_item","target":"333.blocks","to_index":0}]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := editExec(t, es, map[string]any{"template": "product", "session": "ose_x", "ops": ops})
			var exitErr *output.ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
				t.Fatalf("err = %v, want validation", err)
			}
		})
	}
}

func TestEdit_AddSectionEchoesNewSectionID(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"add_section","name":"rich_text"}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	applied := body["applied"].([]map[string]any)
	if applied[0]["new_section_id"] != "sec_new1" { // recovered by re-reading the session
		t.Errorf("new_section_id = %v", applied[0]["new_section_id"])
	}
}

// TestEdit_AddSectionCarriesValue pins that a plain add_section forwards
// value.settings / value.blocks into the batch entry (they used to be dropped
// silently), while an add without value still sends the empty defaults.
func TestEdit_AddSectionCarriesValue(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"add_section","name":"rich_text","value":{"settings":{"text_align":"left"},"blocks":[{"type":"rich_head","settings":{"heading":"A"}}]}},
		         {"op":"add_section","name":"rich_text"}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if batch == nil {
		t.Fatal("batch-ops never sent")
	}
	ops := batch["operations"].([]any)
	filled, _ := ops[0].(map[string]any)["value"].(map[string]any)
	if filled["type"] != "rich_text" || filled["name"] != "rich_text" {
		t.Errorf("value type/name = %v/%v, want rich_text", filled["type"], filled["name"])
	}
	if settings, _ := filled["settings"].(map[string]any); settings["text_align"] != "left" {
		t.Errorf("value.settings = %v, want text_align:left carried", filled["settings"])
	}
	blocks, _ := filled["blocks"].([]any)
	if len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "rich_head" {
		t.Errorf("value.blocks = %v, want the one rich_head block carried", filled["blocks"])
	}
	bare, _ := ops[1].(map[string]any)["value"].(map[string]any)
	if settings, _ := bare["settings"].(map[string]any); len(settings) != 0 {
		t.Errorf("bare add settings = %v, want empty", bare["settings"])
	}
	if blocks, _ := bare["blocks"].([]any); len(blocks) != 0 {
		t.Errorf("bare add blocks = %v, want empty", bare["blocks"])
	}
}

// editWriteBody returns the decoded body of the first recorded write matching
// (method, path suffix).
func editWriteBody(es *editServer, method, pathSuffix string) map[string]any {
	es.mu.Lock()
	defer es.mu.Unlock()
	for _, wr := range es.writes {
		if wr["method"] == method && strings.HasSuffix(fmt.Sprint(wr["path"]), pathSuffix) {
			if b, ok := wr["body"].(map[string]any); ok {
				return b
			}
		}
	}
	return nil
}

// TestEdit_AddSectionPbMode pins the pb add flow: pb-single-blocks resolves
// the template to its full type URI, which travels as the add_section value.
func TestEdit_AddSectionPbMode(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"add_section","pb":true,"template_id":"global-777","position":"last"}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if batch == nil {
		t.Fatal("batch-ops never sent")
	}
	add := batch["operations"].([]any)[0].(map[string]any)
	value, _ := add["value"].(map[string]any)
	if add["op"] != "add_section" || value == nil ||
		value["type"] != "shoplazza://apps/page-builder/blocks/global-777/hash9527" {
		t.Errorf("add entry = %v, want value.type resolved via pb-single-blocks", add)
	}
	applied := body["applied"].([]map[string]any)
	if applied[0]["new_section_id"] != "sec_new1" {
		t.Errorf("new_section_id = %v", applied[0]["new_section_id"])
	}
}

func TestEdit_PositionTranslationAndPlacement(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	// move_section "position first" resolves against the section's own area
	// layout into the server's {position, move_target} pair.
	if _, err := editExec(t, es, map[string]any{"template": "index",
		"ops": `[{"op":"move_section","target":"hsec1","position":"first"}]`}); err != nil {
		t.Fatalf("move header: %v", err)
	}
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if batch == nil {
		t.Fatal("batch-ops never sent")
	}
	mv := batch["operations"].([]any)[0].(map[string]any)
	if mv["op"] != "move_section" || mv["position"] != "before" || mv["move_target"] != "hsec1" {
		t.Errorf("move entry = %v, want before/hsec1 (first of its area)", mv)
	}

	// add_section with a position carries {target, position}; no placement batch follows.
	es.mu.Lock()
	es.writes = nil
	es.mu.Unlock()
	body, err := editExec(t, es, map[string]any{"template": "index",
		"ops": `[{"op":"add_section","name":"rich_text","position":"after:111"}]`})
	if err != nil {
		t.Fatalf("add after: %v", err)
	}
	batches := editBatches(es)
	if len(batches) != 1 {
		t.Fatalf("batches = %d, want exactly one (add carries its own placement)", len(batches))
	}
	add := batches[0]["operations"].([]any)[0].(map[string]any)
	if add["op"] != "add_section" || add["target"] != "111" || add["position"] != "after" {
		t.Errorf("add entry = %v, want target=111 position=after", add)
	}
	row := body["applied"].([]map[string]any)[0]
	if row["new_section_id"] != "sec_new1" || row["to_index_id"] != "111" {
		t.Errorf("applied row = %v, want new_section_id=sec_new1 to_index_id=111", row)
	}
}

// editBatches returns the bodies of every batch-ops request sent, in order.
func editBatches(es *editServer) []map[string]any {
	var batches []map[string]any
	es.mu.Lock()
	defer es.mu.Unlock()
	for _, wr := range es.writes {
		if strings.HasSuffix(fmt.Sprint(wr["path"]), "/operations") {
			batches = append(batches, wr["body"].(map[string]any))
		}
	}
	return batches
}

// TestEdit_AddSectionIntoHeaderGroup: an add anchored on a header member lands
// in the header group, which move_section can't reach.
func TestEdit_AddSectionIntoHeaderGroup(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index",
		"ops": `[{"op":"add_section","name":"shoplazza://apps/x/blocks/lang/1","position":"after:hsec1"}]`})
	if err != nil {
		t.Fatalf("add into header: %v", err)
	}
	batches := editBatches(es)
	if len(batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(batches))
	}
	add := batches[0]["operations"].([]any)[0].(map[string]any)
	if add["target"] != "hsec1" || add["position"] != "after" {
		t.Errorf("add entry = %v, want target=hsec1 position=after", add)
	}
	row := body["applied"].([]map[string]any)[0]
	if row["new_section_id"] != "sec_new1" || row["to_index_id"] != "hsec1" {
		t.Errorf("applied row = %v, want new_section_id=sec_new1 to_index_id=hsec1", row)
	}
}

// TestEdit_EchoFieldsForConsumers checks to_index_id, visible, revert_id, doc_id
// and template_id.
func TestEdit_EchoFieldsForConsumers(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	// Page layout in the mock: 111, 222, 444, 333 (then appended adds).
	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"set_visibility","target":"111","visible":false},
		         {"op":"move_section","target":"333","position":"before:222"},
		         {"op":"move_section","target":"222","position":"first"},
		         {"op":"move_section","target":"111","position":"before:222"},
		         {"op":"add_section","name":"rich_text"},
		         {"op":"add_section","name":"rich_text","position":"first"},
		         {"op":"add_section","name":"rich_text","position":"after:444"}]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	applied := body["applied"].([]map[string]any)
	if len(applied) != 7 {
		t.Fatalf("applied = %v", applied)
	}
	if applied[0]["visible"] != false || applied[0]["revert_id"] != "rv0" {
		t.Errorf("set_visibility row = %v, want visible=false revert_id=rv0", applied[0])
	}
	want := map[int]any{
		1: "111",      // before 222 → follows 111
		2: "",         // first of its area
		3: "",         // before 222 while sitting right before it: skip itself → first
		4: "sec_new3", // appended last, then the add placed after 444 slid in front of it
		5: "",         // placed first
		6: "444",      // placed after 444
	}
	for i, to := range want {
		if got, ok := applied[i]["to_index_id"]; !ok || got != to {
			t.Errorf("applied[%d] to_index_id = %v (present=%v), want %q; row=%v", i, got, ok, to, applied[i])
		}
	}
	if applied[6]["new_section_id"] != "sec_new3" {
		t.Errorf("new_section_id = %v", applied[6]["new_section_id"])
	}
	if body["doc_id"] != "d_index" {
		t.Errorf("doc_id = %v, want d_index", body["doc_id"])
	}
	if _, has := body["template_id"]; has {
		t.Errorf("template_id must be absent for a system template, got %v", body["template_id"])
	}

	// A custom resource template echoes its theme-templates id as digits.
	body, err = editExec(t, es, map[string]any{"template": "product.custom", "session": "ose_x",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`})
	if err != nil {
		t.Fatalf("custom template edit: %v", err)
	}
	if body["template_id"] != "1234567890123456789" {
		t.Errorf("template_id = %v, want 1234567890123456789", body["template_id"])
	}
	if !strings.Contains(getString(body, "preview_url"), "template=custom") {
		t.Errorf("preview_url = %v", body["preview_url"])
	}
}

func TestEdit_ErrorCarriesExample(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	// update_slot missing props → validation error must carry a valid example.
	_, err := editExec(t, es, map[string]any{"template": "index",
		"ops": `[{"op":"update_slot","target":"111.blocks[0]"}]`})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
		t.Fatalf("err = %v, want validation ExitError", err)
	}
	if !strings.Contains(fmt.Sprint(exitErr.Envelope()["example"]), `"op":"update_slot"`) {
		t.Errorf("error example = %v, want an update_slot sample", exitErr.Envelope()["example"])
	}
}

// TestEdit_BatchPartialFailure pins the independent-application contract:
// one failed op does not stop the others; the envelope carries per-op results.
func TestEdit_BatchPartialFailure(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()
	es.failResults = map[int]string{1: "target_not_found"}

	_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"1"}},
		         {"op":"replace_props","target":"222","props":{"b":"2"}},
		         {"op":"replace_props","target":"111","props":{"c":"3"}}]`})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != output.ExitAPI {
		t.Fatalf("err = %v, want api ExitError", err)
	}
	env := exitErr.Envelope()
	if env["oseid"] != "ose_x" {
		t.Errorf("envelope oseid = %v", env["oseid"])
	}
	results := env["results"].([]map[string]any)
	if len(results) != 3 || results[0]["result"] != "success" ||
		results[1]["result"] != "target_not_found" || results[2]["result"] != "success" {
		t.Errorf("results = %v", results)
	}
	if fmt.Sprint(env["failed"]) != "[1]" {
		t.Errorf("failed = %v", env["failed"])
	}
	if !strings.Contains(fmt.Sprint(env["hint"]), "--session ose_x") {
		t.Errorf("hint = %v", env["hint"])
	}
	// The whole batch still went out in one request.
	batch := editWriteBody(es, http.MethodPost, "/operations")
	if n := len(batch["operations"].([]any)); n != 3 {
		t.Errorf("operations sent = %d, want 3", n)
	}
}

func TestEdit_PromoteAndConflict(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x", "promote": true,
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if body["promoted"] != true {
		t.Errorf("promoted = %v", body["promoted"])
	}

	es.conflict = true
	_, err = editExec(t, es, map[string]any{"template": "index", "session": "ose_x", "promote": true,
		"ops": `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`})
	var exitErr *output.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("err = %v, want ExitError", err)
	}
	env := exitErr.Envelope()
	if env["conflict"] != true || env["preview_url"] == nil {
		t.Errorf("conflict envelope = %v", env)
	}
	if !strings.Contains(fmt.Sprint(env["hint"]), "force") {
		t.Errorf("hint = %v", env["hint"])
	}
}

// TestEdit_PublishChain covers the --publish surface end to end: the gate on
// --promote, the batch → promote → publish order, the success body, and the
// promoted-but-not-published error window.
func TestEdit_PublishChain(t *testing.T) {
	const ops = `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`

	t.Run("publish without promote is refused before any request", func(t *testing.T) {
		es := newEditServer(t)
		defer es.srv.Close()
		_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x", "publish": true, "ops": ops})
		var exitErr *output.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
			t.Fatalf("err = %v, want validation", err)
		}
		if !strings.Contains(exitErr.Error(), "--publish requires --promote") {
			t.Errorf("message = %v", exitErr.Error())
		}
		if len(es.writes) != 0 {
			t.Errorf("network touched despite a pre-flight validation error: %v", es.writes)
		}
	})

	t.Run("order is batch then promote then publish", func(t *testing.T) {
		es := newEditServer(t)
		defer es.srv.Close()
		body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
			"promote": true, "publish": true, "ops": ops})
		if err != nil {
			t.Fatalf("editExecute: %v", err)
		}
		if body["promoted"] != true || body["published"] != true {
			t.Errorf("promoted/published = %v/%v", body["promoted"], body["published"])
		}
		if body["revoke_publish_id"] != "t_old" {
			t.Errorf("revoke_publish_id = %v, want t_old", body["revoke_publish_id"])
		}
		var seq []string
		es.mu.Lock()
		for _, wr := range es.writes {
			p := fmt.Sprint(wr["path"])
			switch {
			case strings.HasSuffix(p, "/operations"):
				seq = append(seq, "batch")
			case strings.HasSuffix(p, "/promote"):
				seq = append(seq, "promote")
			case strings.HasSuffix(p, "/publish"):
				seq = append(seq, "publish")
			}
		}
		es.mu.Unlock()
		if strings.Join(seq, ",") != "batch,promote,publish" {
			t.Errorf("sequence = %v", seq)
		}
	})

	t.Run("a promote conflict never reaches publish", func(t *testing.T) {
		es := newEditServer(t)
		defer es.srv.Close()
		es.conflict = true
		_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
			"promote": true, "publish": true, "ops": ops})
		var exitErr *output.ExitError
		if !errors.As(err, &exitErr) || exitErr.Envelope()["conflict"] != true {
			t.Fatalf("err = %v, want the conflict envelope", err)
		}
		if n := editWriteCount(es, http.MethodPatch, "/publish"); n != 0 {
			t.Errorf("publish sent %d times after a conflict, want 0", n)
		}
	})

	t.Run("publish failure reports the promote that already landed", func(t *testing.T) {
		es := newEditServer(t)
		defer es.srv.Close()
		es.publishFails = true
		_, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
			"promote": true, "publish": true, "ops": ops})
		var exitErr *output.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("err = %v, want ExitError", err)
		}
		env := exitErr.Envelope()
		if env["promoted"] != true || env["published"] != false {
			t.Errorf("promoted/published = %v/%v, want true/false", env["promoted"], env["published"])
		}
		for _, k := range []string{"oseid", "applied", "preview_url"} {
			if env[k] == nil {
				t.Errorf("envelope is missing %s: %v", k, env)
			}
		}
		if !strings.Contains(fmt.Sprint(env["hint"]), "themes publish") {
			t.Errorf("hint = %v, want the standalone publish retry", env["hint"])
		}
	})
}

// TestEdit_EmptyBatchPromotePublish is the "already previewed, now ship it"
// path: no ops to apply, so no batch request goes out at all.
func TestEdit_EmptyBatchPromotePublish(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	body, err := editExec(t, es, map[string]any{"template": "index", "session": "ose_x",
		"promote": true, "publish": true, "ops": `[]`})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	if applied, ok := body["applied"].([]map[string]any); !ok || len(applied) != 0 {
		t.Errorf("applied = %#v, want an empty array", body["applied"])
	}
	if body["promoted"] != true || body["published"] != true {
		t.Errorf("promoted/published = %v/%v", body["promoted"], body["published"])
	}
	if n := editWriteCount(es, http.MethodPost, "/operations"); n != 0 {
		t.Errorf("batch-ops sent %d times for an empty batch, want 0", n)
	}
	for _, m := range []struct{ method, suffix string }{{http.MethodPost, "/promote"}, {http.MethodPatch, "/publish"}} {
		if editWriteCount(es, m.method, m.suffix) != 1 {
			t.Errorf("%s %s not sent exactly once", m.method, m.suffix)
		}
	}
}

// TestEdit_DryRunPublishPlan: the confirmation card is rendered from the plan
// list, so publish has to show up there — after promote, and without an empty
// batch plan when there are no ops.
func TestEdit_DryRunPublishPlan(t *testing.T) {
	paths := func(vals map[string]any) []string {
		t.Helper()
		res, err := editExecute(context.Background(), common.ExecInput{
			Flags: editFlags(t, vals), Tool: "edit", DryRun: true, Client: client.New("https://x"),
		})
		if err != nil {
			t.Fatalf("dry run: %v", err)
		}
		var out []string
		for _, p := range res.Plans {
			out = append(out, p.Method+" "+p.Path)
		}
		return out
	}

	got := paths(map[string]any{"template": "index", "theme": "t1", "session": "ose_x",
		"promote": true, "publish": true, "ops": `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`})
	want := []string{
		"GET /openapi/2026-01/themes/t1/doctree",
		"POST /openapi/2026-01/themes/edit-sessions/ose_x/files/<doc_id>/operations",
		"POST /openapi/2026-01/themes/edit-sessions/ose_x/promote",
		"PATCH /openapi/2026-01/themes/t1/publish",
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("plans =\n  %v\nwant\n  %v", got, want)
	}

	empty := paths(map[string]any{"template": "index", "theme": "t1", "session": "ose_x",
		"promote": true, "publish": true, "ops": `[]`})
	for _, p := range empty {
		if strings.HasSuffix(p, "/operations") {
			t.Errorf("empty batch produced a batch plan: %v", empty)
		}
	}
	if len(empty) != 3 || !strings.HasSuffix(empty[2], "/publish") {
		t.Errorf("empty-batch plans = %v", empty)
	}
}

// TestEdit_PromotePublishScope: --funnel-id / --doc-ids reach both the promote
// and the publish body as-is, a funnel page fills funnel_id from its template
// name, and the retry hints keep the same scope.
func TestEdit_PromotePublishScope(t *testing.T) {
	const ops = `[{"op":"replace_props","target":"111","props":{"a":"1"}}]`
	bodyOf := func(es *editServer, suffix string) map[string]any {
		t.Helper()
		es.mu.Lock()
		defer es.mu.Unlock()
		for _, wr := range es.writes {
			if strings.HasSuffix(fmt.Sprint(wr["path"]), suffix) {
				return wr["body"].(map[string]any)
			}
		}
		t.Fatalf("no %s request sent", suffix)
		return nil
	}
	run := func(vals map[string]any) (*editServer, error) {
		t.Helper()
		es := newEditServer(t)
		t.Cleanup(es.srv.Close)
		vals["session"], vals["ops"], vals["promote"], vals["publish"] = "ose_x", ops, true, true
		_, err := editExec(t, es, vals)
		return es, err
	}

	t.Run("a normal page keeps the whole-session promote and whole-theme publish", func(t *testing.T) {
		es, err := run(map[string]any{"template": "index"})
		if err != nil {
			t.Fatal(err)
		}
		if got := bodyOf(es, "/promote"); fmt.Sprint(got) != "map[force:false]" {
			t.Errorf("promote body = %v", got)
		}
		if got := bodyOf(es, "/publish"); len(got) != 0 {
			t.Errorf("publish body = %v, want none", got)
		}
	})

	t.Run("a funnel page scopes both to its own funnel", func(t *testing.T) {
		es, err := run(map[string]any{"template": "p.landing-707"})
		if err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"/promote", "/publish"} {
			if got := bodyOf(es, suffix)["funnel_id"]; got != "707" {
				t.Errorf("%s funnel_id = %v, want 707", suffix, got)
			}
		}
	})

	t.Run("explicit --funnel-id and --doc-ids pass through together", func(t *testing.T) {
		es, err := run(map[string]any{"template": "index", "funnel-id": "42", "doc-ids": "d1,d2"})
		if err != nil {
			t.Fatal(err)
		}
		for _, suffix := range []string{"/promote", "/publish"} {
			b := bodyOf(es, suffix)
			if b["funnel_id"] != "42" || fmt.Sprint(b["doc_ids"]) != "[d1 d2]" {
				t.Errorf("%s body = %v", suffix, b)
			}
		}
	})

	t.Run("bad scope flags are refused before any request", func(t *testing.T) {
		for name, vals := range map[string]map[string]any{
			"funnel id from another funnel": {"template": "p.landing-707", "funnel-id": "708", "session": "ose_x", "ops": ops, "promote": true},
			"non-numeric funnel id":         {"template": "index", "funnel-id": "abc", "session": "ose_x", "ops": ops, "promote": true},
			"funnel id without --promote":   {"template": "index", "funnel-id": "42", "ops": ops},
			"doc ids without --promote":     {"template": "index", "doc-ids": "d1", "ops": ops},
		} {
			es := newEditServer(t)
			_, err := editExec(t, es, vals)
			var exitErr *output.ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
				t.Errorf("%s: err = %v, want validation", name, err)
			}
			if len(es.writes) != 0 {
				t.Errorf("%s: network touched: %v", name, es.writes)
			}
			es.srv.Close()
		}
	})

	t.Run("retry hints keep the scope", func(t *testing.T) {
		es := newEditServer(t)
		defer es.srv.Close()
		es.conflict = true
		vals := map[string]any{"template": "p.landing-707", "session": "ose_x", "ops": ops, "promote": true}
		_, err := editExec(t, es, vals)
		var exitErr *output.ExitError
		if !errors.As(err, &exitErr) || !strings.Contains(fmt.Sprint(exitErr.Envelope()["hint"]), `{"force":true,"funnel_id":"707"}`) {
			t.Errorf("conflict hint = %v", err)
		}

		es.conflict, es.publishFails = false, true
		vals["publish"] = true
		_, err = editExec(t, es, vals)
		if !errors.As(err, &exitErr) || !strings.Contains(fmt.Sprint(exitErr.Envelope()["hint"]), `--data '{"funnel_id":"707"}'`) {
			t.Errorf("publish-failed hint = %v", err)
		}
	})

	t.Run("dry run shows the scope; a funnel blueprint gets none", func(t *testing.T) {
		bodies := func(template string) []any {
			res, err := editExecute(context.Background(), common.ExecInput{
				Flags: editFlags(t, map[string]any{"template": template, "theme": "t1", "session": "ose_x",
					"promote": true, "publish": true, "ops": `[]`}),
				Tool: "edit", DryRun: true, Client: client.New("https://x"),
			})
			if err != nil {
				t.Fatalf("dry run %s: %v", template, err)
			}
			var out []any
			for _, p := range res.Plans {
				if strings.HasSuffix(p.Path, "/promote") || strings.HasSuffix(p.Path, "/publish") {
					out = append(out, p.Body)
				}
			}
			return out
		}
		if got := fmt.Sprint(bodies("p.checkout-707")); got != "[map[force:false funnel_id:707] map[funnel_id:707]]" {
			t.Errorf("funnel page plans = %v", got)
		}
		if got := fmt.Sprint(bodies("p.detail-707")); got != "[map[force:false funnel_id:707] map[funnel_id:707]]" {
			t.Errorf("funnel detail page plans = %v", got)
		}
		if got := fmt.Sprint(bodies("p.default-707")); got != "[map[force:false] <nil>]" {
			t.Errorf("blueprint plans = %v", got)
		}
	})
}

func TestEdit_EmptyBatchRequiresPromoteAndSession(t *testing.T) {
	es := newEditServer(t)
	defer es.srv.Close()

	for name, flags := range map[string]map[string]any{
		"no promote": {"template": "index", "session": "ose_x", "ops": `[]`},
		"no session": {"template": "index", "promote": true, "ops": `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := editExec(t, es, flags)
			var exitErr *output.ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != output.ExitValidation {
				t.Fatalf("err = %v, want validation", err)
			}
			if len(es.writes) != 0 {
				t.Errorf("network touched: %v", es.writes)
			}
		})
	}
}

// editWriteCount counts recorded requests matching method + path suffix.
func editWriteCount(es *editServer, method, pathSuffix string) int {
	es.mu.Lock()
	defer es.mu.Unlock()
	n := 0
	for _, wr := range es.writes {
		if wr["method"] == method && strings.HasSuffix(fmt.Sprint(wr["path"]), pathSuffix) {
			n++
		}
	}
	return n
}

func TestValidateOps_Table(t *testing.T) {
	cases := []struct {
		name    string
		ops     string
		wantErr string // substring; empty = valid
	}{
		{"unknown op", `[{"op":"nope","target":"s"}]`, "unknown op"},
		{"update_slot needs block target", `[{"op":"update_slot","target":"s","props":{"a":1}}]`, "block path"},
		{"replace_props needs props", `[{"op":"replace_props","target":"s"}]`, "props is required"},
		{"append needs container", `[{"op":"append_array_item","target":"s.blocks[0]","value":{"type":"x"}}]`, "container path"},
		{"add_section pb needs template_id", `[{"op":"add_section","pb":true}]`, "template_id"},
		{"add_section pb rejects value", `[{"op":"add_section","pb":true,"template_id":"g1","value":{"settings":{}}}]`, "value is not accepted"},
		{"add_section value unknown key", `[{"op":"add_section","name":"rich_text","value":{"props":{"a":1}}}]`, "value.props is not supported"},
		{"add_section settings not object", `[{"op":"add_section","name":"rich_text","value":{"settings":[]}}]`, "value.settings must be an object"},
		{"add_section blocks not array", `[{"op":"add_section","name":"rich_text","value":{"blocks":{}}}]`, "value.blocks must be an array"},
		{"add_section block needs type", `[{"op":"add_section","name":"rich_text","value":{"blocks":[{"type":"a"},{"settings":{}}]}}]`, "value.blocks[1].type is required"},
		{"add_section value ok", `[{"op":"add_section","name":"rich_text","value":{"settings":{"k":"v"},"blocks":[{"type":"a","settings":{}}]}}]`, ""},
		{"add_section position ok", `[{"op":"add_section","name":"rich_text","position":"after:1752722305773"}]`, ""},
		// Group keywords are not anchors; a fixed header/footer only takes
		// after:header / before:footer on add, and is never a move anchor.
		{"add_section position fixed header ok", `[{"op":"add_section","name":"rich_text","position":"after:header"}]`, ""},
		{"add_section position fixed footer ok", `[{"op":"add_section","name":"rich_text","position":"before:footer"}]`, ""},
		{"add_section position before fixed header", `[{"op":"add_section","name":"rich_text","position":"before:header"}]`, "only takes after:header"},
		{"add_section position group keyword", `[{"op":"add_section","name":"rich_text","position":"before:header_sections"}]`, "not a section id"},
		{"move_section position fixed footer", `[{"op":"move_section","target":"s","position":"before:footer"}]`, "not a move anchor"},
		{"move needs to_index", `[{"op":"move_section","target":"s"}]`, "to_index"},
		{"visibility needs visible", `[{"op":"set_visibility","target":"s"}]`, "visible is required"},
		{"update_pb needs inner ops", `[{"op":"update_pb","target":"s"}]`, "ops is required"},
		{"descending violation", `[{"op":"remove_array_item","target":"s.blocks[0]"},{"op":"remove_array_item","target":"s.blocks[1]"}]`, "descending"},
		{"descending ok", `[{"op":"remove_array_item","target":"s.blocks[1]"},{"op":"remove_array_item","target":"s.blocks[0]"}]`, ""},
		{"cross-container independent", `[{"op":"remove_array_item","target":"s.blocks[0].blocks[0]"},{"op":"remove_array_item","target":"s.blocks[1]"}]`, ""},
	}
	for _, tc := range cases {
		ops, err := parseOps([]byte(tc.ops))
		if err == nil {
			err = validateOps(ops)
		}
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.wantErr)
		}
	}
}

// TestValidateOps_PbTemplateHint pins the discovery hint on the
// pb-without-template_id error (custom templates surface via source=custom).
func TestValidateOps_PbTemplateHint(t *testing.T) {
	ops, err := parseOps([]byte(`[{"op":"add_section","pb":true}]`))
	if err != nil {
		t.Fatalf("parseOps: %v", err)
	}
	var exitErr *output.ExitError
	if !errors.As(validateOps(ops), &exitErr) {
		t.Fatal("want *output.ExitError")
	}
	env := exitErr.Envelope()
	if !strings.Contains(fmt.Sprint(env["hint"]), `themes section cards --params '{"source":["pb","custom"]}'`) {
		t.Errorf("hint = %v, want section cards source=custom discovery", env["hint"])
	}
}

func TestEdit_DryRunZeroCall(t *testing.T) {
	res, err := editExecute(context.Background(), common.ExecInput{
		Flags: editFlags(t, map[string]any{"template": "index", "promote": true,
			"ops": `[{"op":"replace_props","target":"111","props":{"a":"b"}},
			         {"op":"update_pb","target":"222","ops":[{"action":"update","targetId":"0"}]}]`}),
		DryRun: true, // nil Client proves zero network
	})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	joined := ""
	for _, p := range res.Plans {
		joined += fmt.Sprintf("%s %s %v\n", p.Method, p.Path, p.Body) // %v keeps <placeholders> unescaped
	}
	for _, want := range []string{phThemeID, phDocID, phOseid, phCustomID, "/promote"} {
		if !strings.Contains(joined, want) {
			t.Errorf("plans missing %q:\n%s", want, joined)
		}
	}
}

func TestSnapshot_EditDryRun(t *testing.T) {
	res, err := editExecute(context.Background(), common.ExecInput{
		Flags: editFlags(t, map[string]any{"template": "index",
			"ops": `[{"op":"update_slot","target":"111.blocks[0]","props":{"title":"X"}},
			         {"op":"remove_array_item","target":"111.blocks[1]"},
			         {"op":"append_array_item","target":"111.blocks","value":{"type":"slide","settings":{}}},
			         {"op":"add_section","pb":true,"template_id":"global-777","position":"first"},
			         {"op":"add_section","name":"rich_text","value":{"settings":{"text_align":"left"},"blocks":[{"type":"rich_head","settings":{"heading":"A"}}]}},
			         {"op":"update_pb","target":"222","ops":[{"action":"update","targetId":"0","settings":{}}]}]`}),
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("editExecute: %v", err)
	}
	snapshot(t, "edit_dry_run", plansToMap(res.Plans))
}

func TestHelp_Edit(t *testing.T) {
	out := helpFor(t, "themes", "+edit")
	for _, want := range []string{"+edit", "--ops", "--session", "--promote", "apply and persist independently", "update_pb"} {
		if !strings.Contains(out, want) {
			t.Errorf("+edit help missing %q:\n%s", want, out)
		}
	}
}

// The confirmation is per-invocation: only --promote/--publish arm it, and the
// prompt names the theme this run actually targets.
func TestEditDestructiveIf_OnlyPromoteAndPublishConfirm(t *testing.T) {
	for _, tc := range []struct {
		name string
		vals map[string]any
		want string
	}{
		{"plain edit stays in the session", map[string]any{"ops": "[]"}, ""},
		{"promote", map[string]any{"ops": "[]", "promote": true},
			"Save onto live theme's draft? It ships with the next publish."},
		{"publish", map[string]any{"ops": "[]", "promote": true, "publish": true},
			"Publish live theme?"},
		{"explicit theme is named", map[string]any{"ops": "[]", "promote": true, "theme": "t_123"},
			"Save onto theme t_123's draft? It ships with the next publish."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := editShortcut.DestructiveIf(editFlags(t, tc.vals)); got != tc.want {
				t.Errorf("DestructiveIf = %q, want %q", got, tc.want)
			}
		})
	}
}
