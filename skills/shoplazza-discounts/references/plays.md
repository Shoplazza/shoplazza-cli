# Plays (volume discounts)

A play is a promotion with its own component on the product detail page. The only play type is
the volume discount (`PT_VOLUME_DISCOUNT`, 数量折扣 / 买得越多省得越多): tiered % off by quantity,
shown as selectable tiers on the product page. Each play owns a **linked discount** that does the
checkout math. `create`, `update` and `batch-delete` keep it in step, so never edit or cancel
that discount on its own.

All plays commands are spec leaves; there are no shortcuts.

| Intent | Command |
|---|---|
| List / filter | `discounts plays list --params '{"play_name":"…","statuses":["PS_ACTIVE"]}'` → `.data.list[]`, `.data.count` |
| One play, full config | `discounts plays get --params '{"id":"<play-id>"}'` |
| Create (enabled on creation) | `discounts plays create --data @play.json` → `.data.id` |
| Change some fields | `discounts plays update --params '{"id":"<play-id>"}' --data '{"play":{…},"update_paths":[…]}'` |
| Turn on / off | `discounts plays batch-enable` / `batch-disable --data '{"ids":["<play-id>"]}'` |
| Delete (with its linked discount, no undo) | `discounts plays batch-delete --data '{"ids":["<play-id>"]}'` |

The batch commands return `ok: true` even when some ids fail. Each failed id is listed in
`.data.failed[]` with a `reason` (e.g. `PLAY_NOT_FOUND`), so check `.data.failed` before you report
success.

## Values `schema` does not show

`schema discounts.plays.create` lists the nested fields without their allowed values:

| Field | Values |
|---|---|
| `basic_info.play_type` | `PT_VOLUME_DISCOUNT` |
| `basic_info.play_name` | 1–50 characters, admin only |
| `eligibility.time.schedule_mode` | `SM_NONE` (no time limit) · `SM_RANGE` (`starts_at` / `ends_at`, unix seconds; `ends_at` `-1` = no end) |
| `eligibility.entitled_product.selection` | `ES_ALL` · `ES_ENTITLED` (only the listed `product_ids` / `variant_ids` / `collection_ids`) · `ES_EXCLUDED` (all except them) |
| `placement.page_ids` | `[1]` (product detail page; the only page a volume discount supports) |
| `layout.template_type` | `TT_VD_DEFAULT` |
| `layout.setting` / `layout.i18n_fields` | JSON **serialized as a string**: the component's texts and style |
| `rule.typed_rules[]` | exactly one `RT_LINKED_DISCOUNT` (the linked discount) and one `RT_VD_QUOTE` (the tier prices shown on the page); each `rule_value` is a JSON object **serialized as a string** |
| `basic_info.status` (read-only) | `PS_NOT_STARTED` · `PS_ACTIVE` · `PS_INACTIVE` (disabled or ended) |

The tiers in the two rules must match one by one: tier quantity and % off in `RT_VD_QUOTE`'s
`activity_rule.layers[]` and in `RT_LINKED_DISCOUNT`'s `discount_rule.calculate_schema`. The API does
not check this. When they differ, the product page shows one price and checkout charges another.
The schedule and products inside `RT_LINKED_DISCOUNT` must also equal `eligibility.time` and
`eligibility.entitled_product`:
- For `SM_NONE`, `discount_info.starts_at` is the current time and `ends_at` is `-1`.
- `selection` is spelled `EPS_ALL` / `EPS_ENTITLED` / `EPS_EXCLUDE` there.
- On create, `entitled_customer` is `{"enable_all_customers": true}`.

## Creating

`layout.setting`, `layout.i18n_fields` and each `rule_value` are strings that hold JSON. They are
easiest to write as plain JSON and serialize just before sending.
The template below is a complete volume discount: buy 1 get 10% off, buy 2 get 20% off, no end
date, on one product.

- Replace `<product-id>` and `<now, unix seconds>`.
- Set the names: `play_name`, plus `discount_name` and `display_name` (20 characters max).
- For other tiers, change every tier in step: the `tiers` and the two `layers` lists, and the
  `activity_rule.layers.N.texts.title` entries of `i18n_fields`.

```bash
jq '.layout.setting |= tojson | .layout.i18n_fields |= tojson | .rule.typed_rules[].rule_value |= tojson' \
  play.src.json > play.json
discounts plays create --data @play.json --dry-run     # real run once the user agrees
```

`play.src.json`:

```json
{
  "basic_info": {"play_type": "PT_VOLUME_DISCOUNT", "play_name": "Buy more save more"},
  "eligibility": {
    "time": {"schedule_mode": "SM_NONE"},
    "entitled_product": {"selection": "ES_ENTITLED", "product_ids": ["<product-id>"]}
  },
  "placement": {"page_ids": [1]},
  "layout": {
    "template_type": "TT_VD_DEFAULT",
    "setting": {
      "basic_info": {"section_title": "Buy more save more"},
      "activity_rule": {"layers": [{"seq": 1, "texts": {"title": "Buy {min_qty} save {total_discounted_percentage}", "label": "", "subtitle": ""}, "text_order": ["LTF_TITLE", "LTF_LABEL", "LTF_SUBTITLE"], "icon": {"type": "LIT_DEFAULT", "size": 20}, "badge": {"enabled": false}, "plays": [], "default_selected": true}, {"seq": 2, "texts": {"title": "Buy {min_qty} save {total_discounted_percentage}", "label": "", "subtitle": ""}, "text_order": ["LTF_TITLE", "LTF_LABEL", "LTF_SUBTITLE"], "icon": {"type": "LIT_DEFAULT", "size": 20}, "badge": {"enabled": false}, "plays": [], "default_selected": false}]},
      "general_setting": {"price": {"price_order": ["total_price", "unit_price"], "total_price": {"enabled": true, "show_compare_at": true, "show_discounted": true}, "unit_price": {"enabled": false, "unit_label": "", "show_compare_at": true, "show_discounted": true}}, "variant_selector": {"disable_single_qty_selector": false, "image": {"enabled": false, "size": 80, "radius": 8}, "price": {"show_compare_at": false, "show_discounted": false}}, "countdown": {"enabled": false, "text": "Hurry up! Offer expire in {countdown_time}", "format": "DD:HH:mm:ss"}},
      "style_setting": {"follow_theme": true, "layout": {"spacing_scale_pct": 100, "radius_scale_pct": 100}, "typography": {"font_size_scale_pct": 100}, "custom_elements": {"color_scheme": "theme", "colors_enabled": false, "text_enabled": false}},
      "sticky_bar_setting": {"enabled": true, "title": "{product_title}", "label": "save {total_discounted_percentage}", "show_layer_selector": true, "image": {"size": 40, "radius": 8}, "price": {"show_compare_at": true, "show_discounted": true}}
    },
    "i18n_fields": ["basic_info.section_title", "activity_rule.layers.1.texts.title", "activity_rule.layers.2.texts.title", "sticky_bar_setting.title", "sticky_bar_setting.label"]
  },
  "rule": {"typed_rules": [
    {"rule_type": "RT_LINKED_DISCOUNT", "rule_value": {
      "discount_info": {"discount_name": "Buy more save more", "display_name": "Buy more save more", "discount_type": "DT_RULE_SCHEMA", "discount_method": "DM_AUTOMATIC", "starts_at": "<now, unix seconds>", "ends_at": -1},
      "entitled_customer": {"enable_all_customers": true},
      "entitled_product": {"selection": "EPS_ENTITLED", "product_ids": ["<product-id>"]},
      "discount_rule": {
        "limit_max_discount": -1, "limit_user_discount": -1,
        "discount_combines": ["DC_PRODUCT", "DC_SHIPPING"], "combine_mode": "CM_BEST_PRICE",
        "calculate_schema": {"tier_groups": [{"mode": "highest", "partition": {"by": "spu"}, "tiers": [
          {"interval": {"type": "item_index", "min": 1, "sort": "price_desc"}, "reward": {"type": "percent_off", "percent": 10}, "application": {"scope": "all"}},
          {"interval": {"type": "item_index", "min": 2, "sort": "price_desc"}, "reward": {"type": "percent_off", "percent": 20}, "application": {"scope": "all"}}
        ]}]}
      }
    }},
    {"rule_type": "RT_VD_QUOTE", "rule_value": {
      "activity_rule": {"layers": [
        {"seq": 1, "condition_value": "1", "obtain_type": "OM_PERCENT", "obtain_value": "10"},
        {"seq": 2, "condition_value": "2", "obtain_type": "OM_PERCENT", "obtain_value": "20"}
      ]},
      "general_setting": {"price": {"compare_at": {"source": "CAS_PRICE"}}}
    }}
  ]}
}
```

To copy a play the store already has, use `discounts plays get --params '{"id":"<play-id>"}' --jq '.data'`.
It returns this body, already serialized, plus read-only fields. `create` accepts it as is: it
ignores the read-only fields and the linked discount's `id`, and creates a new linked discount.
Change the names, schedule and products, in `eligibility` and inside `RT_LINKED_DISCOUNT`, before
sending it.

## Updating

`update` changes only the paths listed in `update_paths`. The fields are given under `play`,
without `basic_info.id`:

```bash
discounts plays update --params '{"id":"<play-id>"}' \
  --data '{"play":{"basic_info":{"play_name":"Summer bulk deal"}},"update_paths":["basic_info.play_name"]}'
```

- `eligibility.time`, `eligibility.entitled_product`, `placement` and `layout` are replaced as a
  whole. The linked discount follows the new products, and also the new schedule when it is
  `SM_RANGE`.
- `rule.typed_rules` is merged by `rule_type`. Only the rules you pass change, and each `rule_value`
  is applied as a JSON Merge Patch. Arrays such as `layers` are replaced whole.
- These cannot be changed: the play type, the set of rule types and the eligible customers.
  `enabled` changes only through `batch-enable` / `batch-disable`.
