# orders shipping-schemas — shipping zones, rates, available lines

How the store calculates and presents delivery options: the general shipping schema, its
shipping zones (countries/provinces or postal codes + rate plans), and the shipping lines available for a
given order + address. This is the home of "运费区域 / 邮费 / shipping zones & rates".

**Boundary:** registering an external carrier that quotes *real-time* rates is
`shop carrier-services` (`shoplazza-shop`), not here.

## Commands

| Intent | Command |
|---|---|
| Read the general schema | `orders shipping-schemas get-general` → `.data.shipping_schemas` (`{}` when the store has none: create it with `save-general` first, `create-zone` needs its `id`) |
| Replace the whole general schema (zones left out are deleted, and so are plans left out of a zone; to add or change one zone use `create-zone` / `update-zone`) | `orders shipping-schemas save-general --data '{"shipping_schemas":{…}}'` (`name` required; read `get-general` first and send every zone back with its `id`) |
| Create a zone (`--dry-run` first) | `orders shipping-schemas create-zone --data '{"shipping":{…}}'` |
| Update a zone (`--dry-run` first; send only what changes; a changed `plans` or `areas` replaces the whole list, so send that one in full from `get-general`, plans with their `id`) | `orders shipping-schemas update-zone --shipping-zone-id <zone-id> --data '{"shipping":{…}}'` |
| Delete a zone (destructive → `--dry-run` first) | `orders shipping-schemas delete-zone --shipping-zone-id <zone-id>` |
| Which shipping options fit an order + address? | `orders shipping-schemas get-available-lines --data '{…}'` → `.data.shipping_lines[]` (+ `invalid_products`, `state`, `message`) |

## `create-zone` body (`schema orders.shipping-schemas.create-zone`)

```json
{"shipping": {
  "schema_id": "<general-schema-id>",
  "name": "EU zone",
  "support_cod": 0,
  "plans": [{"name": "Standard", "plan_type": 1, "rule_type": "price", "rule_range_infinite": 1, "rate_type": "normal", "rate_amount": "8"}],
  "areas": [{"country_name": "Germany", "country_code": "DE", "province_codes": ["ALL"]}]
}}
```

The CLI refuses a missing required field before sending, also for every plan and area sent to `update-zone`.
`"province_codes": ["ALL"]` covers the whole country; `"country_code": "ALL"` with it covers every country not set up in
another zone.

**Every plan also needs an upper bound**, unless its `rule_type` is `pass`: `"rule_range_infinite": 1` (no limit) or
`rule_range_max`. Neither the schema nor `--dry-run` tells you when it is missing, or when a value is not one of these;
the server answers 400 and names the field:

| Plan field | Values |
|---|---|
| `rate_type` — how the fee is computed | `normal`: flat `rate_amount` · `percent`: `rate_amount` is a percentage · `weight`: `rate_amount` for the first `rate_first_range` + `rate_first_unit`, then `rate_additional_amount` per `rate_additional_range` + `rate_additional_unit` (all required; units `kg` · `g` · `oz` · `lb`) · `third`: only with `"plan_type": 2` |
| `rule_type` — which orders get the plan | `price` / `quantity` / `weight`: from `rule_range_min` to `rule_range_max`, both included, in `rule_range_unit` (`weight` requires one of the units above); for every order, `price` with `"rule_range_infinite": 1` · `pass`: only with `"plan_type": 2` |
| `plan_type` — whose rates | `1`: your own · `2`: a carrier built into the platform, its code in `plan_type_value`; not one registered with `shop carrier-services` |

首重 / 续重 (first / additional weight) is `"rate_type": "weight"`. With `normal` the extra weight fields are saved
without an error, but the fee is flat.

**No overlap between province zones:** a province already in another zone is refused with only `Invalid parameters`,
and `["ALL"]` takes every province of the country. Look the country up in `get-general` first. Every plan applies to all
areas of its zone; to give a covered country its own rate, ask the user, then take it out of the old zone (`update-zone`
with the remaining `areas`) and create the new one.

**Zone by postal code:** set `"area_type": 2` next to `areas`, with exactly one area whose `province_codes` is
`["ALL"]` and whose `post_codes` lists the rules: `97133` (drop a hyphen inside a code), `SW4*`, `1000-9999`.
Without `area_type` the zone is by province and `post_codes` is ignored; the type cannot be changed later. It may
overlap a province zone.

## `get-available-lines` body

Required: `order_id`, `country_code`. Optional: `province_code`, `zip`.
**GB special case:** shipping differs across GB-ENG / GB-SCT / GB-WLS / GB-NIR, so an empty
`province_code` matches nothing — pass a specific code, `ALL`, or a `zip` (the province is
derived from the postal-code prefix, and overrides `province_code`). For other countries, send the
address's `province_code`: without it, or with `ALL`, only zones that cover the whole country match.
