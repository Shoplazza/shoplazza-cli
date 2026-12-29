---
name: shoplazza-discounts
description: Use when the user wants to manage discount activities on a shoplazza store through the CLI — promotional campaigns, coupon codes, flash sales, buy-X-get-Y offers, rebates / tiered satisfy-N-get-M discounts, free-shipping codes, M-for-N (Nth-item-off) discounts, or discount stacking / combination rules, volume-discount plays shown on the product page (数量折扣 / 买得越多省得越多 / volume discount), or selling plans that let buyers subscribe to products (订阅计划 / 周期购 / 订阅购买 / subscribe and save). Triggers include 满减 / 折扣码 / 优惠码 / 闪购 / 满X减Y. NOT an app charging the merchant a subscription fee (→ shoplazza-billing). NOT gift cards (redeemable store credit → shoplazza-products `gift-cards`). NOT showing a sale inside a theme card / 首页促销卡片 (→ shoplazza-themes).
---

# shoplazza CLI — discounts module

**CRITICAL — before anything else, use Read on `../shoplazza-common/SKILL.md`.**
It owns every cross-cutting mechanic: the three access tiers, the output envelope (`.data`),
`--dry-run`, `--jq` (incl. "don't pass `-r`"), `--fields`, `schema`, `api rest`, auth / profiles,
and the safety protocol. This file covers only the discounts domain and never repeats them.

## Overview

The `discounts` module manages discount activities (automatic ones, and code-based ones). All
three access tiers apply (tier-selection rule is in shoplazza-common — prefer `+shortcut`).

There is **no `+update`, `+cancel`, or `+restart` shortcut** — those lifecycle ops are spec leaves.

The `marketing` module holds the other two promotion types. It has spec leaves only:
- `marketing plays`: volume discounts with their own product-page component. `discounts list` and
  `+search` do not return them, so when the user asks which promotions are running, also run
  `marketing plays list --statuses PS_ACTIVE`. Read `references/plays.md` before any write.
- `marketing selling-plans`: subscription purchase options. A volume discount that buyers can also
  subscribe to is one play, not a play plus a selling plan. Read `references/selling-plans.md`
  before any write, deletes included: it says what happens to current subscribers.

## Command map

Intent → command. The authoritative flags/params live in `shoplazza discounts <cmd> --help`
and `shoplazza schema discounts.<cmd>` (`marketing …` for plays and selling plans), not this table.

| User intent | Command |
|-------------|---------|
| % off (with coupon code) | `discounts +percent-code --target order\|product --percent-off <1-99>` |
| Fixed amount off (with coupon code) | `discounts +amount-code --target order\|product --off <amt>` |
| Free shipping coupon | `discounts +free-shipping-code` |
| Buy X get Y (with coupon code) | `discounts +bxgy-code` (buy-side scope + get-side scope) |
| Flash sale (auto-applied, no code) | `discounts +flashsale --value ...` |
| Buy N, Nth-item % off (auto, no code) | `discounts +mn-discount --tiers "n:%,..."` |
| Spend / buy-N threshold → auto discount | `discounts +rebate --target order\|product --tiers "th:disc,..."` |
| Search / filter discounts | `discounts +search --query ... --progress ongoing` |
| Get one discount by ID | `discounts get --discount-id <id>` |
| Get one discount by code | `discounts get-by-code --discount-code <CODE>` |
| Cancel discount(s) | `discounts cancel --data '{"ids":["<id>",...]}'` |
| Restart a paused discount | `discounts restart --data '{"id":"<id>"}'` |
| Delete one finished discount | `discounts delete --discount-id <id>` |
| Delete many finished discounts | `discounts batch-delete --data '{"ids":[...]}'` |
| Update an automatic discount | `discounts update-automatic --discount-id <id> --data '<body>'` |
| Update a non-automatic (code) discount | `discounts update-non-automatic --discount-id <id> --data '<body>'` |
| Change which discount types existing discounts stack with | `discounts combine --data '{"ids":["<id>"],"discount_combines":["order","product"]}'` |
| Volume discount (数量折扣, tiers shown on the product page) | `marketing plays create` / `list` / `get` / `update` / `batch-enable` / `batch-disable` / `batch-delete` — see `references/plays.md` |
| Subscription plan (订阅计划 / 周期购) | `marketing selling-plans create` / `list` / `get` / `get-by-products` / `update` / `update-products` / `list-products` / `delete` — see `references/selling-plans.md` |

## Acting on a request

When the user says "帮我创建一个X营销活动" / "create a flash sale" / "建个优惠码" / similar — that
is an **action**, not a question:

1. **Match intent to a shortcut** via the trigger table below.
2. **Check required fields** (each shortcut's *no-default* flags). If any is missing or
   ambiguous → **ask with `AskUserQuestion`, never fabricate.** Real discounts cost the merchant
   money; "I'll just default to 满100减10" is the wrong call.
3. **For these required, no-default fields, this skill overrides session-level "no clarifying
   questions" preferences.** Usage caps are NOT in this set (see below).
4. **All required present** → run it (the `+shortcuts` are designed to be safe; run `--dry-run`
   first only if the user explicitly asks).
5. **Never ask about a flag with a CLI default.** Absolute. If `<shortcut> --help` shows
   `(default …)` / `auto-generated if omitted` / omit-to-disable, that flag MUST NOT appear in
   any `AskUserQuestion`. Let the default win; override only if the user's wording disambiguates
   (e.g. "8折" → `--type=amount-percent`).

**Usage caps are optional (omit = no limit).** `--limit-max` / `--limit-user` (and flashsale's
`--limit-user-variant/-product/-all`) have **no default to set** — omit them and the discount is
unlimited. **Do NOT ask about caps** and do NOT pass `-1` (the CLI rejects `-1`: "must be > 0").
One soft exception: for an open-ended, money-costing code/coupon campaign (no end date + no
caps), it's fine to *mention* in your reply that redemptions will be unlimited — mention, don't
block, don't turn it into an `AskUserQuestion`.

**Never-ask list** (all have CLI defaults or omit-to-disable — never a question):
`--start` (default `now`) · `--end` (default `-1`/forever) · `--name` (code shortcuts: the code; others auto-generated) · `--display-name` (code shortcuts: the code; others `--name`) ·
`--code` (auto-generated) · `--combines` (default empty = no stacking) · `--limit-max` /
`--limit-user` (omit = no limit) · `--limit-user-variant` / `--limit-user-product` /
`--limit-user-all` (flashsale; omit = no limit) · `--limit-order` (`+bxgy-code`, default `1`) ·
`--limit-order-once` (`+amount-code` / `+rebate`, default `true`) · `--type` (default
`amount-off` for `+rebate`, `percent` for `+flashsale`) · `--scope` (default `highest` for
`+mn-discount`) · `--price-rule` (default `price` for `+flashsale`) · `--price-sort` (default
`desc` for `+mn-discount`) · `--min-amount` (default 0) · `--min-quantity` (default 1) ·
`--countries` (default all) · `--stock` (omit = follow product stock) · `--exclude` (default
off) · `--customer-segments` (omit = all customers eligible).

When in doubt, run `<shortcut> --help`: any flag whose line contains "(default ...)",
"auto-generated", or "omit …" goes to defaults, not the question list.

### Trigger phrase → shortcut

| User says | Shortcut | How to extract values |
|---|---|---|
| 满X减Y / 订单满X减Y / spend X get Y off | `+rebate --target order --type amount-off` | `--tiers "X:Y"`; multi-tier "满200减20,满500减50" → `"200:20,500:50"` |
| 商品满X减Y / product spend X get Y | `+rebate --target product --type amount-off` | needs `--products` or `--collections` or `--variants` |
| 满N件减Y元 / buy N get Y off | `+rebate --type qty-off` | `--tiers "N:Y"`; Y ≥ 0 (a 0 tier like `"1:0"` is allowed) |
| 满X享Y折 / 满X打Y折 / spend X get Y% off | `+rebate --type amount-percent` | Y is the **discount %**, e.g. "8折" → 20 (i.e. 20% off) — **confirm if ambiguous** |
| 满N件享Y折 / buy N get Y% off | `+rebate --type qty-percent` | `--tiers "N:P"`; P is % off, 0-99 (0 allowed), e.g. 满3件8折 → `3:20` |
| 第N件Y折 / 买N件第N件Y折 / Nth item Y% off | `+mn-discount` | `--tiers "N:P"` where P is % off, e.g. 第2件7折 → `2:30` |
| 闪购 / 限时秒杀 / 限时折扣 / flash sale | `+flashsale` | auto-applied, no code; `--value` + `--type`; scope via `--variants`/`--collections` (omit = all products); with `--type percent` the value is % off, e.g. 8折 → `--value 20` |
| 优惠码 + X% off / 折扣码立减Y% / X% off coupon | `+percent-code` | `--percent-off` is the % taken off (1-99), e.g. 8折 → 20, 7.5折 → 25 |
| 优惠码立减Y元 / 折扣码减¥Y / $Y off coupon | `+amount-code` | `--off` is the amount |
| 包邮码 / 免邮券 / free shipping code | `+free-shipping-code` | optional `--off` (partial), `--countries` |
| 买X送Y / 买X赠Y / buy X get Y free | `+bxgy-code` | buy-side scope + `--buy-quantity`/`--buy-amount`; get-side scope + `--get-quantity`; `--get-free` / `--get-percent-off` / `--get-off` |

If multiple rows match, **ask which one**. Don't guess.

### Required-vs-ask matrix

Only the **no-default** flags are askable. Caps are NOT here — they default to no-limit.

| Shortcut | Must ASK if user did not specify | Infer if possible | Default silently |
|---|---|---|---|
| `+percent-code` | `--percent-off` (the %), `--target`, `--products`/`--variants`/`--collections` if `--target=product` | `--target` from "订单/商品" wording | `--min-amount`, `--min-quantity`, caps, `--combines`, `--code`, `--name`, time, `--customer-segments`, `--exclude` |
| `+amount-code` | `--off` (¥), `--target`, scope if `--target=product` | `--target` from wording | same as `+percent-code`, plus `--limit-order-once` |
| `+free-shipping-code` | — (nothing strictly required) | `--off` only if user said "立减Y元运费" | `--off`, `--min-amount`, `--min-quantity`, `--countries`, caps, `--combines`, `--code`, `--name`, time |
| `+bxgy-code` | buy-side scope, `--buy-quantity` **or** `--buy-amount`, get-side scope, `--get-quantity`, one of `--get-free`/`--get-percent-off`/`--get-off` | buy/get qty from "买N件送M件"; `--get-percent-off`/`--get-off` from "打折"/"立减" wording (neither = `--get-free`) | `--limit-order` (default 1), caps, `--combines`, `--code`, `--name`, time, `--exclude` |
| `+flashsale` | `--value` **only** (never ask `--type` — it defaults to `percent`) | `--type` from wording (`percent` for "X折/X%off", `fixed-price` for "一口价Y元", `off` for "立减Y元"); scope from named variants / collections (no `--products`) | `--type` (default percent), scope (omit = all products), `--price-rule`, `--stock`, per-user caps, `--combines`, `--name`, time |
| `+mn-discount` | `--tiers` | `--scope` ("最高档"=`highest`, "全部档"=`all`; also `highest-all`) | `--scope`, `--price-sort`, scope flags (omit = all products), caps, `--combines`, `--name`, time, `--exclude` |
| `+rebate` | `--target`, `--tiers` | `--type` from wording — see trigger table above | scope if `--target=order`, `--limit-order-once`, caps, `--combines`, `--type` if user didn't disambiguate, `--name`, time |

### Decision examples

| User says | Verdict |
|---|---|
| "帮我建个满减活动" | ASK — tiers + target missing |
| "创建一个满减活动，满200减20" | ASK — target unclear (订单 or 商品?) |
| "创建一个满200减20的订单级满减活动，永不过期" | CREATE — all required present (`+rebate --target order --tiers "200:20" --end forever`); caps omitted = unlimited |
| "Create a 15% off coupon code" | ASK — target unclear (order or product?) |
| "Create a 15% off site-wide coupon code, max 100 uses, 1 per customer" | CREATE (`+percent-code --target order --percent-off 15 --limit-max 100 --limit-user 1`) |
| "创建闪购活动 50% off" | CREATE — `--value 50` is enough (`+flashsale --value 50`); scope optional. Say in the reply that it covers every product in the store, since no products were named. |

### How to ask

Use `AskUserQuestion` with concrete numbered options. Bundle related fields into one batch
(≤4 questions per call). The **complete set of askable questions** is:

| Question type | When asked | Sample options |
|---|---|---|
| Target scope (`--target`) | For `+percent-code`/`+amount-code`/`+rebate` when user didn't say "订单/商品" | "订单级"、"商品级" |
| Tiers (`--tiers`) | For `+rebate`/`+mn-discount` when not given | free-form: list of `阈值:折扣` pairs |
| Discount value (`--percent-off` / `--off` / `--value`) | When user gave only the type ("打个折") without a number | free-form numeric |
| Product targeting (`--products`/`--collections`/`--variants`) | When target=product / a shortcut needs scope | free-form ID list |
| BXGY buy/get sides | For `+bxgy-code` if scope or trigger qty not given | free-form ID list + quantities |

That's it. **Do not bundle anything not in this table** — every other flag (including usage
caps) has a CLI default or omit-to-disable. Re-read the user's message before asking, and skip
any question whose answer is already in it.

## Creating: minimum required flags

Required = flags the CLI rejects the command without (no default). Usage caps are **not**
required — omit for no limit.

| Shortcut | Required flags |
|----------|----------------|
| `+percent-code` | `--target` `--percent-off` (+ a scope flag if `--target=product`) |
| `+amount-code` | `--target` `--off` (+ a scope flag if `--target=product`) |
| `+free-shipping-code` | *(none)* |
| `+bxgy-code` | buy scope · (`--buy-quantity` \| `--buy-amount`) · get scope · `--get-quantity` · (`--get-free` \| `--get-percent-off` \| `--get-off`) |
| `+flashsale` | `--value` |
| `+mn-discount` | `--tiers` |
| `+rebate` | `--target` `--tiers` (+ a scope flag if `--target=product`) |

"Scope flag" = one of `--products` / `--variants` / `--collections` (mutually exclusive).

**Compact pair / list syntaxes:**

| Flag | Format | Example |
|------|--------|---------|
| `+rebate --tiers` | `threshold:discount,...` | `"200:20,500:50"` (满200减20，满500减50) |
| `+mn-discount --tiers` | `Nth-item:percent,...` | `"3:50,5:70"` (买3件第3件50%off，买5件第5件70%off) |
| `+bxgy-code` buy side | `--products P1,P2 --buy-quantity 2` (or `--buy-amount 100`) | qty/amount across the buy-side items that triggers the offer |
| `+bxgy-code` get side | `--get-products P3 --get-quantity 1 --get-free` | how many get-side items are discounted, and how |

**Time forms** for `--start` / `--end` (any shortcut):

| Form | Meaning |
|------|---------|
| `now` / `today` / `yesterday` | current time / UTC midnight of that day |
| `+30d` / `+2w` / `+12h` / `-1d` | offset from now |
| `2026-11-01` | UTC midnight on that date |
| `2026-11-01 08:00` / `2026-11-01T08:00:00` | datetime without offset = UTC |
| `2026-11-01T08:00:00+08:00` / `…Z` | RFC3339 with an explicit offset |
| `<unix-int>` | Unix seconds (9-10 digits, or 0) |
| `forever` / `-1` | no expiry (`--end` only) |

Anything else is exit 2, and so is an `--end` that is not after `--start`.

**Targeting / eligibility helpers** (all optional, on most shortcuts):
- `--exclude` — turns the scope IDs into a **blocklist** (apply to all products EXCEPT those
  listed). Without a scope flag, or with `--target=order`, it is rejected (exit 2).
- `--customer-segments <ids>` — restrict the discount to customers in the given segment IDs
  (omit = all customers eligible).

**Discount stacking:** `--combines` controls whether *this* discount may stack with others.
Default is empty (no stacking). To allow: `--combines order,product,shipping` (subset). To
change it on discounts that already exist, use `discounts combine` (`ids` and
`discount_combines`, both required).

## Discovering

**Prefer `+search` over `list`.** Both hit `GET /discounts`, but `+search` names its filters for the task;
`list` takes the raw API parameters.

```bash
discounts +search --progress ongoing --discount-type flashsale --page-limit 250
discounts +search --query "spring" --discount-method discount_code
```

Multi-value filters (`--progress`, `--discount-type`, `--discount-method`, `--discount-target`,
`--combines`, `--source`, `--ids`) take comma-separated lists or a repeated flag; a value outside
the `--help` list is exit 2.

`--since` / `--until` bound when a discount **starts**, not when it runs: a discount that started
last month and is still running is outside `--since <this month>`. For "running now" use
`--progress ongoing`.

The discount object is nested at `.data.discount.{discount_info,discount_layer,discount_rule,entitled_product,...}`
(the general "jq starts at `.data`" rule is in shoplazza-common):

```bash
discounts get-by-code --discount-code CODE123 \
  --jq '.data.discount.discount_info.id'
```

## `discount_type` enum

These are the **internal** API names — use them with `--discount-type`.
They are NOT user-facing labels.

```
flashsale                m_n_discount
rebate_cta_otr           rebate_ctq_otr           rebate_cta_otp           rebate_ctq_otp
code_percent             code_fix_price_reduction code_bxgy                code_free_shipping
```

Mapping back to shortcuts:

| Shortcut writes | `discount_type` |
|-----------------|-----------------|
| `+percent-code` | `code_percent` |
| `+amount-code` | `code_fix_price_reduction` |
| `+free-shipping-code` | `code_free_shipping` |
| `+bxgy-code` | `code_bxgy` |
| `+flashsale` | `flashsale` |
| `+mn-discount` | `m_n_discount` |
| `+rebate --type=amount-off` / `amount-percent` | `rebate_cta_otr` / `rebate_cta_otp` |
| `+rebate --type=qty-off` / `qty-percent` | `rebate_ctq_otr` / `rebate_ctq_otp` |

`--discount-type rebate` is rejected (exit 2, `invalid_flag_value`) — that label doesn't exist;
use one of the four `rebate_*` enums.

## Lifecycle — body shapes are asymmetric

Watch the singular vs plural. This is the most common spec-leaf footgun.

```bash
discounts cancel        --data '{"ids":["A","B"]}'   # ARRAY (one or many)
discounts batch-delete  --data '{"ids":["A","B"]}'   # ARRAY (must be finished)
discounts restart       --data '{"id":"A"}'          # SINGULAR — one id only
discounts delete        --discount-id A        # path param, no body, one id
```

`delete` and `batch-delete` only work on discounts whose `progress == finished`. To delete an
active one: `cancel` it first, then `delete`.

## Updating

There is no `+update` shortcut. Compose the update body from a `get` and feed it back:

```bash
discounts get --discount-id <id> --jq '{discount: .data.discount}' > /tmp/d.json
# edit /tmp/d.json …
discounts update-automatic --discount-id <id> --data @/tmp/d.json --dry-run
```

Use `update-automatic` for flash sales / rebates / mn-discounts (no code),
`update-non-automatic` for code-bearing discounts. The body shape matches the corresponding
`create-*` endpoint — run `schema discounts.update-automatic` for fields.

## Boundaries

Reads like discounts, actually belongs elsewhere:

| Sounds like discounts | Actually belongs to | Command |
|---|---|---|
| 礼品卡 / 储值卡 / gift card (redeemable as store credit at checkout) | `shoplazza-products` | `products gift-cards` |
| 首页限时促销卡片展示某个活动 / show a flash sale in a theme card | `shoplazza-themes` (creating the flash sale itself stays HERE) | `themes +edit` |
| 应用订阅费 / charge the merchant a monthly fee for an app | `shoplazza-billing` (a buyer subscribing to products stays HERE: `selling-plans`) | `billing recurring create` |

**"Coupon" means a discount code here:** the `+*-code` shortcuts create public codes shoppers type
at checkout. The CLI has no command for vouchers assigned to specific customers; when the user
asks for those, say so instead of creating a discount code.

## Permissions · Scope

Authorization is by **domain** (the unit of `--domain`), not per command. Authorization flow is
in shoplazza-common → Authentication.

| Operation | Needs | Grant |
|---|---|---|
| read (`get` / `get-by-code` / `list` / `+search`, and the `marketing` reads) | `read_price_rules` | `auth login --domain discounts --merge-scopes` |
| write (`create-*` / `+*` / `cancel` / `restart` / `delete` / `batch-delete` / `update-*` / `combine`, and the `marketing` writes) | `write_price_rules` | `auth login --domain discounts --merge-scopes` |

The discounts scopes are named `read_price_rules` / `write_price_rules` — there is no scope with
"discount" in its name. Check `granted_scopes` in `shoplazza auth scopes` for those two;
`--domain discounts` and `--domain marketing` both expand into them.

## Gotchas

Domain-specific pitfalls only (generic ones — `.data` prefix, `--jq` without `-r` — are in
shoplazza-common).

| Symptom | Cause | Fix |
|---------|-------|-----|
| 403 `PermissionDenied` "check if a store is a new marketing store" on every `discounts` call, reads included | A store-side check, not a scope: this store isn't enabled for the discounts API. The envelope's generic re-login `hint` does not apply | Don't re-login or retry. Confirm `read_price_rules` / `write_price_rules` are in `auth scopes` → `granted_scopes` (the discounts scopes; none is named "discount"); if they are, tell the user discounts can't be managed through the CLI on this store and stop |
| `null` after `get` / `get-by-code` | discount object is nested under `.data.discount` | Start jq at `.data.discount.discount_info.…` |
| `+search --query` returns 0 rows for a discount the user named | The name must contain the whole `--query` string (case-insensitive); no word splitting or fuzzy matching ("双十一大促活动" misses "双十一大促") | Retry with a shorter core keyword (e.g. "双十一") before telling the user it doesn't exist |
| `invalid --discount-type value "rebate"` | "rebate" is not an enum | Use `rebate_cta_otr` / `rebate_ctq_otr` / `rebate_cta_otp` / `rebate_ctq_otp` |
| `--limit-max must be > 0 (got -1)` | Caps are positive-only; `-1` is rejected | **Omit** the cap entirely for "no limit" — don't pass `-1` |
| `unknown flag: --off` on `+percent-code` | percent-code uses `--percent-off`, not `--off` | `--percent-off 15` (1-99) |
| `unknown flag: --discount` on `+flashsale` | flashsale uses `--value` | `--value 50` (+ `--type`) |
| `+bxgy-code --buy/--get` rejected | Those flags don't exist | Buy side: scope flag + `--buy-quantity`/`--buy-amount`; get side: `--get-*` scope + `--get-quantity` + `--get-free`/`--get-percent-off`/`--get-off` |
| `restart --data '{"ids":["X"]}'` fails | `restart` body is singular | `--data '{"id":"X"}'` |
| `delete` returns 4xx with progress message | Discount is not `finished` | `cancel` first, then `delete` |
| `--target=product` rejected "requires one of --products/--collections/--variants" | Product scope is mandatory when target=product | Pass a scope flag |
| `+percent-code`/`+amount-code`: "`--products` / `--min-quantity` only applies to `--target=product`" or "`--min-amount` only applies to `--target=order`" | Each target takes its own flags: order → `--min-amount`; product → a scope flag + `--min-quantity` | "指定商品满3件打8折" → `--target product --products <ids> --min-quantity 3`; "全单满100减5" → `--target order --min-amount 100` |
| "`--display-name` is required" | The name buyers see allows 20 characters (the admin `--name` allows 50); it defaults to the code on code shortcuts and to `--name` on the others | Add a short `--display-name`; keep the long text in `--name` |
| Created two discounts with the same `--code` | Codes are unique per store | Pass an explicit unique `--code`, or omit to auto-generate a 6-character code |
| Code in the `--dry-run` preview differs from the created code | Without `--code` each run generates a new 6-character code; the dry-run JSON's `hint` names the previewed one | If you show the preview to the merchant, run the real command with `--code <that code>` |
| Wanted to update via shortcut | There is no `+update` | Use `update-automatic` / `update-non-automatic` with a full body |

## Recipes

```bash
# 1. Spend $200 → $20 off, auto-applied, no expiry, unlimited
discounts +rebate --target order --tiers "200:20" --end forever

# 2. 15% off site-wide coupon, max 100 redemptions, 1 per shopper
discounts +percent-code --target order --percent-off 15 --limit-max 100 --limit-user 1 --code SPRING15

# 3. Buy 2 of P1, get 1 of P2 free, single set per order
discounts +bxgy-code --products P1 --buy-quantity 2 --get-products P2 --get-quantity 1 --get-free

# 4. Find all ongoing flash sales
discounts +search --progress ongoing --discount-type flashsale --page-limit 250 \
  --jq '.data.discounts[] | {id, name: .discount_name}'

# 5. Cancel a code-bearing discount by its code
ID=$(discounts get-by-code --discount-code SPRING15 --jq '.data.discount.discount_info.id')
discounts cancel --data "{\"ids\":[\"$ID\"]}" --dry-run     # check first
discounts cancel --data "{\"ids\":[\"$ID\"]}"               # only after the user agrees (next turn)

# 6. Hard-delete the now-finished discount
discounts delete --discount-id "$ID" --dry-run      # real run only after the user agrees
```

## References

- Volume-discount plays: `references/plays.md`
- Selling plans (subscriptions): `references/selling-plans.md`
- Per-command flags: `shoplazza discounts <cmd> --help`
- Spec-leaf params / body / response: `shoplazza schema discounts.<cmd>`
- Cross-cutting mechanics (auth / tiers / output envelope / `--dry-run` / `--jq` / safety): `../shoplazza-common/SKILL.md`
- Shortcut source of truth: `shortcuts/discounts/*.go`
