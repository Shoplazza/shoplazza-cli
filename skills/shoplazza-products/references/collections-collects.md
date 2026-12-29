# products collections · collects · categories — reference

Three different things:

| Object | What it is | Commands |
|---|---|---|
| **collection** | The curated collection itself: title, image, SEO, sort order, smart rules | `products collections …` |
| **collect** | One product↔collection membership record | `products collects …` |
| **category** | Platform category tree for storefront navigation (read-only here) | `products categories list` |

"把商品加进合集 / add product to collection" = **`collects create`** — never `collections update`.

## Collections

Verify shapes with `shoplazza schema products.collections.<cmd>`.

| Command | HTTP | Notes |
|---|---|---|
| `collections create` | `POST /collections` | body `collection.title` is the **only required field** — do not fabricate description/SEO/image |
| `collections get` / `list` / `count` | `GET /collections[/{id}|/count]` | |
| `collections update` | `PUT /collections/{id}` | the collection's own fields; for membership use `collects` |
| `collections delete` | `DELETE /collections/{id}` | destructive → `--dry-run` first |
| `collections update-smart-rule` | `PATCH /collections/{id}/smart-rule` | smart collections only |
| `collections async-create` | `POST /collections/async` | smart collections; products match in the background and the response carries `async_task_id` (`0` = no task to follow: no product matched, or it is a manual collection, which belongs in `create`) |
| `collections async-update-smart-rule` | `PATCH /collections/{id}/smart-rule/async` | `update-smart-rule` in the background; returns `async_task_id` |
| `collections get-async-task` | `GET /collections/async-task/{id}` | `--task-id <async_task_id> --source-id <collection-id>` (both required); done when `state` is `finished` |

```bash
# Minimal curated collection
products collections create --data '{"collection":{"title":"Summer Sale"}}'
```

**Smart collections**: set `collection.smart: true` with `collection.match_rules`
in the create body — products then join by rule instead of
by collect records. Membership of a smart collection is rule-managed; don't hand-edit it
with collects.

```bash
# Tagged "summer" AND priced above 20
products collections create --data '{"collection":{"title":"Summer","smart":true,"match_rules":{"disjunctive":false,"rule_modules":[{"disjunctive":false,"rules":[{"column":"tags","relation":"equals","condition":"summer"},{"column":"variant_price","relation":"greater_than","condition":"20"}]}]}}}'
```

`disjunctive`: `true` = any, `false` = all. On `match_rules` it joins the modules; inside a
module it joins that module's rules. `schema` does not list the rule values, so take them from here:

| `column` | `relation` | `condition` (always a string) |
|---|---|---|
| `title`, `vendor`, `product_note` | `equals`, `not_equals`, `starts_with`, `ends_with`, `contains`, `not_contains` | text; case counts only in `product_note` |
| `tags` | `equals`, `not_equals` | one whole tag, case-sensitive; `not_equals` leaves out products without any tag |
| `variant_price`, `variant_weight` | `equals`, `not_equals`, `greater_than`, `less_than` | number; one matching variant is enough, but `not_equals` needs every variant to differ; a weight is compared as entered on the variant, units are not converted |
| `inventory_quantity` | `equals`, `greater_than`, `less_than` | integer, compared with the product's total over all variants; only products that track inventory match |
| `sales`, `real_sales`, `views`, `add_to_cart_count` | `equals`, `not_equals`, `greater_than`, `less_than`, `top` | integer; `top` = the N highest |
| `product_status` | `equals`, `not_equals` | `published`, `unpublished`, `archived` |
| `created_at`, `published_at` | `equals` only; others are accepted but act as `equals` | `last_7_days`, `last_15_days`, `last_30_days`, `last_60_days`; `published_at` also `last_1_days`, `last_3_days` |
| `spu`, `spus_match` | `equals` only; others are accepted but act as `equals` | SPUs separated by commas, 50 at most; `spu` matches the whole SPU, `spus_match` a part of it |
| `category_id` | `equals` | an id from `products categories list` |

A wrong `column`, `relation` or `condition` (a date range not listed above, 51 SPUs) can still
create the collection, but empty: `create` returns success, `async-create` returns 400 without
the id (find it with `collections list --title "<title>"`). Check `product_count` with
`collections get` (absent = nothing matched), and correct the rule with `update-smart-rule`
instead of creating again.

## Collects (membership records)

| Command | HTTP | Notes |
|---|---|---|
| `collects create` | `POST /collects` | body `collect.collection_id` + `collect.product_id` — **both required, don't swap them** |
| `collects batch-create` | `POST /collects/batch` | body is flat: `collection_id` + `product_ids` (array) — one collection, many products |
| `collects list` / `get` / `count` | `GET /collects[/{id}|/count]` | response list nests at `.data.collects[]` |
| `collects delete` | `DELETE /collects/{id}` | removes the product from the collection (the collect record's own id, not a product id) |

```bash
# One product into one collection
products collects create --data '{"collect":{"collection_id":"999000","product_id":"555777"}}'

# Many products into one collection — note the FLAT body (no "collect" wrapper)
products collects batch-create --data '{"collection_id":"999000","product_ids":["1","2","3"]}'
```

Use `create` for a single association; reach for `batch-create` only with multiple products.

## Categories

```bash
products categories list --pid <parent-id>   # children of a node; omit for roots
```

Query params: `pid` (parent id), `ids`. Categories are the platform taxonomy used by
`product.category_id` — they are not editable from this module.
