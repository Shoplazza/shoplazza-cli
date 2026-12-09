# themes page builder — page-builder cards and custom card templates

A page-builder ("advanced") card holds a free-form **canvas** — nested layouts, columns and
elements (title, button, image, video, …) — instead of a fixed settings list. On a page it is a
section row with `kind:"pb"` and a `type` like
`shoplazza://apps/page-builder/blocks/<global|custom>-<n>/<hash>`: `global-` cards come from
public templates, `custom-` cards from the merchant's own custom card templates.

`+edit` can remove, move and hide a pb card like any section (`remove_section` / `move_section`
/ `set_visibility`), but can't change its content or add a new pb card. Don't send
`replace_props` / `update_slot` to a `kind:"pb"` row either: its `settings` hold the card's
content. When a request needs that, say the card's content is edited in the store admin's theme
editor.

## Read

| Need | Command |
|---|---|
| Canvas of every pb card on a page | `themes +page -t <id> --template <t> --session <oseid> --include pb` → each `kind:"pb"` row gains `canvas` (text snapshot) or `canvas_error` |
| Canvas of one placed card | `… --section <sid> --include pb` |
| Canvas of a template not on a page | `themes pb summary --data '{"id":"<n>","type":"global"}'` → `.data.text` |
| Name, full `type` and default fields of templates | `themes pb list-blocks --params '{"event_type":"page-builder","source_ids":"global-<n>,custom-<n>"}'` → `.data.blocks.<prefixed id>.{name, type, settings[], source}` |

`pb summary` options: `detail_level` (`minimal` default · `tiered` · `verbose`) and
`detailed_node_ids` (paths to expand, e.g. `["0.1.2"]`).

**Canvas text**: one node per line, indentation = nesting, `#<path> <component> "<name>"` plus
some content, containers shown as `[column]`:

```
#0 layout_001 "Layout_001"
  #0.0 [column] "Inner_container_001"
    #0.0.0 title_001 "Title_001" content="<p>Example title</p>"
    #0.0.1 button_001 "Button_001"
```

### Id formats

| Where | Form |
|---|---|
| `pb list-blocks` `source_ids` | Prefixed: `global-<n>` / `custom-<n>` |
| `pb summary` `id` | Bare `<n>`, with `type` = `global` or `custom` (the prefix word) |
| Section `type` on a page | `…/page-builder/blocks/<prefix>-<n>/<hash>` |
| `pb save-template` / `delete-template` `template_id` | Not confirmed — take the id exactly as the call that listed it returned it; on "not found", don't retry with a rebuilt id |

## Raw leaves

| Leaf | What it does |
|---|---|
| `pb save-template --data '{"action":"save_as","template_id":"<id>"}'` | Saves a custom card template from an existing one → `.data.id` (always a **new** id). `save_as` = new listed copy · `update` = new listed version, and the source template is **taken down** · `save` = saved but not listed. `title` / `category` / `second_category` / `image` / `origin` default to the source's |
| `pb delete-template --params '{"template_id":"<id>"}'` | Deletes a custom card template. **Needs consent**: `--dry-run` → restate → wait |

Before `save-template` with `action:"update"`, tell the user the original template leaves the list.

## Errors & quirks

| Symptom | Meaning → fix |
|---|---|
| `pb summary` → 400 `拉取模版失败（status=400）: invalid template_id` | A prefixed id was sent → strip `global-` / `custom-`, set `type` |
| `pb list-blocks` → `{"blocks":{}}` | A bare id was sent → use `global-<n>` / `custom-<n>` |
| A pb row shows `canvas_error` instead of `canvas` | Its source template can't be loaded; don't guess paths — say the card's canvas can't be read |

## Output

When you read a canvas, describe the card by node (`Title_001` "Example title", `Button_001`).
