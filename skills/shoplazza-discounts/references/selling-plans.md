# Selling plans (subscriptions)

A selling plan lets buyers subscribe to products: they choose a delivery frequency on the product
page and get the product at that interval, optionally at a subscription discount. This is the
buyer-facing 订阅计划 / 周期购 / subscribe & save. It is not an app charging a merchant, which is
`billing recurring` (shoplazza-billing).

All selling-plan commands are spec leaves; there are no shortcuts. Every id is a string,
including `selling_plan_id`.

| Intent | Command |
|---|---|
| List plans | `discounts selling-plans list` → `.data.selling_plan_list[]` (`selling_plan_id`, `selling_plan_name`, `cycle`, `plan_product_number`), `.data.total` |
| Which plan a product / variant is in | `discounts selling-plans get-by-products --params '{"product_ids":["<product-id>"]}'` → `.data.product_ids[]` / `.data.variant_ids[]` |
| One plan, full config | `discounts selling-plans get --params '{"selling_plan_id":"<id>"}'` |
| Products in a plan | `discounts selling-plans list-products --params '{"selling_plan_id":"<id>"}'` → `.data.line_items[]` |
| Create | `discounts selling-plans create --data '{…}'` → `.data.selling_plan_id` |
| Change the plan | `discounts selling-plans update --params '{"selling_plan_id":"<id>"}' --data '{…}'` (only the fields passed) |
| Replace its products | `discounts selling-plans update-products --params '{"selling_plan_id":"<id>"}' --data '{"product_ids":[…],"variant_ids":[…]}'` |
| Delete | `discounts selling-plans delete --params '{"selling_plan_id":"<id>"}'` |

## Values `schema` does not show

The top-level fields are described in `schema discounts.selling-plans.create`, but the option and
renewal-discount fields are not:

| Field | Values |
|---|---|
| `applicable_product_type` | **string** `"1"` (all products) or `"10"` (the listed `product_ids` / `variant_ids`) |
| `cycles` | `1` = one-time purchase selected by default on the product page · `2` = subscription selected by default |
| `selling_plan_options[].interval` | `day` · `week` · `month` · `year` |
| `selling_plan_options[].interval_count` | **string** `"1"`–`"999"`; `"2"` + `week` = every 2 weeks |
| `selling_plan_options[].discount_type` | `percentage` · `fixed_amount` (store's primary-market currency); used only when `discount_enabled` is `true` |
| `selling_plan_options[].discount_value` | **string**, up to 2 decimals; `"10"` with `percentage` = 10% off |
| `selling_plan_options[].selected_enabled` | `true` on exactly one option: the frequency selected by default |
| `discount_rule.adjustment_discount_rule` | `{start_num, discount_type, discount_value}`: from cycle `start_num` (1-based) on, use this discount instead; `discount_type` adds `none`. Used only when `adjustment_discount_enabled` is `true` |

Monthly, 10% off, on one product:

```bash
discounts selling-plans create --data '{"selling_plan_name":"Monthly 10% off","applicable_product_type":"10","product_ids":["<product-id>"],"cycles":2,"discount_enabled":true,"selling_plan_options":[{"interval_count":"1","interval":"month","discount_type":"percentage","discount_value":"10","selected_enabled":true}]}' --dry-run
```

## Updating

- `update` changes only the fields you pass. Every list you pass **replaces** the current one:
  `product_ids`, `variant_ids` and `selling_plan_options`.
- To keep an existing option, pass it with the `selling_plan_option_id` that `get` returns. An
  option without an id is added, and every current option you leave out is deleted.
- `update-products` also replaces both lists; `[]` removes all products or all variants. To add
  one product, `get` the plan first and send the current list plus the new id.
