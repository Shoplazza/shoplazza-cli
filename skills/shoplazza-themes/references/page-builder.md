# themes page builder — page-builder cards and custom card templates

A page-builder ("advanced") card is a section row with `kind:"pb"` and a `type` like
`shoplazza://apps/page-builder/blocks/<global|custom>-<n>/<hash>`: `global-` cards come from
public templates, `custom-` cards from the merchant's own custom card templates. The CLI doesn't
read the card's inner layout.

`+edit` can remove, move and hide a pb card like any section (`remove_section` / `move_section`
/ `set_visibility`), but can't change its content or add a new pb card. Don't send
`replace_props` / `update_slot` to a `kind:"pb"` row either: its `settings` hold the card's
content. When a request needs that, say the card's content is edited in the store admin's theme
editor.

## Custom card templates

| Leaf | What it does |
|---|---|
| `pb save-template --data '{"action":"save_as","template_id":"<id>"}'` | Saves a custom card template from an existing one → `.data.id` (always a **new** id). `save_as` = new listed copy · `update` = new listed version, and the source template is **taken down** · `save` = saved but not listed. `title` / `category` / `second_category` / `image` / `origin` default to the source's |
| `pb delete-template --params '{"template_id":"<id>"}'` | Deletes a custom card template. **Needs consent**: `--dry-run` → restate → wait |

Before `save-template` with `action:"update"`, tell the user the original template leaves the list.

`template_id` format isn't confirmed: take the id exactly as the call that listed it returned it;
on "not found", don't retry with a rebuilt id.
