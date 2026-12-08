package themes

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/output"
	"github.com/Shoplazza/shoplazza-cli/v2/shortcuts/common"
)

// themes +page — one-shot page read for agent-driven theme editing.
//
// Omitting --session creates a fresh edit session and echoes its oseid so the
// follow-up `themes +edit --session <oseid>` writes into the same snapshot.

// Placeholders for runtime-resolved ids in --dry-run plans (zero network calls).
const (
	phThemeID   = "<theme_id>"
	phDocID     = "<doc_id>"
	phOseid     = "<oseid>"
	phCustomID  = "<custom_id>"
	phBlockFile = "<block>.liquid"
)

// funnelPageRE matches the funnel page files the Funnel extension theme keeps
// under templates/: p.landing-<funnel_id>, p.detail-<funnel_id> (product
// detail) and p.checkout-<funnel_id>. The
// p.default-* siblings are the blueprints new funnels copy from and never open
// in the editor, so they stay out.
var funnelPageRE = regexp.MustCompile(`^p\.((landing|detail|checkout)-\d+)$`)

// funnelPagePath maps a funnel page template name to its storefront path
// ("funnel/landing-<id>"); "" for any other name.
func funnelPagePath(name string) string {
	m := funnelPageRE.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return "funnel/" + m[1]
}

var funnelPageTitles = map[string]string{"landing": "漏斗落地页", "detail": "漏斗详情页", "checkout": "漏斗结账页"}

// standardPageTitles maps standard template names to their display titles for
// `+page --list` (custom templates carry their own title from the API).
// Titles follow the page menu in the theme editor.
var standardPageTitles = map[string]string{
	"index":      "首页",
	"product":    "商品详情",
	"collection": "专辑详情",
	"cart":       "购物车",
	"page":       "自定义页",
	"search":     "搜索",
	"blog":       "博客专辑",
	"article":    "博客详情",
	"404":        "404",
	"password":   "密码",
	// Two menu entries share this template.
	"order_verify":             "订单查询 / 订单校验",
	"order":                    "订单详情",
	"customers/order":          "我的订单",
	"customers/addresses":      "地址簿",
	"customers/login":          "登录",
	"customers/register":       "注册",
	"customers/reset_password": "重置密码",
	"customers/coupon":         "我的优惠券",
	// Not in the editor menu; titles from the platform page-type table.
	"customers/account":       "个人中心",
	"customers/points":        "我的积分页",
	"customers/point_detail":  "我的积分明细页",
	"customers/track":         "个人中心物流页",
	"customers/reset_success": "重置密码成功",
}

var pageShortcut = common.Shortcut{
	Service:   "themes",
	Command:   "+page",
	StoreTier: true,
	Use:       "+page",
	Short:     "Read a template page: sections in render order, flattened blocks with ready-to-copy targets",
	Long: `Read one template page of a theme in a single call: sections in render
order with current settings, plus a depth-first flattened block list where
every row carries its "cname" display name and a pre-built "target" path —
copy that target verbatim into the ops of "themes +edit".

Omitting --session creates a fresh edit session (an edit draft copied from
the theme draft) and echoes its oseid; pass that oseid to the follow-up
"themes +edit --session" so read and write share one snapshot. Pass --session
to re-read an existing edit session instead.`,
	Example: `  # Read the index page: sections in render order, blocks with ready-to-copy targets
  shoplazza themes +page --template index

  # List the templates a theme has, standard and custom
  shoplazza themes +page --list`,
	Flags: []common.Flag{
		{Name: "template", Type: common.FlagString, Description: "Template name, e.g. index / product. Mutually exclusive with --file."},
		{Name: "file", Type: common.FlagString, Description: "Theme file path, e.g. templates/index.liquid. Mutually exclusive with --template."},
		{Name: "theme-id", Short: "t", Aliases: []string{"theme"}, Type: common.FlagString, Description: "Theme ID. Defaults to the published theme."},
		{Name: "session", Type: common.FlagString, Description: "Edit session id (oseid) to read. Omit to create a fresh session (echoed in the response)."},
		{Name: "area", Type: common.FlagString, Default: "all", Description: "Card area to read: all (default, every area with each section tagged by its own) | page | header | footer | global.", Completions: []string{"all", "page", "header", "footer", "global"}},
		{Name: "section", Type: common.FlagString, Description: "Focus on a single section id (a page-builder card auto-expands its canvas)."},
		{Name: "include", Type: common.FlagString, Description: "Comma-separated extras: schema (zh-CN field projection), pb (page-builder canvas)."},
		{Name: "list", Type: common.FlagBool, Description: "List available templates (standard + custom) instead of reading a page."},
	},
	Execute: pageExecute,
}

type pageInclude struct {
	Schema bool
	Pb     bool
}

func parseInclude(raw string) (pageInclude, error) {
	inc := pageInclude{}
	if raw == "" {
		return inc, nil
	}
	for _, part := range strings.Split(raw, ",") {
		switch strings.TrimSpace(part) {
		case "", "structure", "values": // structure+values are always included
		case "schema":
			inc.Schema = true
		case "pb":
			inc.Pb = true
		default:
			return inc, output.ErrValidation("unknown --include value %q", strings.TrimSpace(part)).
				WithHint("valid values: structure, values, schema, pb (comma-separated)")
		}
	}
	return inc, nil
}

func pageExecute(ctx context.Context, in common.ExecInput) (common.ExecResult, error) {
	themeID := in.Flags.GetString("theme-id")
	template := in.Flags.GetString("template")
	file := in.Flags.GetString("file")
	session := in.Flags.GetString("session")
	area := in.Flags.GetString("area")
	section := in.Flags.GetString("section")
	list := in.Flags.GetBool("list")

	inc, err := parseInclude(in.Flags.GetString("include"))
	if err != nil {
		return common.ExecResult{}, err
	}

	if list {
		if template != "" || file != "" || section != "" || inc.Schema || inc.Pb || area != "all" {
			return common.ExecResult{}, output.ErrValidation("--list cannot be combined with --template/--file/--section/--include/--area")
		}
		return pageList(ctx, in, themeID)
	}

	switch area {
	case "page", "header", "footer", "global", "all":
	default:
		return common.ExecResult{}, output.ErrValidation("invalid --area %q", area).
			WithHint("valid values: page, header, footer, global, all")
	}
	if _, _, err := templateLocation(template, file); err != nil {
		return common.ExecResult{}, err
	}

	if in.DryRun {
		return common.ExecResult{Plans: pageDryRunPlans(themeID, session, inc)}, nil
	}

	// Resolve chain + session (no --session means create one and echo it).
	themeID, docID, err := resolveThemeAndDoc(ctx, in.Client, themeID, template, file)
	if err != nil {
		return common.ExecResult{}, err
	}
	oseid, created := session, false
	if oseid == "" {
		resp, err := common.Send(ctx, in.Client, PlanCreateSession(themeID))
		if err != nil {
			return common.ExecResult{}, err
		}
		if oseid = extractOseid(resp); oseid == "" {
			return common.ExecResult{}, output.ErrInternal("create-session returned no oseid")
		}
		created = true
	}

	inner, err := fetchSections(ctx, in.Client, oseid, docID)
	if err != nil {
		if session != "" && isSessionNotFound(err) {
			return common.ExecResult{}, err // pass through verbatim, never auto-recreate
		}
		return common.ExecResult{}, err
	}
	byArea := sectionsByArea(inner)
	schemas := mapField(inner, "schemas")
	rowsByArea := map[string][]map[string]any{}
	for _, a := range []string{"page", "header", "footer", "global"} {
		rows := make([]map[string]any, 0, len(byArea[a]))
		for _, m := range byArea[a] {
			rows = append(rows, buildSectionRow(m, schemas))
		}
		rowsByArea[a] = rows
	}

	body := map[string]any{"oseid": oseid, "session_created": created}
	var selected []map[string]any
	switch area {
	case "page":
		selected = rowsByArea["page"]
		body["sections"] = selected
		body["areas"] = map[string]any{
			"header": len(rowsByArea["header"]), "footer": len(rowsByArea["footer"]), "global": len(rowsByArea["global"]),
		}
	case "header", "footer", "global":
		selected = rowsByArea[area]
		body["sections"] = selected
	case "all":
		// flat sections across areas, each tagged with its area, plus area counts
		for _, a := range []string{"page", "header", "footer", "global"} {
			for _, r := range rowsByArea[a] {
				r["area"] = a
			}
			selected = append(selected, rowsByArea[a]...)
		}
		body["sections"] = selected
		body["areas"] = map[string]any{
			"page": len(rowsByArea["page"]), "header": len(rowsByArea["header"]),
			"footer": len(rowsByArea["footer"]), "global": len(rowsByArea["global"]),
		}
	}

	if section != "" {
		row := findSectionRow(selected, section)
		if row == nil {
			return common.ExecResult{}, output.ErrValidation("section %q not found in area %q", section, area).
				WithHint("check the sections list of `themes +page` (or switch --area)")
		}
		if isPbType(getString(row, "type")) {
			inc.Pb = true
		}
		selected = []map[string]any{row}
		body["sections"] = selected
	}

	if inc.Pb {
		expandPbCanvas(ctx, in, selected)
	}
	if inc.Schema {
		types := map[string]bool{}
		for _, row := range selected {
			types[getString(row, "type")] = true
		}
		schemas := fillDeclaredBlockSchemas(ctx, in, themeID, mapField(inner, "schemas"), types)
		body["schema"] = projectSchemas(schemas, types)
	}
	return common.ExecResult{Body: body}, nil
}

// pageDryRunPlans lists every intended request without sending any (strict
// zero-call + placeholders).
func pageDryRunPlans(themeID, session string, inc pageInclude) []common.PlannedRequest {
	themeRef, plans := dryRunThemeRef(themeID)
	plans = append(plans, PlanDocTree(themeRef))
	oseidRef := session
	if oseidRef == "" {
		oseidRef = phOseid
		plans = append(plans, PlanCreateSession(themeRef)) // will create session
	}
	plans = append(plans, PlanSchemasList(oseidRef, phDocID))
	if inc.Schema {
		// Only sent for declared theme blocks the page has not placed yet.
		plans = append(plans, PlanDocGet(themeRef, map[string]any{"type": "blocks", "location": phBlockFile}))
	}
	if inc.Pb {
		plans = append(plans, PlanPbSummary(phCustomID, "custom"))
	}
	return plans
}

// fillDeclaredBlockSchemas adds the schemas of theme blocks ("blocks/<name>")
// that a card declares but the page has not placed: the sections payload only
// ships schemas for placed types, so without this an empty slot (lp_menu in a
// fresh footer) shows up as schema_missing and its field ids stay unknown.
// Each such block is read from blocks/<name>.liquid. Rounds repeat because a
// fetched block can declare further unplaced blocks. A failed read leaves the
// type absent, so it still projects as schema_missing.
func fillDeclaredBlockSchemas(ctx context.Context, in common.ExecInput, themeID string, schemas map[string]any, types map[string]bool) map[string]any {
	if schemas == nil {
		schemas = map[string]any{}
	}
	seen := map[string]bool{} // every declared type already walked or queued
	queue := make([]string, 0, len(types))
	for t := range types {
		seen[t] = true
		queue = append(queue, t)
	}
	for len(queue) > 0 {
		var want []string
		for len(queue) > 0 {
			t := queue[0]
			queue = queue[1:]
			decls, _ := mapField(schemas, t)["blocks"].([]any)
			for _, d := range decls {
				bt := getString(asMap(d), "type")
				if bt == "" || seen[bt] {
					continue
				}
				seen[bt] = true
				switch {
				case schemas[bt] != nil:
					queue = append(queue, bt) // shipped: walk its own declarations
				case strings.HasPrefix(bt, "blocks/"):
					want = append(want, bt)
				}
			}
		}
		for bt, sch := range fetchBlockSchemas(ctx, in, themeID, want) {
			schemas[bt] = sch
			queue = append(queue, bt)
		}
	}
	return schemas
}

// fetchBlockSchemas reads blocks/<name>.liquid for each type, at most 4 at a
// time, and returns the parsed {% schema %} of the ones that resolved.
func fetchBlockSchemas(ctx context.Context, in common.ExecInput, themeID string, blockTypes []string) map[string]any {
	out := map[string]any{}
	var mu sync.Mutex
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, bt := range blockTypes {
		wg.Add(1)
		go func(bt string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			loc := strings.TrimPrefix(bt, "blocks/") + ".liquid"
			content, err := fetchThemeFile(ctx, in, themeID, "blocks", loc)
			if err != nil {
				return
			}
			sch, err := extractSchema(content)
			if err != nil {
				return
			}
			mu.Lock()
			out[bt] = sch
			mu.Unlock()
		}(bt)
	}
	wg.Wait()
	return out
}

// pageList implements +page --list: standard templates from the doctree plus
// custom templates from list-templates, in one discovery payload.
func pageList(ctx context.Context, in common.ExecInput, themeID string) (common.ExecResult, error) {
	if in.DryRun {
		themeRef, plans := dryRunThemeRef(themeID)
		plans = append(plans,
			PlanDocTree(themeRef),
			PlanListTemplates(themeRef, map[string]any{"per_page": "100"}),
		)
		return common.ExecResult{Plans: plans}, nil
	}

	if themeID == "" {
		resp, err := common.Send(ctx, in.Client, PlanThemesList(map[string]any{"published": "1"}))
		if err != nil {
			return common.ExecResult{}, err
		}
		if themeID = publishedThemeID(resp); themeID == "" {
			return common.ExecResult{}, output.ErrValidation("no published theme found").
				WithHint("pass --theme-id <theme_id> explicitly (see `themes list`)")
		}
	}

	// doctree and list-templates are independent reads — fetch concurrently,
	// keeping doctree's error precedence.
	var customResp map[string]any
	var customErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		customResp, customErr = common.Send(ctx, in.Client, PlanListTemplates(themeID, map[string]any{"per_page": "100"}))
	}()
	treeResp, treeErr := common.Send(ctx, in.Client, PlanDocTree(themeID))
	<-done
	if treeErr != nil {
		return common.ExecResult{}, treeErr
	}
	if customErr != nil {
		return common.ExecResult{}, customErr
	}

	var templates []map[string]any
	for _, item := range doctreeGroupItems(treeResp, "templates") {
		location := getString(item, "location")
		name := strings.TrimSuffix(location, ".liquid")
		if name == "" {
			continue
		}
		if fp := funnelPagePath(name); fp != "" {
			kind := funnelPageRE.FindStringSubmatch(name)[2]
			templates = append(templates, map[string]any{"template": name, "type": "funnel", "title": funnelPageTitles[kind], "url": "/" + fp})
			continue
		}
		if strings.Contains(name, ".") { // custom suffixed files come from list-templates
			continue
		}
		title := standardPageTitles[name]
		if title == "" {
			title = name
		}
		entry := map[string]any{"template": name, "type": "system", "title": title}
		if name == "index" {
			entry["url"] = "/"
		}
		templates = append(templates, entry)
	}

	root := customResp
	if d := mapField(customResp, "data"); d != nil {
		root = d
	}
	for _, item := range mapSlice(root["theme_templates"]) {
		typ := getString(item, "type")
		name := typ
		if suffix := getString(item, "suffix"); suffix != "" {
			name = typ + "." + suffix
		}
		entry := map[string]any{"template": name, "type": typ, "title": getString(item, "title")}
		if v := anyToString(item["id"]); v != "" {
			entry["template_id"] = v
		}
		if v := getString(item, "obj_title"); v != "" {
			entry["obj_title"] = v
		}
		if v := getString(item, "updated_at"); v != "" {
			entry["updated_at"] = v
		}
		templates = append(templates, entry)
	}
	return common.ExecResult{Body: map[string]any{"theme_id": themeID, "templates": templates}}, nil
}

// blockCName returns a block type's display name, which the response carries
// pre-parsed in the sibling schemas map as presets[0].cname.
func blockCName(schemas map[string]any, blockType string) any {
	if presets := mapSlice(mapField(schemas, blockType)["presets"]); len(presets) > 0 {
		return presets[0]["cname"]
	}
	return nil
}

// buildSectionRow converts one schemas-list card into the +page output row
// (id, visible, settings, flattened blocks); PB custom cards get kind:"pb".
func buildSectionRow(m map[string]any, schemas map[string]any) map[string]any {
	id := anyToString(m["id"])
	typ := getString(m, "type")
	row := map[string]any{
		"section_id": id,
		"type":       typ,
		// set_visibility toggles "disabled"; "display" is a separate signal.
		"visible":  m["display"] != false && m["disabled"] != true,
		"settings": mapField(m, "settings"),
	}
	// pb cards carry the display name in schema.name (top-level name is the
	// slug); theme/app cards carry it in name; fixed cards have none.
	var name any
	if isPbType(typ) {
		if s := mapField(m, "schema"); s != nil {
			name = s["name"]
		}
	} else {
		name = m["name"]
	}
	if name != nil && name != "" {
		row["name"] = name
	}
	blocks, _ := m["blocks"].([]any)
	flat := flattenBlocks(id, blocks)
	rows := make([]map[string]any, 0, len(flat))
	for _, b := range flat {
		br := map[string]any{"type": b.Type, "settings": b.Settings, "target": b.Target}
		if c := blockCName(schemas, b.Type); c != nil {
			br["cname"] = c
		}
		rows = append(rows, br)
	}
	row["blocks"] = rows
	if isPbType(typ) {
		row["kind"] = "pb"
	}
	return row
}

func findSectionRow(rows []map[string]any, sectionID string) map[string]any {
	for _, row := range rows {
		if getString(row, "section_id") == sectionID {
			return row
		}
	}
	return nil
}

// expandPbCanvas fetches canvas text for every kind:"pb" row concurrently;
// per-card failures degrade to canvas_error (theme-baked PB templates can 404).
func expandPbCanvas(ctx context.Context, in common.ExecInput, rows []map[string]any) {
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, row := range rows {
		templateID, scope, ok := pbTemplateRef(getString(row, "type"))
		if !ok {
			continue
		}
		wg.Add(1)
		go func(row map[string]any, templateID, scope string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			resp, err := common.Send(ctx, in.Client, PlanPbSummary(templateID, scope))
			if err != nil {
				// Identify the card, then pass the summary error through
				// verbatim — status and body are the server's to interpret.
				row["canvas_error"] = fmt.Sprintf("pb %s template %s: %v", scope, templateID, err)
				return
			}
			root := unwrapData(resp)
			row["canvas"] = getString(root, "text")
		}(row, templateID, scope)
	}
	wg.Wait()
}

// projectSchemas trims the bilingual card schemas down to a zh-CN projection
// for the card types present in the output.
func projectSchemas(schemas map[string]any, types map[string]bool) map[string]any {
	out := map[string]any{}
	for typ := range types {
		card := mapField(schemas, typ)
		if card == nil {
			continue
		}
		proj := map[string]any{}
		if settings, ok := card["settings"].([]any); ok {
			proj["settings"] = projectSettings(settings)
		}
		// Constraint metadata +edit needs before deleting / adding / reordering.
		for _, k := range []string{"max_blocks", "limit", "deletable", "collapse", "templates"} {
			if v, ok := card[k]; ok && v != nil {
				proj[k] = v
			}
		}
		if blocks, ok := card["blocks"].([]any); ok {
			proj["blocks"] = projectDecls(schemas, blocks, map[string]bool{typ: true})
		}
		out[typ] = proj
	}
	return out
}

// projectDecls projects a blocks declaration list, keyed by block type.
// ancestors holds the types on the path from the card down, so a block that
// (directly or indirectly) declares itself is not expanded again.
func projectDecls(schemas map[string]any, blocks []any, ancestors map[string]bool) map[string]any {
	sub := map[string]any{}
	for _, b := range blocks {
		bm := asMap(b)
		if bm == nil {
			continue
		}
		if btype := getString(bm, "type"); btype != "" {
			sub[btype] = projectBlock(schemas, bm, btype, ancestors)
		}
	}
	return sub
}

// projectBlock projects one entry of a card's blocks list. Such an entry only
// *declares* a sub-block ({type} plus an optional static flag, and rarely
// card-specific settings) — the block's own fields and display name live under
// the sibling top-level schemas key of the same type. A container block
// (lp_column, pd_info_group) declares its own children there too; those are
// projected recursively under "blocks".
func projectBlock(schemas, decl map[string]any, btype string, ancestors map[string]bool) map[string]any {
	ref := mapField(schemas, btype)
	entry := map[string]any{}
	switch {
	case btype == appBlockSentinel:
		// Not a block type: the card accepts URI-addressed app blocks.
		entry["app_blocks"] = true
	case ref == nil:
		// Declared but the payload ships no schema for it — distinct from a
		// block that genuinely takes no fields.
		entry["schema_missing"] = true
	}
	if l := blockLabel(decl, ref); l != "" {
		entry["label"] = l
	}
	// Settings inlined on the declaration override the shared schema (atc_toast
	// renames atc_success_button's field), so they win when both exist.
	settings, _ := decl["settings"].([]any)
	if settings == nil && ref != nil {
		settings, _ = ref["settings"].([]any)
	}
	if settings != nil {
		entry["settings"] = projectSettings(settings)
	}
	if v, ok := decl["static"]; ok && v != nil {
		entry["static"] = v
	}
	for _, k := range []string{"limit", "max_blocks", "templates"} {
		if v, ok := ref[k]; ok && v != nil {
			entry[k] = v
		}
	}
	if kids, ok := ref["blocks"].([]any); ok && len(kids) > 0 && !ancestors[btype] {
		next := make(map[string]bool, len(ancestors)+1)
		for k := range ancestors {
			next[k] = true
		}
		next[btype] = true
		entry["blocks"] = projectDecls(schemas, kids, next)
	}
	return entry
}

// blockLabel resolves a sub-block's human-facing zh-CN name: the preset cname
// is the display name, the type-slug name is the fallback.
func blockLabel(decl, ref map[string]any) string {
	srcs := []map[string]any{decl, ref}
	for _, src := range srcs {
		if presets, ok := src["presets"].([]any); ok && len(presets) > 0 {
			if p := asMap(presets[0]); p != nil {
				if l := zhText(p["cname"]); l != "" {
					return l
				}
			}
		}
	}
	for _, src := range srcs {
		if l := zhText(src["name"]); l != "" {
			return l
		}
	}
	return ""
}

// projectSettings keeps the semantic subset of a settings schema list, labels
// collapsed to zh-CN (en-US fallback); empty values are dropped.
func projectSettings(settings []any) []map[string]any {
	out := make([]map[string]any, 0, len(settings))
	for _, s := range settings {
		m := asMap(s)
		if m == nil || getString(m, "id") == "" {
			continue
		}
		p := map[string]any{"id": m["id"], "type": m["type"]}
		if l := zhText(m["label"]); l != "" {
			p["label"] = l
		}
		if info := zhText(m["info"]); info != "" {
			p["info"] = info
		}
		if opts, ok := m["options"].([]any); ok && len(opts) > 0 {
			po := make([]map[string]any, 0, len(opts))
			for _, o := range opts {
				om := asMap(o)
				if om == nil {
					continue
				}
				po = append(po, map[string]any{"value": om["value"], "label": zhText(om["label"])})
			}
			p["options"] = po
		}
		for _, k := range []string{"visibleOn", "default", "min", "max", "step", "unit"} {
			if v, ok := m[k]; ok && v != nil && v != "" {
				p[k] = v
			}
		}
		out = append(out, p)
	}
	return out
}

// zhText collapses a bilingual label ({zh-CN, en-US}) or plain string to one
// display string, preferring zh-CN.
func zhText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case map[string]any:
		if s := getString(t, "zh-CN"); s != "" {
			return s
		}
		return getString(t, "en-US")
	default:
		return ""
	}
}

// extractOseid pulls the oseid out of a create-session response, tolerating
// an optional data wrapper.
func extractOseid(resp map[string]any) string {
	if s := getString(resp, "oseid"); s != "" {
		return s
	}
	if d := mapField(resp, "data"); d != nil {
		return getString(d, "oseid")
	}
	return ""
}

// anyToString renders a JSON scalar id (string or number) as a string;
// page_sections ids are integers, fixed card ids are strings.
func anyToString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", t)
	}
}

// doctreeGroupItems returns one doctree group as maps, tolerating the same
// envelope shapes as docIDForLocation.
func doctreeGroupItems(resp map[string]any, group string) []map[string]any {
	return mapSlice(doctreeRoot(resp)[group])
}
