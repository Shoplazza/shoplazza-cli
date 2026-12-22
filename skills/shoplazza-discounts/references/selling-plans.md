# Selling plans (subscriptions)

A selling plan lets buyers subscribe to products: they choose a delivery frequency on the product
page and get the product at that interval, optionally at a subscription discount. This is the
buyer-facing 订阅计划 / 周期购 / subscribe & save. It is not an app charging a merchant, which is
`billing recurring` (shoplazza-billing).

All selling-plan commands are spec leaves; there are no shortcuts. Every id is a string,
including `selling_plan_id`.

| Intent | Command |
|---|---|
| List plans | `marketing selling-plans list` → `.data.selling_plan_list[]?` (`selling_plan_id`, `selling_plan_name`, `cycle`, `plan_product_number`), `.data.total` (both are absent when there is no plan) |
| Which plan a product is in | `marketing selling-plans get-by-products --product-ids <product-id> --variant-ids <all its variant ids>` → `.data.product_ids[]?` / `.data.variant_ids[]?` |
| One plan, full config | `marketing selling-plans get --selling-plan-id <id>` |
| Products in a plan | `marketing selling-plans list-products --selling-plan-id <id>` → `.data.line_items[]?` (none for a plan that covers all products) |
| Create | `marketing selling-plans create --data '{…}'` → `.data.selling_plan_id` |
| Change the plan | `marketing selling-plans update --selling-plan-id <id> --data '{…}'` (only the fields passed) |
| Replace its products | `marketing selling-plans update-products --selling-plan-id <id> --data '{"product_ids":[…],"variant_ids":[…]}'` |
| Delete (`--dry-run` first) | `marketing selling-plans delete --selling-plan-id <id>` |

## Values `schema` does not show

The top-level fields are described in `schema marketing.selling-plans.create`, but the option and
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

## Creating

A product can be in only one plan, and a plan for all products must be the store's only plan. So
run `get-by-products` first, with the product ids **and** all their variant ids: a plan linked to a
product is not found by its variants, nor the reverse. If a plan comes back, tell the user and
offer to change that plan instead. The same goes for the
error `… is already in selling plan <id>`.

Monthly, 10% off, on one product:

```bash
marketing selling-plans create --data '{"selling_plan_name":"Monthly 10% off","applicable_product_type":"10","product_ids":["<product-id>"],"cycles":2,"discount_enabled":true,"selling_plan_options":[{"interval_count":"1","interval":"month","discount_type":"percentage","discount_value":"10","selected_enabled":true}]}' --dry-run
```

To give 20% off from the 3rd cycle on, add
`"adjustment_discount_enabled":true,"discount_rule":{"adjustment_discount_rule":{"start_num":3,"discount_type":"percentage","discount_value":"20"}}`.

## Updating

- `update` changes only the fields you pass, but `selling_plan_options` replaces the whole list:
  every current option you leave out is deleted. Take the list from `get` and edit it there. The
  `selling_plan_option_id` it carries is needed to change an option's frequency; without an id, an
  option updates the current one with the same frequency, or is added. Exactly one option must keep
  `selected_enabled: true`. `get` leaves out fields that are `false` or empty.
- The subscription discount is part of each option, so change it there. This sets 15% off on every
  frequency and adds every 2 weeks:

```bash
marketing selling-plans get --selling-plan-id <id> \
  --jq '{discount_enabled: true, selling_plan_options: ([.data.selling_plan_options[] | .discount_type = "percentage" | .discount_value = "15"] + [{interval_count: "2", interval: "week", discount_type: "percentage", discount_value: "15", selected_enabled: false}])}' > options.json
marketing selling-plans update --selling-plan-id <id> --data @options.json --dry-run
```

- `{"discount_enabled":false}` removes the discount from every option, and
  `{"adjustment_discount_enabled":false}` removes the renewal discount. Turning either on again needs
  the options with their discounts, or `discount_rule`, in the same update.
- To move a plan to all products, `update` it with `"applicable_product_type":"1"`. This clears its
  product lists, so note them first in case the user wants them back. To move a plan from all
  products to some, `update` it with `"applicable_product_type":"10"` and the products together;
  `update-products` does not work on a plan for all products.
- Error "marketing plan is read only": the subscription belongs to a volume discount. Change it there: `plays.md`, Subscriptions.
  `list` and `get-by-products` do not return these. While that volume discount is active, the product
  page shows its subscription and hides the one of a selling plan.
- Change the products with `update-products`. A list you pass replaces the whole current one; a list
  you leave out stays as it is. At least one product or variant must remain. To add a product:

```bash
marketing selling-plans get --selling-plan-id <id> \
  --jq '{product_ids: ((.data.product_ids // []) + ["<product-id>"])}' > products.json
marketing selling-plans update-products --selling-plan-id <id> --data @products.json --dry-run
```

## Existing subscribers

Tell the user what happens to current subscribers before you change or delete a plan:

- They keep the frequency and the subscription discount they bought with; changes to those apply to
  new subscribers only.
- A changed renewal discount (`discount_rule`) applies to them from their next renewal. It stops
  when the option they chose is deleted.
- Deleting the plan does not cancel their subscriptions. They go on renewing at the discount they
  bought with, without the renewal discount.
