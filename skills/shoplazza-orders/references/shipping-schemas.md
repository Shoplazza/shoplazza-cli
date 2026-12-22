# orders shipping-schemas — shipping zones, rates, available lines

How the store calculates and presents delivery options: the general shipping schema, its
shipping zones (countries/provinces or postal codes + rate plans), and the shipping lines available for a
given order + address. This is the home of "运费区域 / 邮费 / shipping zones & rates".

**Boundary:** registering an external carrier that quotes *real-time* rates is
`shop carrier-services` (`shoplazza-shop`), not here.

## Commands

| Intent | Command |
|---|---|
| Read the general schema | `orders shipping-schemas get-general` → `.data.shipping_schemas` |
| Replace the whole general schema (zones left out are deleted, and so are plans left out of a zone; to add or change one zone use `create-zone` / `update-zone`) | `orders shipping-schemas save-general --data '{"shipping_schemas":{…}}'` (`name` required; read `get-general` first and send every zone back with its `id`) |
| Create a zone | `orders shipping-schemas create-zone --data '{"shipping":{…}}'` |
| Update a zone (omitted fields are kept; `plans` and `areas`, when sent, replace the whole list: left-out ones are deleted, so send the full lists from `get-general`) | `orders shipping-schemas update-zone --shipping-zone-id <zone-id> --data '{"shipping":{…}}'` |
| Delete a zone (destructive → `--dry-run` first) | `orders shipping-schemas delete-zone --shipping-zone-id <zone-id>` |
| Which shipping options fit an order + address? | `orders shipping-schemas get-available-lines --data '{…}'` → `.data.shipping_lines[]` (+ `invalid_products`, `state`, `message`) |

## `create-zone` body (`schema orders.shipping-schemas.create-zone`)

```json
{"shipping": {
  "schema_id": "<general-schema-id>",
  "name": "EU zone",
  "support_cod": 0,
  "plans": [{"name": "Standard", "rule_type": "…", "rate_type": "…", "rate_amount": "…"}],
  "areas": [{"country_name": "Germany", "country_code": "DE", "province_codes": ["ALL"]}]
}}
```

Required: `schema_id`, `name`, `plans` and `areas` (at least one each); per plan `name`; per area
`country_name` + `country_code`. `province_codes` cannot be an empty list; `["ALL"]` covers the whole country.

**Zone by postal code:** set `"area_type": 2` next to `areas`, with exactly one area whose `province_codes` is
`["ALL"]` and whose `post_codes` lists the rules: `97133` (drop a hyphen inside a code), `SW4*`, `1000-9999`.
Without `area_type` the zone is by province and `post_codes` is ignored; the type cannot be changed later.

Rate/rule fields are numerous — run `schema orders.shipping-schemas.create-zone --view request`
and mirror an existing zone from `get-general` rather than guessing.

## `get-available-lines` body

Required: `order_id`, `country_code`. Optional: `province_code`, `zip`.
**GB special case:** shipping differs across GB-ENG / GB-SCT / GB-WLS / GB-NIR, so an empty
`province_code` matches nothing — pass a specific code, `ALL`, or a `zip` (the province is
derived from the postal-code prefix). Other countries default to `ALL`.
