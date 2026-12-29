# Plays (volume discounts)

A play is a promotion with its own component on the product detail page. The only play type is
the volume discount (`PT_VOLUME_DISCOUNT`, 数量折扣 / 买得越多省得越多): offers tiered by quantity,
shown as selectable tiers on the product page. Each play owns a **linked discount** that does the
checkout math. The plays commands keep it in step, so never edit or cancel that discount on its
own. `discounts list` and `+search` do not return it.

All plays commands are spec leaves; there are no shortcuts.

| Intent | Command |
|---|---|
| List / filter | `marketing plays list --play-name … --statuses PS_ACTIVE` → `.data.list[]?`, `.data.count` (both are absent when nothing matches) |
| One play, full config | `marketing plays get --play-id <play-id>` |
| Create (enabled on creation) | `marketing plays create --data @play.json` → `.data.id` |
| Change some fields | `marketing plays update --play-id <play-id> --data '{"play":{…},"update_paths":[…]}'` |
| Change the tiers | `marketing plays update` with the body built in [Changing the tiers](#changing-the-tiers) |
| Add, change or turn off its subscription | `marketing plays update` with the body built in [Subscriptions](#subscriptions) |
| Turn on / off (20 ids at most) | `marketing plays batch-enable` / `batch-disable --data '{"ids":["<play-id>"]}'` |
| Delete (20 ids at most; with its linked discount, no undo → `--dry-run` first) | `marketing plays batch-delete --data '{"ids":["<play-id>"]}'` |

The writes return `ok: true` even when a play did not change. Before you report success, check:
- `.data.failed[]` (batch commands): the ids that failed, with a `reason` (e.g. `PLAY_NOT_FOUND`).
- `.data.sync[]`: plays whose linked discount or subscription was not changed right away. `state` is
  `retrying` or `queued` when the change is accepted and finishes in the background: do not send it
  again, check with `plays get` later (until then, a new play is missing from `plays get` and `plays list`). `rejected`
  means it was refused, and `message` says why: nothing changed when the play is also in `failed`,
  otherwise only the subscription was refused and the rest took effect.

## Values `schema` does not show

`schema marketing.plays.create` lists the nested fields without their allowed values:

| Field | Values |
|---|---|
| `basic_info.play_type` | `PT_VOLUME_DISCOUNT` |
| `basic_info.play_name` | 1–50 characters, admin only |
| `eligibility.time.schedule_mode` | `SM_NONE` (no time limit) · `SM_RANGE` (`starts_at` / `ends_at`, unix seconds; `ends_at` `-1` = no end). Dates the user gives are in the store time zone (`shop info get`), the end date through 23:59:59 |
| `eligibility.entitled_product.selection` | `ES_ALL` · `ES_ENTITLED` (only the listed `product_ids` / `variant_ids` / `collection_ids`) · `ES_EXCLUDED` (all except them) |
| `placement.page_ids` | `[1]` (product detail page; the only page a volume discount supports) |
| `layout.template_type` | `TT_VD_DEFAULT` |
| `layout.setting` / `layout.i18n_fields` | JSON **serialized as a string**: the component's texts and style |
| `rule.typed_rules[]` | exactly one `RT_LINKED_DISCOUNT` (the linked discount) and one `RT_VD_QUOTE` (the tier prices shown on the page), plus one `RT_LINKED_SUBSCRIPTION_PLAN` when buyers can subscribe; each `rule_value` is a JSON object **serialized as a string** |
| `basic_info.status` (read-only) | `PS_NOT_STARTED` · `PS_ACTIVE` · `PS_INACTIVE` (disabled or ended) |

The schedule and products inside `RT_LINKED_DISCOUNT` must equal `eligibility.time` and
`eligibility.entitled_product`:
- For `SM_NONE`, `discount_info.starts_at` is the current time and `ends_at` is `-1`.
- `selection` is spelled `EPS_ALL` / `EPS_ENTITLED` / `EPS_EXCLUDE` there.
- On create, `entitled_customer` is `{"enable_all_customers": true}`.

Its `discount_rule` also holds the usage limits (`limit_max_discount` in total, `limit_user_discount`
per customer; `-1` = no limit) and what it combines with (`discount_combines`: `DC_PRODUCT`,
`DC_ORDER`, `DC_SHIPPING`).

## The tiers

The tiers are stored in three places that must match: `calculate_schema` in `RT_LINKED_DISCOUNT`
(what checkout charges), `layers` in `RT_VD_QUOTE` (the prices on the page) and `layers` in
`layout.setting` (the texts). The API does not check this. When they differ, the page shows one price
and checkout charges another. So do not edit them by hand: list the tiers as below, and let
`tiers.jq` write all three.

```json
[{"qty": 1},
 {"qty": 2, "percent": 10, "upsell": {"product_ids": ["<product-id>"], "qty": 1, "percent": 50}},
 {"qty": 3, "amount": 5, "gift": {"product_ids": ["<product-id>"], "qty": 1}},
 {"qty": 4, "price": 40, "free_shipping": true}]
```

| Key | Meaning |
|---|---|
| `qty` | Units of one product needed for the tier. Its variants count together, different products do not. 1–10 tiers, each `qty` once |
| `percent` | % off, a whole number (9折 → `10`) |
| `amount` | Amount off **each** unit |
| `price` | Price of the whole `qty` (3 for $50 → `"qty": 3, "price": 50`). Units above `qty` pay the same average. The amount is the same for every product and variant in the play, so check it against each one's price, also when you add products or copy the play |
| none of the three | No discount on the product (a "buy 1" tier, or a tier with only an add-on) |
| `gift` | Free items: `product_ids` or `variant_ids` (10 products at most) and `qty`, the most that are free |
| `upsell` | Another product at a lower price: one product, `qty`, and `percent`, `amount` or `price` (each unit) |
| `free_shipping` | `true`, or a number: the most that is taken off the shipping fee |

Only the highest tier reached applies, to all units of that product. An add-on does not carry over to
the next tier: repeat it on every tier that has it. Ask the user when their request leaves this open.

A `gift` or `upsell` product that the play itself covers counts towards the tiers. On that product's
page, buy 2 plus 1 add-on is priced as 3 units, and the play does not show at all when that tier saves
nothing on it. Before you create a play like this, or add such a product to one, tell the user and
suggest leaving that product out of the play.

Save this as `tiers.jq`:

```jq
def obj: if type == "string" then fromjson else . end;
def only($allowed): (keys_unsorted - $allowed) as $k | if $k == [] then . else error("unknown keys: \($k)") end;
def offer($price):   # [obtain_type, obtain_value, reward]
  if (.percent // 0) > 0 then ["OM_PERCENT", "\(.percent)", {type: "percent_off", percent}]
  elif .amount then ["OM_PER_ITEM_AMOUNT_OFF", "\(.amount)", {type: "amount_off", amount, basis: "per_item"}]
  elif .price then [$price[0], "\(.price)", $price[1]]
  else ["OM_NO_DISCOUNT", "", {type: "none"}] end;
def tier_offer: offer(["OM_BUNDLE_PRICE", {type: "volume_price", price, quantity: .qty}]);
def upsell_offer: offer(["OM_PER_ITEM_FIXED_PRICE", {type: "fixed_price", price, basis: "per_item"}])
  | if .[2].type == "percent_off" then .[2].basis = "per_item" else . end;
def picked: {scope: "specific_items", item_set: [
  (if .variant_ids then {by: "sku", ids: .variant_ids} else {by: "spu", ids: .product_ids} end) + {quantity: .qty, sort: "price_desc"}]};
def group($t; f): {mode: "highest", partition: {by: "spu"}, tiers: [$t[]
  | {interval: {type: "item_index", min: .qty, sort: "price_desc"}} + (f // {application: {scope: "all"}, reward: null})]};
def addons: [
    (select(.gift) | .gift | {play_kind: "PK_GIFT", obtain_qty: "\(.qty)"} + {product_ids, variant_ids}),
    (select(.upsell) | .upsell | upsell_offer as $o
      | {play_kind: "PK_UPSELL", obtain_qty: "\(.qty)", obtain_type: $o[0], obtain_value: $o[1]} + {product_ids, variant_ids}),
    (select(.free_shipping) | {play_kind: "PK_FREE_SHIPPING", max_discount:
      (if .free_shipping == true then {enabled: false} else {enabled: true, amount: "\(.free_shipping)"} end)})]
  | to_entries | map({seq: (.key + 1)} + .value | del(.. | nulls));
def is_subscription: any(.tiers[]; .application.target == "price_adjustment");
def for_subscription: (if any(.tiers[]; .application.scope == "specific_items") then . else .renewal = true end)
  | .tiers[] |= ((if .reward.type == "volume_price" then .reward.price_base = "base" else . end)
    | .application.item_set[]? |= {match: {all: [{by, ids}, {not: {by: "purchase", ids: ["subscription"]}}]}} + del(.by, .ids));
def title: if tier_offer[0] == "OM_NO_DISCOUNT" then "Buy {min_qty}" else "Buy {min_qty} save {total_discounted_percentage}" end;
def addon_text: {PK_GIFT: {title: "Free gift", gift: {}}, PK_UPSELL: {title: "Add-on deal", upsell: {default_selected: false}},
  PK_FREE_SHIPPING: {title: "Free shipping", free_shipping: {}}}[.play_kind] + {seq, play_kind, show_only_when_layer_selected: false};

($tiers | map(only(["qty", "percent", "amount", "price", "gift", "upsell", "free_shipping"])
    | (.gift // {} | only(["qty", "product_ids", "variant_ids"])) as $_
    | (.upsell // {} | only(["qty", "product_ids", "variant_ids", "percent", "amount", "price"])) as $_ | .) | sort_by(.qty)) as $t
| .layout.setting |= obj | .layout.i18n_fields |= obj | .rule.typed_rules[].rule_value |= obj
| (.eligibility.time | if .schedule_mode == "SM_RANGE" then {starts_at, ends_at} else {} end) as $time
| (.rule.typed_rules[] | select(.rule_type == "RT_LINKED_DISCOUNT").rule_value.discount_info) += $time
| if any(.rule.typed_rules[].rule_value.activity_rule.layers[]?.plays // [] | map(.play_kind); length != (unique | length))
  then error("a tier has two add-ons of one kind: change it in the admin") else . end
| .layout.setting.activity_rule.layers as $old
| ([.rule.typed_rules[].rule_value.activity_rule.layers[]? | {(.condition_value): .seq}] | add // {}) as $seq
| [.rule.typed_rules[] | select(.rule_type == "RT_LINKED_DISCOUNT").rule_value.discount_rule.calculate_schema.tier_groups[]? | select(is_subscription)] as $sub
| (.rule.typed_rules[] | select(.rule_type == "RT_LINKED_DISCOUNT").rule_value.discount_rule.calculate_schema) = {tier_groups: ([
    group($t; {application: {scope: "all"}, reward: tier_offer[2]}),
    (select(any($t[]; .free_shipping)) | group($t; select(.free_shipping) | {application: {scope: "shipping"}, reward:
      (if .free_shipping == true then {type: "percent_off", percent: 100} else {type: "amount_off", amount: .free_shipping} end)})),
    (select(any($t[]; .gift)) | group($t; select(.gift) | {application: (.gift | picked), reward: {type: "free_gift"}})),
    (select(any($t[]; .upsell)) | group($t; select(.upsell) | {application: (.upsell | picked), reward: (.upsell | upsell_offer[2])}))]
    | if $sub == [] then . else map(for_subscription) + $sub end)}
| (.rule.typed_rules[] | select(.rule_type == "RT_VD_QUOTE").rule_value.activity_rule.layers) = [$t | to_entries[]
    | .key as $k | .value | tier_offer as $o
    | {seq: ($k + 1), condition_value: "\(.qty)", obtain_type: $o[0], obtain_value: $o[1], plays: addons}]
| .layout.setting.activity_rule.layers = ([$t | to_entries[] | .key as $k | .value as $v
    | (first($old[] | select(.seq == $seq["\($v.qty)"])) // ($old[0] | .default_selected = false | .badge = {enabled: false} | .texts.title = "")) | .seq = $k + 1
    | if .texts.title | . == "" or . == "Buy {min_qty}" or . == "Buy {min_qty} save {total_discounted_percentage}"
      then .texts.title = ($v | title) else . end
    | (.plays // []) as $was | .plays = [$v | addons[] | . as $a
        | (first($was[] | select(.play_kind == $a.play_kind)) // ($a | addon_text)) + {seq}]]
    | if any(.[]; .default_selected) then . else .[0].default_selected = true end)
| .layout.i18n_fields = ((.layout.i18n_fields | map(select([scan("layers\\.([0-9]+)")[0] | tonumber] | all(. <= ($t | length))))) as $keep
    | $keep + ([.layout.setting.activity_rule.layers[] | .seq as $s | "activity_rule.layers.\($s).texts.title",
        "activity_rule.layers.\($s).plays.\(.plays[].seq).title"] - $keep))
| .layout.setting |= tojson | .layout.i18n_fields |= tojson | .rule.typed_rules[].rule_value |= tojson
```

## Creating

A second play for the same product is accepted without an error. First look for an active or scheduled
one (`plays list --statuses PS_ACTIVE,PS_NOT_STARTED`, then `plays get` for its products), and ask the
user if the product already has one.

The template below is a complete volume discount on one product with no end date, except for the
tiers. `tiers.jq` fills them in and serializes the fields that are strings holding JSON.

- Replace `<product-id>` and `<now, unix seconds>`.
- Set the names: `play_name`, plus `discount_name` and `display_name` (20 characters max).

```bash
jq --argjson tiers '[{"qty":1,"percent":10},{"qty":2,"percent":20}]' -f tiers.jq play.src.json > play.json
marketing plays create --data @play.json --dry-run     # real run once the user agrees
```

If buyers should also be able to subscribe, run `subscription.jq` on `play.json` before the
`create`; see [Subscriptions](#subscriptions).

After creating, ask the user to check the product page. The tiers show only when the theme's product
page has the volume discount component; the discount applies at checkout either way.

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
      "activity_rule": {"layers": [{"seq": 1, "texts": {"title": "", "label": "", "subtitle": ""}, "text_order": ["LTF_TITLE", "LTF_LABEL", "LTF_SUBTITLE"], "icon": {"type": "LIT_DEFAULT", "size": 20}, "badge": {"enabled": false}, "plays": [], "default_selected": true}]},
      "general_setting": {"price": {"price_order": ["total_price", "unit_price"], "total_price": {"enabled": true, "show_compare_at": true, "show_discounted": true}, "unit_price": {"enabled": false, "unit_label": "", "show_compare_at": true, "show_discounted": true}}, "variant_selector": {"disable_single_qty_selector": false, "image": {"enabled": false, "size": 80, "radius": 8}, "price": {"show_compare_at": false, "show_discounted": false}}, "countdown": {"enabled": false, "text": "Hurry up! Offer expire in {countdown_time}", "format": "DD:HH:mm:ss"}},
      "style_setting": {"follow_theme": true, "layout": {"spacing_scale_pct": 100, "radius_scale_pct": 100}, "typography": {"font_size_scale_pct": 100}, "custom_elements": {"color_scheme": "theme", "colors_enabled": false, "text_enabled": false}},
      "sticky_bar_setting": {"enabled": true, "title": "{product_title}", "label": "save {total_discounted_percentage}", "show_layer_selector": true, "image": {"size": 40, "radius": 8}, "price": {"show_compare_at": true, "show_discounted": true}}
    },
    "i18n_fields": ["basic_info.section_title", "sticky_bar_setting.title", "sticky_bar_setting.label"]
  },
  "rule": {"typed_rules": [
    {"rule_type": "RT_LINKED_DISCOUNT", "rule_value": {
      "discount_info": {"discount_name": "Buy more save more", "display_name": "Buy more save more", "discount_type": "DT_RULE_SCHEMA", "discount_method": "DM_AUTOMATIC", "starts_at": "<now, unix seconds>", "ends_at": -1},
      "entitled_customer": {"enable_all_customers": true},
      "entitled_product": {"selection": "EPS_ENTITLED", "product_ids": ["<product-id>"]},
      "discount_rule": {
        "limit_max_discount": -1, "limit_user_discount": -1,
        "discount_combines": ["DC_PRODUCT", "DC_SHIPPING"], "combine_mode": "CM_BEST_PRICE"
      }
    }},
    {"rule_type": "RT_VD_QUOTE", "rule_value": {
      "general_setting": {"price": {"compare_at": {"source": "CAS_PRICE"}}}
    }}
  ]}
}
```

To copy a play the store already has, start from its `get`. It returns this body, already serialized,
plus read-only fields. `create` ignores those and the linked discount's `id`, and creates a new linked
discount. It rejects the option ids of a subscription (`INVALID_OPTION_ID`), so remove them:

```bash
marketing plays get --play-id <play-id> --jq '.data' \
  | jq '(.rule.typed_rules[] | select(.rule_type == "RT_LINKED_SUBSCRIPTION_PLAN").rule_value) |= (fromjson | del(.options[].selling_plan_option_id) | tojson)' > play.json
```

Change the names, schedule and products, in `eligibility` and inside `RT_LINKED_DISCOUNT`, before
sending it. Always set the schedule in both: the linked discount's may differ from the play's. With a
subscription, buyers also see a name in the last of the `tier_groups`: its `display_name`.

## Updating

`update` changes only the paths listed in `update_paths`. The fields are given under `play`,
without `basic_info.id`:

```bash
marketing plays update --play-id <play-id> \
  --data '{"play":{"basic_info":{"play_name":"Summer bulk deal"}},"update_paths":["basic_info.play_name"]}'
```

- `eligibility.time`, `eligibility.entitled_product`, `placement` and `layout` are replaced as a
  whole. Before you add products, check for other active plays that have them, as in
  [Creating](#creating). The linked discount follows the new products, and the new schedule when it is `SM_RANGE`.
- `rule.typed_rules` is merged by `rule_type`. Only the rules you pass change, and each `rule_value`
  is applied as a JSON Merge Patch. Arrays such as `layers` are replaced whole.
- **From `SM_RANGE` to `SM_NONE`, the linked discount keeps its old start and end time**: the play is
  `PS_ACTIVE`, but outside those times the page shows no tiers and there is no discount. Reset them in
  the same update:

  ```bash
  marketing plays update --play-id <play-id> \
    --data '{"play":{"eligibility":{"time":{"schedule_mode":"SM_NONE"}},"rule":{"typed_rules":[{"rule_type":"RT_LINKED_DISCOUNT","rule_value":"{\"discount_info\":{\"starts_at\":<now, unix seconds>,\"ends_at\":-1}}"}]}},"update_paths":["eligibility.time","rule.typed_rules"]}'
  ```
- These cannot be changed: the play type and the eligible customers. A subscription rule can be added
  but not removed. `enabled` changes only through `batch-enable` / `batch-disable`: a disabled play
  stays disabled when you update it.

### Changing the tiers

`tiers.jq` replaces the full list, add-ons included. First read the current tiers, and pass the ones
that stay together with the changes:

```bash
marketing plays get --play-id <play-id> --jq '.data' > play.json
jq '.rule.typed_rules[] | select(.rule_type == "RT_VD_QUOTE") | .rule_value | fromjson | .activity_rule.layers' play.json
jq --argjson tiers '[{"qty":1,"percent":10},{"qty":2,"percent":20},{"qty":3,"percent":30}]' -f tiers.jq play.json \
  | jq '{play: {rule, layout: (.layout | {setting, i18n_fields})}, update_paths: ["rule.typed_rules", "layout.setting", "layout.i18n_fields"]}' > update.json
marketing plays update --play-id <play-id> --data @update.json --dry-run     # real run once the user agrees
```

Existing tiers keep their texts and style. A text without placeholders such as `{min_qty}` or
`{total_discounted_percentage}` does not follow the new tiers, so ask the user for new wording.

## Subscriptions

A play can let buyers subscribe to its products at a chosen frequency. The subscription discount is
taken off the unit price first, then the tier offer; on a tier with a `price`, it comes off that price.
Renewal orders keep both discounts and free shipping, but not gifts and upsells. The play owns this subscription plan: change it here, not with `marketing selling-plans`. It is
deleted together with the play.

Tell the user, when it applies:
- Buyers see the subscription only when the store has a payment method that supports subscriptions. The
  CLI cannot check this.
- A product that is already in a selling plan (`marketing selling-plans get-by-products`) is accepted
  without an error, but while the play is active its page offers only the play's subscription.
- Buyers who already subscribed keep renewing at the frequency and the discounts they bought with, also
  after you change the subscription, turn it off or delete the play.

List the frequencies, 1–20, each one once:

```json
[{"interval": "month", "interval_count": 1, "percent": 10, "default": true},
 {"interval": "week", "interval_count": 2, "percent": 5}]
```

| Key | Meaning |
|---|---|
| `interval`, `interval_count` | `day`, `week`, `month` or `year`, and `1`–`999`: `"week"` with `2` = every 2 weeks |
| `percent` or `amount` | Subscription discount: % off, or an amount off each unit. Use the same one for all frequencies; leave it out for no discount |
| `default` | `true` on the frequency selected first; without it, the first in the list |

The subscription is stored in four places that must match: the plan rule (the frequencies buyers see),
the linked discount (what subscribers pay), the switch in `RT_VD_QUOTE` and the texts in
`layout.setting`. The API does not check the linked discount: when it is not filled in, the page shows a
subscription discount that checkout does not give. So let `subscription.jq` write all four, and run it
after `tiers.jq`. Save this as `subscription.jq`:

```jq
def obj: if type == "string" then fromjson else . end;
def only($allowed): (keys_unsorted - $allowed) as $k | if $k == [] then . else error("unknown keys: \($k)") end;
def freq: "\(.interval):\(.interval_count)";
def is_subscription: any(.tiers[]; .application.target == "price_adjustment");
def for_subscription: (if any(.tiers[]; .application.scope == "specific_items") then . else .renewal = true end)
  | .tiers[] |= ((if .reward.type == "volume_price" then .reward.price_base = "base" else . end)
    | .application.item_set[]? |= {match: {all: [{by, ids}, {not: {by: "purchase", ids: ["subscription"]}}]}} + del(.by, .ids));
def for_one_time: del(.renewal) | .tiers[] |= (del(.reward.price_base)
  | .application.item_set[]? |= (if .match.all[0].by then .match.all[0] + del(.match) else . end));
def subscription_tier: {
  interval: {type: "item_set", item_set: [{quantity: 1, match: {all: [{by: "purchase", ids: ["subscription:\(freq)"]},
    {not: {by: "properties", properties: [{key: "_subscription_source", value: "app"}]}}]}}]},
  application: {scope: "all", target: "price_adjustment"},
  reward: (if .percent then {type: "percent_off", percent, basis: "per_item"}
    elif .amount then {type: "amount_off", amount, basis: "per_item"} else {type: "none"} end)};
def option_text($off): "Delivered every {delivery_frequency} {delivery_interval}" + (if $off then ", {discount_value} off" else "" end);
($options | map(only(["interval", "interval_count", "percent", "amount", "default"]))) as $o
| if any($o[]; .percent) and any($o[]; .amount) then error("use percent or amount, not both") else . end
| if ([$o[] | select(.default)] | length) > 1 then error("more than one default") else . end
| if ($o | map(freq) | length != (unique | length)) then error("a frequency is listed twice") else . end
| ($o | length > 0) as $on
| any($o[]; .percent // .amount) as $off
| (if any($o[]; .amount) then "fixed_amount" else "percentage" end) as $type
| .layout.setting |= obj | .layout.i18n_fields |= obj | .rule.typed_rules[].rule_value |= obj
| (.eligibility.time | if .schedule_mode == "SM_RANGE" then {starts_at, ends_at} else {} end) as $time
| (.rule.typed_rules[] | select(.rule_type == "RT_LINKED_DISCOUNT").rule_value.discount_info) += $time
| (first(.rule.typed_rules[] | select(.rule_type == "RT_LINKED_SUBSCRIPTION_PLAN").rule_value) // null) as $old
| if $on or $old then . else error("this play has no subscription") end
| (.rule.typed_rules[] | select(.rule_type == "RT_LINKED_DISCOUNT").rule_value) |= (
    .entitled_purchase.purchase_types = ["PUR_ONE_TIME"] + (if $on then ["PUR_SUBSCRIPTION"] else [] end)
    | (first(.discount_rule.calculate_schema.tier_groups[] | select(is_subscription).display_name) // "\(.discount_info.display_name) Subscription") as $name
    | .discount_rule.calculate_schema.tier_groups |= (map(select(is_subscription | not) | for_one_time | if $on then for_subscription else . end)
        + (if $on then [{display_name: $name, mode: "best_match", renewal: true, tiers: ($o | map(subscription_tier))}] else [] end)))
| (.rule.typed_rules[] | select(.rule_type == "RT_VD_QUOTE").rule_value.subscription.enabled) = $on
| .rule.typed_rules |= map(select(.rule_type != "RT_LINKED_SUBSCRIPTION_PLAN")) + [{rule_type: "RT_LINKED_SUBSCRIPTION_PLAN", rule_value:
    (if $on then {subscription_enabled: true, discount_enabled: $off, options: [$o | to_entries[] | .key as $k | .value
        | {interval, interval_count, is_default: (if any($o[]; .default) then .default == true else $k == 0 end)}
          + (if $off then {discount_type: $type, discount_value: "\(.percent // .amount // 0)"} else {} end)
          + (freq as $f | first($old.options[]? | select(freq == $f) | {selling_plan_option_id}) // {})]}
     else $old | .subscription_enabled = false end)}]
| .layout.setting.subscription_bar |= ({section_title: "", title: "Subscribe & Save", subtitle: "", label: "",
    option_text: option_text($off), default_selected: true, price: {show_subscription_price: false, show_compare_at: false}} * (. // {})
    | if $on and .option_text == option_text($off | not) then .option_text = option_text($off) else . end)
| .layout.i18n_fields = ((.layout.setting.subscription_bar as $bar | ["section_title", "title", "subtitle", "label", "option_text"]
    | map(select($bar[.] | . != null and . != "") | "subscription_bar.\(.)")) as $new | .layout.i18n_fields + ($new - .layout.i18n_fields))
| .layout.setting |= tojson | .layout.i18n_fields |= tojson | .rule.typed_rules[].rule_value |= tojson
```

For a new play, run it on the `play.json` from [Creating](#creating). For an existing one, read the
current frequencies first and pass the full list: one you leave out is deleted. An empty list turns the
subscription off and keeps its settings.

```bash
marketing plays get --play-id <play-id> --jq '.data' > play.json
jq '.rule.typed_rules[] | select(.rule_type == "RT_LINKED_SUBSCRIPTION_PLAN") | .rule_value | fromjson' play.json
jq --argjson options '[{"interval":"month","interval_count":1,"percent":10}]' -f subscription.jq play.json \
  | jq '{play: {rule, layout: (.layout | {setting, i18n_fields})}, update_paths: ["rule.typed_rules", "layout.setting", "layout.i18n_fields"]}' > update.json
marketing plays update --play-id <play-id> --data @update.json --dry-run     # real run once the user agrees
```

The product page selects the subscription first. If the user wants the one-time purchase first, run
this on `play.json` before `subscription.jq`:
`jq '.layout.setting |= (fromjson | .subscription_bar.default_selected = false | tojson)'`.
