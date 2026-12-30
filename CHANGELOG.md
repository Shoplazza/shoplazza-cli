# Changelog

## Unreleased

### Changed
- Building checkout extensions needs Node.js 18.4 or later (was 14.18): `checkout-extension build` / `dev` / `push`, and `app deploy` with a checkout extension, stop with an upgrade hint on an older one. The CLI itself still installs and runs on Node.js 16.
- Checkout extensions are built with Vite 6.4 instead of 4.3, so `npm audit` reports nothing on the build tools. The bundles behave the same, with two differences: an SVG under 4 KB imported from JS is inlined as a data URI, and `new URL('./file', import.meta.url)` resolves against the script's URL instead of the page's.

## 2.4.5 - 2026-12-30

2.4.4 was not published to npm, so an update from 2.4.3 also brings the changes listed under 2.4.4.

### Changed
- The npm packages with the Windows program are named `shoplazza-cli-windows-x64` and `shoplazza-cli-windows-arm64`. npm refused `shoplazza-cli-win32-x64`. The install command stays `npm install -g shoplazza-cli`.

## 2.4.4 - 2026-12-30

### Fixed
- `npm install -g shoplazza-cli` works with npm 12 and pnpm, which do not run install scripts. The install used to succeed there without the program, and an update removed a working one. The program now comes in a package for each platform (`shoplazza-cli-darwin-arm64` and so on) that npm picks by itself, so installing prints no `install-scripts` warning and downloads nothing from GitHub.
- `shoplazza update` fails with an error when the command still runs the old version, or no longer runs, after npm reports success.
- `checkout-extension dev` pushes the bundle it just built on every save. After a few edits it could push an older one, and a save made during a build could be lost. It also removes the bundle each build replaces from `dist/`.
- `checkout-extension dev` keeps running when a save does not build, for example on a syntax error: it prints the error, and the page keeps the last bundle until a save builds. Before, the dev server exited. Adding a file, such as one an import was missing, builds too.
- Checkout extensions keep every top-level `import` in `src/index.js`. Before, an import with no `from` (`import './setup.js';`), without a semicolon or spread over several lines was dropped when another import followed it, and failed the build otherwise. Code before or between imports was dropped too; it now runs. `import './style.css';` builds as well, but the CSS file it writes to `dist` is not uploaded.
- `app deploy` always uploads the JS bundle of a checkout extension. Before, when the build also wrote a file with the extension's name, such as an imported `banner.png` in the extension `banner`, it could upload that file instead.
- A checkout extension whose `src/index.js` ends in a `//` comment without a newline builds; before, the build failed.

### Changed
- The build tools for checkout extensions (Vite and others) are no longer installed with the CLI. The first `checkout-extension build` / `dev` / `push` or app build that needs them installs them into the user cache directory, and so does the first one after an update that changes them. That needs access to the npm registry.
- `shoplazza update` refreshes the installed Agent Skills itself. `npm install -g shoplazza-cli` no longer does, nor does `shoplazza update` run from 2.4.3 or earlier; run `shoplazza update` once after either.
- Agents and scripts see the new-version notice in more outputs. Error envelopes and `--dry-run` output carry `_notice`, as successful json output already did. When a successful command's output has no envelope (`--jq`, `--format pretty` / `table` / `ndjson` / `csv`), the notice is one line on stderr, also when stderr is not a terminal. Before, agents got it in successful json output only. stdout is unchanged except for `_notice` in `--dry-run` json; `SHOPLAZZA_CLI_NO_NOTICE=1` turns both off for agents and scripts.

### Removed
- The environment variables `SHOPLAZZA_CLI_RELEASE_URL` and `SHOPLAZZA_CLI_SKIP_INSTALL`. To install without access to the public registry, use an npm mirror that carries the platform packages.

## 2.4.3 - 2026-12-29

### Added
- `marketing plays list` / `get` / `create` / `update` / `batch-enable` / `batch-disable` / `batch-delete` manage the store's plays, promotions such as volume discounts.
- `marketing selling-plans list` / `get-by-products` / `get` / `create` / `update` / `delete` / `list-products` / `update-products` manage selling plans, which let buyers subscribe to products. Plays and selling plans need the same scope as the discount commands, `price_rules`; `auth login --domain marketing` grants it.

### Changed
- The CLI calls API version 2027-01 instead of 2026-01: the API commands, the shortcuts, `themes` and the theme extension commands. `api rest` still sends the path it is given. Where 2027-01 differs from 2026-01:
  - Orders: `tags` is an array of strings and `refund_status` is gone (`financial_status` carries it). `orders cancel` and `orders pay` return the full order, the same as `orders get`. Refund records carry `extra_info`. `orders create` and `orders update` take `tax_type`: `custom` uses the taxes you send, `avalara` has the store's Avalara calculate them; their responses can carry `warnings`.
  - Products and variants no longer have `whole_prices`; use `wholesale_price`.
  - Renamed response keys: `products inventory get` returns `stock` (was `Stock`), `products procurement create` / `cancel` return `procurement` (was `Procurement`), `products collections count` and `shop metafields-resource count` return `count` (was `Count` / `total_count`), and `shop blogs list` / `shop articles list` return `total` (was `count`).
  - `shop blogs list` no longer takes `keyword`, `shop articles list` no longer takes `keyword` or `published`, and `products collections list` no longer takes `page` (page with `cursor`).
  - `products locations deactivate` / `set-default` / `edit-priority` take their location ids in `--data` instead of `--params`, as numbers.
  - No longer accepted: `discount_application.discount_code` on `orders create`, and `payment_lines` on `orders pay` (use `payment_line`). Now required: `market_ids` on `shop languages publish` (send `[]` to remove the language from every market) and `details` on `orders risks create`.
  - Billing amounts are strings with at most two decimal places: `price` and `capped_amount` of recurring and usage charges (as one-time charges already were), and the amounts in charge transactions.
- The CLI uses downloaded API metadata only when it describes the API version the CLI calls. Before, it used the newest download of any version, so the API commands could switch to another API version than the shortcuts. `shoplazza update` reports `meta_updated: false` when the published metadata is for another version.

## 2.4.2 - 2026-12-28

### Added
- `app init --type extension-only` creates an app made of extensions alone (theme, checkout, post-purchase, function), with no server, App URL or Redirect URL. The wizard asks for the type when it creates an app. For such an app, `app dev` starts no server or tunnel: it pushes the dev extensions, installs the app on the dev store when needed, prints the result and exits. `config link` removes `app_url`, `redirect_url` and `embed` from the config, and `app info` shows the type.

### Changed
- When the store's 403 names the scopes the access token lacks, `error.required_scopes` lists exactly those, for any endpoint, and the hint gives the `auth login --scope` command that adds them, with `--profile` when the command ran under another profile. The CLI no longer guesses a read_/write_ pair from the request path, so a 403 with no reason has no `missing_scope` subtype; its hint says to log in with `--merge-scopes`, which keeps the scopes already granted.

### Fixed
- `themes` commands report `missing_scope` when the store names the scope the token lacks. Before, they asked to log in again, which does not add a scope, or reported a usage error when the upload task could not be read.
- `auth login --merge-scopes` without `--store-domain` keeps every scope granted before. Such a login cleared the saved scope list, so the next one requested only the new scope and lost the rest. When an earlier version left the list empty, the scopes are taken from the saved store tokens, and the login warns if some may be missing. It also adds the new scopes to the profile in use when that profile is limited to a subset; before, it removed the limit of every such profile.
- `profile add --scope` works right after an `auth login` without `--store-domain`. Before, it said the scope was not granted to the account.
- A re-login that grants none of a profile's scopes keeps the profile's limit and prints a warning. Before, it removed the limit, so the profile got every scope the account had. When a profile's store token is refused, the hint gives the login that grants the profile's own scopes and keeps the rest of the grant.

## 2.4.1 - 2026-12-25

### Fixed
- New checkout extensions scaffold `src/script.html` with a plain `<script>` tag instead of `<ljs-script>`. The checkout page mounts a `<ljs-script>` as plain markup, so the code in it never ran. Extensions created earlier need the same change in their own `src/script.html`.

## 2.4.0 - 2026-12-25

### Added
- `app extension create --type checkout_post_purchase` scaffolds a post-purchase extension: a page shown between payment and the thank-you page. It has two entries: `src/index.js`, the page, and `src/should-redirect.js`, which exports `shouldRedirect` and runs on the server after payment to decide whether to show the page. `app dev` and `app deploy` build both entries and deploy them as one extension. When a store does not support post-purchase pages yet, the error says so.
- `app dev`, `app deploy` and `app info` stop with a validation error when an app has more than one checkout_post_purchase extension, when a checkout_post_purchase entry is missing or `src/should-redirect.js` does not export `shouldRedirect`.
- `app dev clean` undoes `app dev` on the store: checkout and checkout_post_purchase dev extensions are taken off (the store also stops redirecting to the post-purchase page), functions are unbound or rebound to the installed release, and theme extensions need nothing. The app stays installed. It prints one result per extension and is safe to run again. When any extension fails, it exits non-zero, stdout stays empty, and the error envelope lists every result in `error.extensions`.

### Changed
- `app dev` prints the warning the platform returns for the dev session to stderr (for example, why the post-purchase page was not enabled on the store) and keeps it in the result JSON.

### Fixed
- `app dev`, `app deploy` and `app dev clean` honor `--profile` and `SHOPLAZZA_CLI_PROFILE` when picking the store, as theme commands do. Before, they always used the current profile's store, so `app deploy --profile other` deployed from the current store. An unknown profile name fails instead of falling back, and the deploy confirmation names the store.
- `app dev` and `app deploy` reject an extension directory named like another checkout_post_purchase extension's server bundle (`<dir>-should-redirect`). Before, the two built into the same files and one overwrote the other.

## 2.3.0 - 2026-12-15

### Added
- Spec leaves take each path / query parameter as its own flag (`products get --product-id <id>`, `orders list --page-size 50`), and `--help` lists them by required and optional. A flag overrides the same `--params` key. A parameter named `id` takes its resource's name (`shop pages get --page-id <id>`; `--id` still works).
- `--params` on a spec leaf reads `@file` and `-` (stdin).
- `shoplazza schema <command>` names each parameter's `flag`.

### Changed
- Spec leaves refuse, before sending, a `--data` field the command does not declare at any depth (`unknown_field`, with the nearest declared name) and a top-level `--data` key that is a path / query parameter (`misplaced_param`).
- Spec leaves check required `--data` fields at every depth, not only the top: one missing inside an object or array item that was sent is refused before sending (`missing_required_field`; `param` is its path, such as `product.images[0].src`, and all are listed in one error).
- A spec leaf's prompt for a missing path parameter checks the answer against the parameter's type.
- An unknown flag written in snake_case suggests its kebab-case flag whatever its length, and an unknown `--id` suggests the command's own id flags (`--product-id`).
- `shop blogs create` / `update` take the blog title as lowercase `title`; `Title` is refused as an unknown field.
- `themes block +edit`: when a required page op is refused and the write is rolled back (`reverted:true`), the error names the server's reason and the hint says what to correct, instead of asking for the same command again.

## 2.2.10 - 2026-12-15

### Changed
- `app function release` no longer publishes: it sends no request and fails with a validation error (exit code 2) that points to `shoplazza app deploy`, which publishes the app's functions together with its other extensions. The command is still listed in the help and still accepts its old flags. Scripts that call it need to switch to `app deploy`.
- `app deploy` and `app dev` keep the `id` in a function's config when that function was created under this app but is not in its current version, and upload the new version to it. Before, they updated the app's function of the same name or created another one, and replaced the id in the config. If the app has another function of the same name, that one leaves the app, and a warning names both ids.
- When a function's `id` does not belong to this app, `app deploy` and `app dev` update the app's function of the same name or create a new one, and never update one with a different name. They print a warning that says which, and write the new id to the config.
- `app dev` downloads cloudflared 2026.12.0 instead of 2024.8.2, as Cloudflare recommends all cloudflared users upgrade. The first `app dev` after updating downloads it again (20–22 MB on macOS, 38–40 MB on Linux, 56 MB on Windows).
- When that download fails and an older cloudflared is already cached, `app dev` uses the newest cached one and prints a warning that names the cached version, says it is outdated, and that the next run will try the download again. Pressing Ctrl+C during the download stops `app dev` instead.
- The API spec built into the CLI is refreshed: parameter descriptions state their limits, defaults and accepted date formats, and stock quantities are 64-bit. `products collections get-async-task` no longer has `task_type`.

### Removed
- `discounts coupons create` / `get` / `update`, as these endpoints are no longer part of the public API. Discount codes (`discounts +percent-code` and the other `+*-code` shortcuts) are unaffected.

### Fixed
- `app deploy` and `app dev` stop before building or uploading anything when two extension directories have the same id, and the error names both. Before, the first one was uploaded and the second failed with `Version not match`.
- `app deploy` and `app dev` reject a function whose `metafields_query` is longer than 2048 characters once serialized. Before, it was saved cut off.
- Declining a confirmation prompt no longer prints `Error: exit 130`. The exit code is still 130.
- `app dev` retries the cloudflared tunnel up to 3 times when cloudflared exits after requesting a quick tunnel without printing its URL, and the error ends with cloudflared's last output line (such as `quick tunnel provisioning failed with status 429: [10000] Tunnelstore request failed`). When cloudflared exits before that request, for example on a broken cloudflared config file, `app dev` fails at once.
- When every tunnel fails, the hint lists only the steps that apply: retrying later or from another network when the cloudflared download or tunnel request failed, and installing the ngrok CLI or passing `--ngrok-authtoken` for whichever of the two ngrok lacks. Pressing Ctrl+C gives no hint.

## 2.2.9 - 2026-12-08

### Added
- `shop notifications get` / `update` read and switch the merchant's own alerts: new order (`order_enabled`), order delivered (`delivered_enabled`) and new review (`review_enabled`). They need the `shop` scope.
- `shop markets list-primary-country` lists the countries the primary market can switch to (those using its currency, each with the market it is in now), and `shop markets update-primary-country` switches to one of them. Only the country changes, never the currency. A country that is the last one in another market deletes that market, so the call needs `"confirm":true`.
- `shop info update` writes the shop's basic fields (name, emails, company, address, phone, currency, money format, primary locale, timezone, icon) and five settings groups: `password_protection`, `anti_spider`, `wholesale`, `order_number` and `customer_privacy`. Only the fields sent change. `shop info get` returns the groups, and its `fields` takes a group name.

### Changed
- `shop info update` writes the basic fields and each settings group separately, with no rollback: when a part fails, the error names each failed group and what was already saved.
- `customer_privacy.enabled` is one switch for GDPR and CCPA together, as in the admin. `timezone` takes a supported IANA name (`Asia/Tokyo`) or the internal code `info get` returns.
- The API spec built into the CLI is refreshed: `products inventory update-level` adjusts the quantity, so a negative `stock_adjustment` subtracts and 0 is rejected.
- `shoplazza-shop` covers the shop settings, merchant notifications and the primary market country. `shoplazza-customers`, `shoplazza-orders` and `shoplazza-webhook` send privacy switches, order number format and merchant alerts to it.

## 2.2.8 - 2026-11-26

### Added
- `+search` in orders, customers, products and discounts takes `--cursor` to read past the first page.
- `orders +ship --tracking-url` and `orders +update-tracking --company-code`.
- An unknown flag or subcommand suggests near names, including same-named commands in other groups.
- Discount shortcuts take `--display-name`, the name buyers see. `discounts +search` takes `--since` / `--until` (start time), `--combines`, `--source` and `--ids`.

### Changed
- `products +publish` / `+unpublish` / `+tag` / `+set-variants` take `--product-id` (`--id` still works). `discounts +percent-code --percent-off` and `+bxgy-code --get-percent-off` replace `--percent` / `--get-percent`, which are deprecated.
- `products +stock` can decrease at any location and go below 0, and refuses a location the variant is not stocked at or a product that does not track inventory.
- `orders +ship` without `--line-items` ships only what is left after earlier shipments and refunds. Its `--notify` is removed; use `+update-tracking --notify`.
- `shop +upload-file` drops `--folder` and requires http(s) `--source-url` values; a comma splits a value only before `http(s)://`, and spaces around each URL are dropped.
- Auto-generated discount codes no longer start with `CLI-`. Code discounts default both names to the code; `--code`, `--name` and `--display-name` are checked against 50 / 50 / 20 characters.
- `SHOPLAZZA_ACCESS_TOKEN` set to an empty or all-space string is a validation error instead of falling back to the saved login.

### Fixed
- Integers past 2^53 stay exact in `--data`, `--params` and `--jq`.
- Spec leaves percent-encode path parameters (`#1001` works), split comma-joined values for array query parameters, and reject unknown, misplaced or missing `--params` keys, missing body fields and fields left outside their wrapper before sending.
- `-q` is checked before the request is sent. A rejected token is an `auth` / `invalid_token` error, and a bare 403 names the read/write scope pair of the resource. Invalid `--data` / `--params` JSON says where it breaks.
- Time and list flags parse the same way across shortcuts, and bad values exit 2. Unix seconds are 9-10 digits or 0, so a bare `2026` or `20261101` is refused rather than read as 1970. An unknown subcommand under a group exits 2 instead of printing help. A shortcut's missing required flag carries `subtype: missing_required_flag` and `param`.
- Discount shortcuts reject flags that do not match `--target`, fixed discounts not below their threshold, and several `+rebate` tiers with `--limit-order-once=false`. `orders +refund --amount` must be a number above 0. `discounts +search --page-limit` must be 1-250.
- `products +set-variants` names the dimension when a per-value flag leaves out `Dim:`.
- `customers +create --no-marketing` also opts out of SMS marketing.

## 2.2.7 - 2026-11-19

### Added
- `themes +page --list` lists the funnel pages of the Funnel extension theme (`p.landing-<id>`, `p.detail-<id>`, `p.checkout-<id>`) with type `funnel`, a merchant-facing title (漏斗落地页 / 漏斗详情页 / 漏斗结账页) and the url `/funnel/<handle>`; the `p.default-*` blueprints stay out. Previewing a funnel page opens `/funnel/<handle>` instead of falling back to the homepage.
- `themes +edit --funnel-id` / `--doc-ids` narrow `--promote` and `--publish` to one funnel's landing, detail and checkout pages (plus the AI blocks they use) or to the listed files, so other changes in the theme stay unsaved and unpublished. Retry hints after a promote conflict or a failed publish keep the same scope. Either flag without `--promote`, or a non-numeric `--funnel-id`, is a validation error.
- `SHOPLAZZA_CLI_X_RF` sets the `x-rf` request header on every API call; unset or empty omits it.

### Changed
- `themes +edit` on a funnel page (`--template p.landing-<id>` / `p.detail-<id>` / `p.checkout-<id>`) fills `--funnel-id` from the template name, so `--promote` / `--publish` cover only that funnel instead of the whole store-wide Funnel theme, which used to take other funnels' pending changes along. A `--funnel-id` that does not match the template is a validation error.
- `discounts +rebate --tiers` accepts a 0 discount tier (e.g. `1:0`) for `--type qty-off` (discount ≥ 0) and `--type qty-percent` (0-99). `amount-off` / `amount-percent` and `+mn-discount` keep their old floors. The promotion service rejects a 0 tier with 422 `obtain value is invalid` until it supports one.
- The API spec built into the CLI is refreshed: the URL redirect list takes `page` / `limit`, theme publish and edit-session promote take `doc_ids` / `funnel_id`, and product images carry `status` and `error_message`.

## 2.2.6 - 2026-11-11

### Added
- `shoplazza docs search --query <terms>` searches the developer docs on shoplazza.dev (guides, the API reference for every API version, the changelog) and returns the best-matching passages, each with its page's `url`, `title`, `content` and `score`. `--locale en|zh-CN` picks the docs language, `--api-version` (`202601` or `2026-01`) the API version, `--limit` (1-20) the number of passages; whatever is omitted is left to the search service's defaults. No login needed.
- `shoplazza docs get --url <url or site path>` reads one docs page as Markdown. A page longer than `--max-chars` (20000 by default) is cut there and marked `truncated: true`, with `total_chars` giving the whole page's length; `--output <file>` saves the whole page and `--format pretty` prints the Markdown as is. Only pages on www.shoplazza.dev are read, and redirects leaving the site are refused.
- New bundled skill `shoplazza-docs`: when and how an agent searches the developer docs, and how that differs from `schema`. It is the one skill that does not start by reading `shoplazza-common`, since searching the docs needs no login.
- `SHOPLAZZA_DOCS_API` overrides the `docs search` service URL.

### Changed
- `schema --help` says it works offline from the OpenAPI spec built into the CLI and points to `docs search` for the developer docs; `shoplazza-common`, `shoplazza-themes` and `shoplazza-webhook` send developer-docs questions to `shoplazza-docs`.
- The API spec built into the CLI is refreshed: the shop detail and update responses include `iana_timezone`, `timezone_offset`, `timezone_abbreviation` and `timezone_offset_minutes`, and the `type` description of the theme file get / delete / version-list commands no longer lists `templates` and `config`.

## 2.2.5 - 2026-10-29

### Added
- Function extensions can declare the metafields they read: `[[metafields_query]]` blocks in `shoplazza.extension.toml` (`resource` is `product` or `shop`, plus `namespace` and `key`; at most 5) are validated and sent by `app deploy` and `app dev`, so the function gets those metafields in its input once the app is installed. An invalid declaration fails the deploy naming the offending entry. `app function release` does not send it; run `app deploy` after changing the declaration.
- The plugin shows its icon in Cursor, through a new `.cursor-plugin/plugin.json` manifest that carries the logo.

### Fixed
- Bundled skills point to `shoplazza-common` by a plain path instead of a Markdown link leaving the skill's own directory, which skill linters reject.

## 2.2.4 - 2026-10-28

### Added
- The Agent Skills now ship as a plugin for Claude Code, Codex, GitHub Copilot (CLI and VS Code), Cursor, Antigravity, CodeBuddy, Qoder and Kimi Code CLI, kept up to date by the agent's own plugin manager. The README lists the install command for each agent; every release also attaches `shoplazza-plugin-<version>.zip` for the Codex plugin store.
- `--version`, the `_notice` skills hint and `doctor` count a plugin install as installed skills. `doctor` reports `installed as a plugin`, and warns with the `npx skills remove` command when the skills are installed both ways, since the agent then sees two copies.

### Changed
- Bundled skills: `shoplazza-shop` covers navigation menus (`shop menu`) and the `analytics search-keyword` / `traffic-channel` / `traffic-channel-options` reports; `shoplazza-common` covers installing and updating the CLI; `shoplazza-discounts` names the real scopes (`read_price_rules` / `write_price_rules`) and explains the store-side 403 that no re-login fixes.

## 2.2.3 - 2026-10-23

### Removed
- `products +set-variants` `--action` / `--option` / `--price` / `--image` / `--stock`, deprecated in 2.2.2. Use `--add` / `--remove` / `--set` / `--drop` / `--rename` and `--new-price` / `--new-image` / `--set-stock`.

### Fixed
- `products +set-variants` with several `--set`: a value one of them lists keeps its variants even when another `--set` removes the ones it had (it was dropped from its dimension).

## 2.2.2 - 2026-10-16

### Changed
- `products +set-variants` keeps existing variants through dimension changes. Adding a dimension puts every existing variant on its first value, keeping its id and with it the sku, stock, image and every other field; the other values get new variants copying price, compare-at price, weight and image (never sku, barcode or stock). Dropping a dimension keeps each variant when no two of them land on the same combination, and is refused — naming the colliding variants — when they would, instead of keeping the first and deleting the rest. Previously any dimension change deleted and recreated every variant: stock, barcode, weight and compare-at price were wiped, and products that require variant images rejected the edit.
- `products +set-variants` generates new combinations only next to combinations that exist. Adding a value creates one variant per existing combination of the other dimensions, so a combination the merchant deleted is no longer brought back, and removing a value no longer asks for `--price`. A value whose last variant goes is dropped from its dimension (`pruned_values`); a value listed on the product with no variant is left alone by other edits, and `add` / `update` naming it now creates its variants (it used to be treated as already present).
- `products +set-variants` matches names and values exactly, falling back to a case-insensitive match only when it is the single candidate; `remove` needs a value's exact spelling and answers a case-only mismatch with a "did you mean". `S` and `s` are distinct values on the server; treating them as one made an unrelated edit overwrite one variant's price and sku with the other's, and made `remove Size:s` drop both. A new value that differs from another of its dimension only by case is refused, whether added, listed in `update`, or part of a new dimension.
- `products +set-variants --remove` naming a dimension or value that does not exist is an error listing what exists (it used to report `no_change`), and removing every value of a dimension is refused in favour of `--drop`, which drops the dimension. A negative stock is refused, and a product whose variants already share a combination, or whose variant still stores options the edit would create, is refused with an explanation instead of being written.
- `products +set-variants` summary: `inherited` is now `kept` and `carried_over` is gone (`cloned` counts the variants copied when a dimension is added). New `created_detail`, `remapped_detail`, `pruned_values`, `sku_may_be_stale` (a kept sku still naming a value the variant lost), `price_applied`, and a warning when `--price` was not used — it never changes an existing price. `deleted_detail` also reports compare-at price, barcode, weight and image.

### Added
- `products +set-variants --rename` renames values (`--rename "Color:Red=Wine Red"`) or a dimension (`--rename "Color=Colour"`) in place; every variant keeps its id and data. A rename used to be a delete plus a create. Names resolve against the product as read, so pairs never chain; a new name already taken (including a swap) is refused, and repeating a finished rename reports the old name as missing.
- `products +set-variants --new-image` gives brand-new variants an image on products that require one; it must be one of the product's images. Without it such an edit is refused before anything is written.
- `products +set-variants` takes any mix of edits in one call and writes them in one request: `--add`, `--remove`, `--set` (a dimension's exact values, the old `update`), `--drop "Dim"` / `--drop "Dim=value"` (drop a dimension, keeping only that value's variants when they would otherwise merge), `--rename`, and `--existing "Dim:value"` (the value existing variants take in a dimension added with several values; required then, unless the product has no dimension yet). Every name refers to the product as read; the edits apply in a fixed order (remove, drop, set, add, rename) whatever order they are written in. Conflicting combinations (one dimension in two of add/remove/set/drop, a value both removed and renamed, a dimension both dropped and renamed) are refused. The summary gains `changes`, the edit in plain words, also on `--dry-run`.
- `products +set-variants --new-price` / `--new-image` price and image new variants with nothing to copy, and `--set-price` prices every variant; each takes a plain value or a per-value form on one dimension (`--set-price "Size:S=20,M=30"`, `--new-image "Color:Red=<image>"`), the plain value acting as the fallback. `--new-stock` sets stock on new variants and `--set-stock` on every variant. An edit leaving more than 300 variants is refused before anything is written.

### Deprecated
- `products +set-variants` `--action` / `--option` / `--price` / `--image` / `--stock` are deprecated and will be removed; they keep working for now (`add` = `--add`, `remove` = `--remove` or a bare name for `--drop`, `update` = `--set`, `rename` = `--rename`; `--price`/`--image`/`--stock` = `--new-price`/`--new-image`/`--set-stock`) and cannot be mixed with the flags above.

## 2.2.1 - 2026-09-28

### Fixed
- `app deploy` / `app dev` and `theme-extension build` / `serve` no longer bundle non-theme files into a theme extension; both now share one zip routine. Root files other than `assets-manifest.json` (`shoplazza.extension.toml`, `package.json`, `README.md`, …), dot entries at any depth (`.env`, `.gitignore`, `.DS_Store`, `.git/`) and `node_modules/` are left out of the upload; they previously showed up as stray files inside the extension's `blocks/` or `locales/`.

## 2.2.0 - 2026-09-21

### Fixed
- `themes +edit` `add_section` now carries `value.settings` and `value.blocks`, so a section can be added and configured in one op instead of an add followed by a second `+edit` round-trip for `append_array_item` / `replace_props`. Both fields were previously dropped from the request without any error (the op still reported `success` and produced an empty card). An unknown key under `value`, a non-object `settings`, a non-array `blocks` or a block without `type` is now a validation error; the server keeps validating block types, field names and `max_blocks`. Omitting `value` behaves exactly as before.

### Added
- `themes +page` block rows now carry `cname`, the block's display name, taken from the `schemas` map the response already returns (`presets[0].cname`) — no extra request. A generated block's type is a random `blocks/gen_…`, so re-editing one had no way to match it against what a merchant asked for.
- `themes block +edit` — write an AI-generated block file inside an edit session and place it on a template page in one call. Without `--id` it creates the file (server-named) and appends an instance into the `--target` container; omit `--target` and the CLI adds a `_blocks` container first, under an id it supplies so the append addresses it in the same batch — creating always ends in an `append_array_item`; with `--id` it updates the source, reads the targeted instance's current settings from the page, carries them onto the new schema and writes them back. A block referenced 2+ times is branched by the server into a new file: the command switches only the targeted instance to it and reports `branched:true` with `previous_type`. `--ops` merges extra setting keys into the placed instance; a placement failure after a successful write returns `stage:"place"` with the new type and `revert_id` so the write can be re-placed or reverted instead of repeated.
- `themes block +get` — read a generated block: file info, `ref_count` and every placement (`instances`: template + target); with `--section` it returns that instance's `template` / `target` / `settings` — exactly the inputs `+edit` takes; `--with-content` adds the liquid source and the schema display name.

## 2.1.0 - 2026-09-20

### Added
- Interactive prompts for missing required flags, humans only. In a real terminal, a command or shortcut left missing a required flag now asks for it instead of failing — a menu when the flag has fixed choices, a text field otherwise — and fills the answer in. Nothing changes for non-interactive callers: an agent, a pipe, a CI run, or `--format json` still gets the one structured `required flag(s) not set` error it always did, so scripts keep failing fast rather than blocking on a hidden prompt. The prompt appears only when both stdin and stderr are terminals; `CI` or `SHOPLAZZA_CLI_NO_INTERACTIVE` in the environment turns it off. The prompt UI is drawn on stderr, so stdout stays a clean result envelope. This covers every shortcut with required flags, `app extension create` (`--type` and `--theme-type` offered as choices, `--name` typed), and the checkout-extension and function commands.
- Fuzzy resource pickers for id flags, humans only. Leave an id flag unset in a terminal and the CLI fetches the matching resources from the server and opens a filter-as-you-type list — you see a readable label (an order number and status, a product title, a theme name, an extension and its version) and the id behind your choice is filled in, so you never hand-copy an internal id. Wired to `orders +refund` / `+ship` / `+update-tracking` (`--order-id`), `products +publish` / `+unpublish` / `+tag` (`--id`), `themes push` / `pull` (`--theme-id`), and `checkout-extension deploy` / `preview` / `undeploy` (pick the extension, then its version). If the lookup returns nothing or the call fails, it quietly falls back to typing the id. Non-interactive callers are unaffected — the id flags stay required exactly as before.
- Automatic output-format detection (gh/docker/kubectl model). `--format` now defaults to `pretty` at an interactive terminal and to `json` when stdout is piped, redirected, in CI, or run with `--no-input`. `json` stays the stable machine contract, so agents and pipes are unaffected; humans get readable, colored output without passing any flag. Pin the default with `SHOPLAZZA_CLI_FORMAT` (use `=json` to force machine output inside a pty); an explicit `--format` always wins.
- `--no-input` — a global flag that turns off every interactive prompt and fails fast on missing input, for scripts and agents (equivalent to `SHOPLAZZA_CLI_NO_INTERACTIVE=1`).
- `cli-user-id` request header on API calls, for audit attribution. Commands that go through the auth gate now send the id of the logged-in user alongside the store token, so a write can be traced back to a person. The value comes from the session recorded at login, or from `SHOPLAZZA_CLI_USER_ID` — set that when `SHOPLAZZA_ACCESS_TOKEN` injects a token, since an injected token carries no login state. An unresolvable id just omits the header; no command fails over it.
- Theme multi-environment. A `shoplazza.theme.toml` file records named environments (store, theme id, path, ignore), and `-e/--environment <name>` runs `themes push` / `pull` / `serve` / `share` against one — switching store + profile and filling any unset theme/path/ignore flags from it. Manage them with `themes env list` / `show` / `check` / `add` / `set` / `remove`: `add` is interactive and validates before writing, `check` validates offline, and `pull` / `push -e` record their resolved target back into that environment. A `default` environment is auto-applied when present.
- App per-invocation `--config <name>` on `app dev`, `app deploy` and `app function` — run against a specific app config for this one command without switching the active config; the resolved target (config file + `client_id`) is echoed to stderr.
- `app init` and `app config link` now pre-check for a same-named app before creating one, and point you at `app config link` to reuse the existing app (with its `client_id`) instead of silently creating a duplicate.
- Interactive fill and pickers extended across the CLI (humans only): `te connect` (`--client-id`), `te serve` (`--theme-id`), theme-extension `create` / `build`, `profile use` / `remove` / `rename` / `add`, `app config link` (a guided wizard), `app function compile` / `release` (`--name` picked from local extensions), checkout-extension versions, and missing path params on generated API commands. Optional prompts accept a blank answer.

### Changed
- Destructive commands now ask a human to confirm before they run, and only a human. In a terminal you are asked before the write goes out — `orders +refund` has you retype the order id, `products +unpublish`, `themes push`, every dynamic `delete` / `cancel`, `checkout-extension undeploy`, `auth logout` and `profile remove` ask to proceed — and declining cancels with no change made. This is a safety net for interactive use only: agents, pipes, CI and any `--dry-run` proceed exactly as before, with no new flag and no prompt, so no automation or agent workflow is affected.
- Pretty and table output overhauled: TTY-gated color, nested objects indented and long lists flattened to dot-notation, a field-priority order for common keys, and clearer list-vs-object framing that labels a list envelope with its own key. These formats are for reading only — `json` remains the contract and is unchanged.
- Theme dev commands moved to a dedicated `theme` command group (plain Cobra) that owns its `-e` store client; `push` / `pull` / `serve` / `share` and the whole `env` family now live there, and the old theme shortcuts were removed. Account-level store shortcuts are unchanged. `push` / `pull` with `-e` record their target into that environment, and `push` / `pull` print a one-line human summary on success.
- `auth scopes` / `login` / `logout`, `auth store use` and the remaining `PrintJSON` sites now honor `--format`; `themeext serve` writes its banner and progress to stderr so stdout stays a clean JSON envelope.
- Command help rewritten in plain language (implementation jargon dropped), with tightened root-help wording.
- `app dev` next-steps now lead with "your changes are already pushed — just refresh"; the OAuth install URL is demoted to first-install / app-auth only (skip it if the app is already installed); the app help no longer claims "hot reload" (there is no watcher — re-run to apply changes); and the `app config push` hint is split across two lines so it works in every shell, PowerShell included.
- Errors now follow the same audience split as data output. At a `pretty`/`table` terminal a failure prints a readable `Error:` line — with the hint, the API error code and HTTP status (`Code: InvalidParameter (HTTP 400)`), and the failing endpoint / request id when the server returned them — instead of a raw JSON blob. Piped, in CI, with `--no-input`, or in any `json`/`ndjson`/`csv` mode, stderr still carries the `{"ok":false,"error":{…}}` envelope, so agents and scripts keep parsing errors as JSON. Both conditions must hold for the human line (a human-oriented format **and** a terminal on stderr), so redirecting stderr always yields the JSON envelope.
- `--jq` now explains an empty result. When a filter selects nothing — a bare `null` or no output, e.g. `.request.path` on a real call (that field exists only under `--dry-run`) — a one-line hint is printed to stderr at a terminal: data lives under `.data`, and `.request` is `--dry-run`-only. stdout still carries the raw jq output verbatim, and a piped/redirected stderr sees no hint, so scripts and agents are unaffected.

### Fixed
- `--no-input` recognizes every truthy pflag form (`--no-input`, `--no-input=true`, and the rest), not just the bare flag.
- Pretty/table truncation is rune-aware, so multi-byte text is no longer cut mid-character; CSV and NDJSON pick the dominant object-list consistently with the other formats.
- `themes env add` / `set` / `remove` reject an empty or whitespace-only name (which previously fell through to `default`), and a malformed `shoplazza.theme.toml` no longer aborts commands run without `-e`.
- The skills drift-lint reads the grouped root help, not only an `Available Commands:` block, so `make skills-lint` no longer fails on the regrouped help surface.
- Interaction deep-audit fixes: dry-run auth handling, destructive-confirm edge cases, and clearer structured errors from `app init`.

## 2.0.13 - 2026-09-11

### Added
- `themes serve --skip-push` — watch against the theme as it already is on the server, without the startup full upload. That upload rebuilds the remote file tree from the zip, so it removes anything the server holds that the local directory does not (files excluded by `.themeignore` included) and overwrites whatever the online Theme Editor wrote, `config/settings_data.json` among it; `--skip-push` leaves all of that in place and sends only the files changed while serve runs. Because nothing reconciles the two trees, serve reports how many files exist on only one side. The flag is refused where it cannot be honored: alongside `--task-id` (the task it waits for is itself a full upload), and in development mode before a development theme exists for the store (creating one is a full upload).

### Changed
- `themes serve` (first run, development mode) and `themes share` print the upload as separate steps — `packaging theme files`, `uploading <zip> (<bytes>)`, `upload task <id>`, `waiting for the server to process the theme` — instead of one `creating development theme` / `uploading and processing theme` line. The task id is now visible while waiting, so an interrupted first run can be resumed with `--task-id`, the same as `push`.

## 2.0.12 - 2026-09-10

### Added
- `themes push --task-id` / `themes serve --task-id` — resume waiting for an earlier upload task instead of packaging and uploading again. In development mode `serve` reads the new theme id from the task, saves it to `.shoplazza/theme-state.json` and renames the theme, so a run that was cut off no longer leaves an orphan theme and a second run no longer creates another one. The timeout error and a Ctrl-C during the wait both report the `task_id` and the exact resume command; before, Ctrl-C exited silently and the timeout only said to "query status manually".

### Changed
- `products +set-variants --dry-run` reads the product and prints the exact request body it would send, plus the same `{created, inherited, carried_over, deleted, deleted_detail}` summary the live run returns (under `summary` in the dry-run envelope). The preview used to be a placeholder description string, which could not show which variants the full-replace write would delete — the one thing worth reviewing before confirming. The read is the only call it makes; nothing is written.
- The theme upload task wait (`push`, `serve`, `share`) allows 10 minutes instead of 3. The 3-minute cap was copied from v1 as "3 × 60" but v1 polled 180 times at 3s (≈9 min); large themes were reported as failed at the 3-minute mark while the server was still processing them. The `waiting for the server` progress line now shows the task id.
- `themes serve` names the development theme it creates `Development - <theme name>`, as the help text always promised. The upload endpoint names a theme after `theme_info`, so the rename is a separate request; when it fails the theme keeps its uploaded name and a warning is printed.

### Fixed
- `products +set-variants` no longer discards prices and skus when the set of spec dimensions changes. Dropping or adding a dimension used to abandon variant matching entirely, so every combination counted as new: surviving ones were repriced to `--price`, their skus were cleared, and a call that only deletes a dimension was still forced to supply a price it would then apply. Combinations are now matched to the old variants that share their values on the dimensions that stayed, and inherit their price; the sku comes along while that remap is 1:1 (dropping a dimension, or adding one with a single value) and is left unset when a dimension with several values would put one sku on several variants — `--sku-template` covers that case. `--price` is now required only for combinations that inherit nothing. Variant ids still do not survive a dimension change, so stock and images are still reset; `deleted_detail` now reports each old variant's `price` alongside its sku and stock, and the summary counts the rebuilt-but-inherited ones under `carried_over`.
- `themes serve` retries a file sync that hit a transient failure (5xx, 429, a gateway-level 404, a dropped connection or a client-side timeout) twice with a short backoff before marking the file unsynced; previously a single gateway hiccup left the file out of sync until it was edited again. Business 4xx responses are still reported immediately.
- The upload task poll treated a client-side timeout or a gateway-level 404 as fatal and aborted the whole push; both are now tolerated like any other transient error (up to five in a row).
- Progress lines wider than the terminal window used to print a new row on every refresh; the frame is now redrawn in place across the rows it wraps onto.
- Flag help rendered a backticked phrase as the value placeholder (`-t, --theme-id shoplazza themes list`); descriptions now show `--theme-id string` with the phrase in quotes. Affected `themes pull`, `themes push` and `themes serve`.

## 2.0.11 - 2026-09-07

### Added
- `app config push` — sync the `[dashboard]` section of the active `shoplazza.app.toml` (`name`, `app_url`, `redirect_url`, `embed`) to the Partner dashboard, so App URL / Redirect URL changes no longer require clicking through the dashboard. Patch semantics: only fields with a value are sent, and an empty or removed line never clears the dashboard value (`embed = false` is a value; remove the line to leave it alone). Only draft and rejected apps are pushed without `--yes`; any other status (submitted, in review, published, unpublished, or one this build does not recognise) requires it, because the backend write also refreshes the app's review checks. `name` is synced too, so run `app config link` first if the app was edited in the dashboard since. The output echoes the app as stored by the backend.
- `app config link` now also pulls `app_url` / `redirect_url` / `embed` into a `[dashboard]` section, and writes back to the active config file when it already points at the linked app (an `app init` project keeps its base `shoplazza.app.toml` instead of gaining a second file). `app init` records the app name under `[dashboard]`.
- `app dev --write-urls` — write this session's tunnel App URL / Redirect URL into the active config's `[dashboard]` (local file only; default off). Next steps now point at `shoplazza app config push` instead of manual dashboard configuration.
- `app info` shows `app_url`, `redirect_url`, `embed` and `status` when the backend returns them.

### Changed
- `shoplazza.app.toml` gains a `[dashboard]` table for the fields that sync to the Partner dashboard; top-level keys (`client_id`, `partner_id`, `scopes`) stay local. Writing the file merges one level deep, so updating one `[dashboard]` key keeps the others, and a fixed comment above the section is regenerated on every write. Older CLI versions read and preserve the section untouched.

## 2.0.10 - 2026-08-14

### Added
- `products +set-variants` — edit a product's option matrix (spec dimensions × values) without hand-writing the variants array. `--option "Name:v1,v2"` carries the payload, `--action add|remove|update` the verb; the CLI merges the delta into the current matrix, expands the cartesian product, and submits one request. While dimension names are unchanged, existing variants are matched by option values and keep their id — the API then preserves their sku/stock/image; a dimension change rebuilds every variant and lists each deleted one (id/sku/inventory) in the output. Output is a bounded summary, never the full product, so a 270-variant matrix no longer overflows agent tool-result limits. `--price` applies to newly created variants only; `--sku-template "T-{Color}"` renders per-combo skus. Multi-spec creation is two steps: `+create` (draft), then `+set-variants --action add`.
- `orders refunds finish` — finish a custom-channel refund (new `order-refund-finish` endpoint in the command registry).
- `shoplazza update` now also refreshes installed Agent Skills, and `shoplazza doctor` reports their install state.

### Fixed
- Login polling now treats every 5xx as transient. The session endpoint answers with 200 or a 4xx verdict; a 5xx is only ever infrastructure in between (and the CDN replaces its body), so polling continues until the login deadline instead of aborting on a gateway hiccup.
- `products +create --price -5` was accepted and sent to the API; every price flag now shares the same parser and rejects negative values.
- `products +set-variants` hardening: a dimension that ends up with no values now refuses the update instead of submitting an empty variants array (which would delete every variant); `--sku-template` placeholders match dimension names case-insensitively in rendering, matching validation (a case-mismatched placeholder used to overwrite every sku with the same literal); variant matching follows the server's real option positions, so non-contiguous positions no longer force a spurious rebuild.

## 2.0.9 - 2026-08-06

### Fixed
- **Search filters that never reached the API.** `orders +search --keyword` sent a `query` parameter the orders endpoint does not accept. Unrecognised query params are dropped server-side rather than rejected, so the request came back `200` with **every order in the store** — a wrong answer shaped exactly like a right one (a search for one buyer's email returned all 18 orders of a test store, including other buyers'). It now sends `keyword`. `customers +search --phone` had the same defect, sending `phone` where the endpoint documents `contact`; it now filters instead of returning the first page of the whole customer list.

### Added
- `products +set-price --product-id` and `products +stock --product-id` — resolve a single-variant product's variant automatically; a multi-variant product is refused with its candidates listed, so merchants never need to hunt for internal variant ids.
- `orders +search --email` and `orders +count --email` — exact customer-email match (`customer_emails`), the precise path for "which orders did this buyer place". Prefer it over `--keyword`, which fuzzy-matches order number, customer name and email alike.
- `orders +count` also gains `--keyword` and `--customer-id`, so it accepts the same filters as `orders +search`. The two could previously disagree: `+search` narrowed by customer, `+count` had no way to.
- `auth login --merge-scopes` — also re-requests every previously granted scope. Authorization replaces the account's granted set server-side, so a narrow re-login (say, just `read_inventory`) drops every other scope and trims every profile with it, breaking parallel tasks mid-flight (verified: a 22-scope grant re-authorized with one scope came back with one). With the flag, the requested scopes are merged with the prior grant, the summary notes how many were carried over, and the store profile records the full effective scope set so lazily re-minted tokens keep the merged reach. Default behavior is unchanged.

### Removed
- `customers +search --fields`. The customers list endpoint documents no `fields` parameter, so the flag was discarded in transit and the full record came back regardless — it only ever looked like it worked. Project with `--jq` instead. `products +search --fields`, where the endpoint does document the parameter, is unaffected. **Breaking**: an invocation that passed `--fields` used to exit 0; it now fails with `unknown flag`.

## 2.0.8 - 2026-07-29

### Added
- **Remote API metadata updates** — the command tree now updates without a CLI release. New API operations reach you as soon as they are published: the CLI checks a small manifest in the background (at most once every 24h), downloads a new spec only when one is on offer, and verifies it (sha256, size caps, canonical revision) before adopting it. Every failure is silent and non-fatal — the CLI keeps whatever spec it already had, and a corrupt cache falls back to the copy embedded in the binary.
- `shoplazza update` now refreshes the metadata as well as the binary. The two halves are independent: a missing or failing `npm` still refreshes metadata, and `--check` stays read-only. The response reports `meta_updated` and `meta_revision`.
- `shoplazza doctor check` reports where the active spec came from: `source=embedded|cached`, its revision, and when the last check completed.
- Two env knobs: `SHOPLAZZA_CLI_NO_META_UPDATE` disables metadata refreshes entirely; `SHOPLAZZA_CLI_META_ORIGIN` points them at a non-default environment.

### Changed
- `doctor check` no longer reports things that are not broken. Directories created on first use are not a finding, and `auth_locks_dirs` now fails only when a write would actually fail — including the case it used to miss, where the config directory itself refuses writes and so the lazy creation cannot succeed either.
- Module path is now `github.com/Shoplazza/shoplazza-cli/v2`. Affects code importing these packages, not CLI usage.
- Embedded API spec regenerated.

### Removed
- The `migration_residue` check in `doctor`. One of its two branches repeated what `config_version` already reports; the other flagged a leftover v1 `auth.json` — a file that stops nothing — and dragged the overall verdict to `ok: false` for it.

## 2.0.7 - 2026-07-10

### Added
- **Multi-tenant profiles** — persisted per-store execution contexts. One logged-in account can manage many stores and switch between them without re-authenticating. New `shoplazza profile` command group: `add`, `list`, `show`, `use` (with a `--previous` toggle), `update`, `rename`, `remove`. Select a profile per invocation with `--profile` or `SHOPLAZZA_CLI_PROFILE`; resolution order is flag → env → current profile.
- **Per-profile scope subsets** — `profile add --scope` / `auth login --scope` mint a store token limited to a subset of the account's granted scopes (validated server-side).
- `auth status` now reports the current profile, store, scopes, and token status (`valid`/`expired`/`absent`); `doctor` gains config-version and profile-directory checks; shell completion for `--profile` and `profile use --name`.

### Changed
- **Store context is now a profile, not a single global store.** `auth login -s <store>` and `auth store use` create or switch the active profile automatically (re-login keeps existing profiles; switching accounts clears the old account's profiles). `app`, `checkout`, and `theme-extension` commands resolve their store through the current profile; `theme-extension -s <domain>` still works ad-hoc (ephemeral, non-persisted) for a store without a profile.
- Credentials and config moved to a v2 layout (namespaced keychain keys + per-profile metadata). **Existing installs migrate automatically on first run** — v1 files are preserved and a `config.json.v1.bak` backup is written.

### Removed
- The v1 single-store config fields (`store_domain`, `current_account`), superseded by profiles (handled transparently by the auto-migration).

### Fixed
- **First store command after a fresh login no longer fails with `no UAT available`** — login now persists the account token under the keychain key the profile execution path reads (as well as the legacy key the older store/app flows read), so `login → any store command` works end-to-end.

## 2.0.6 - 2026-07-07

### Changed
- **`auth login --domain app`** now expands to the app-extension development scopes — `read_themes write_themes` (plus `read_shop`, which the themes module implies for theme previews) — covering themes, checkout, and theme-extension uploads. Previously it granted the app template's install scopes (`read_customer write_cart_transform`).

### Fixed
- **Partner token no longer dropped by routine logins** — a store-scoped or `--uat` login of the same account carries no partner token, but it used to wipe the stored one, forcing an interactive re-login for every `app` command. It is now preserved for the same account and cleared only on an account switch or explicit logout.

## 2.0.5 - 2026-07-03

### Added
- **`auth login --domain app`** — expands to the app template's default install scopes (`read_customer write_cart_transform`), so you can authorize a test store with exactly what a scaffolded app requests without spelling the scopes out. Complements the existing API-module domains (`products`, `orders`, …).

### Fixed
- **Windows login/keychain failure** — resource-scoped tokens (`store:<domain>`, `app:<clientID>`) were written to files whose names kept the `:`, which is illegal in Windows filenames; login/store selection failed with `keychain Set: rename: … The parameter is incorrect.`. The `:` is now sanitized to `_`, so the on-disk name is valid on all platforms. (Existing entries on macOS/Linux are re-created on next login.)

## 2.0.4 - 2026-07-03

### Added
- **`app deploy` v1 extension compatibility** — recognizes legacy `extension.config.json` extensions, handles the nested `theme-app/` theme layout, warns when an extension's config names a different app than the deploy target, and migrates v1 configs to `shoplazza.extension.toml` on deploy (marking the old JSON deprecated rather than deleting it).
- `app config link` now auto-activates the linked config — no separate `app config use` step needed.
- Analytics endpoints gain a `filter_crawler_type` param to exclude known bot/crawler traffic from statistics (`no_filter_crawler` default / `official_crawler`).

### Changed
- `theme-extension connect` no longer needs `--partner`: it derives the app's partner from `--client-id` (consistent with `theme-extension release` and `app config link`). The `--partner` flag was removed.
- `auth status` / `auth login` always include `current_store` (empty `""` when no store is selected), consistent with `granted_scopes`.
- Clearer analytics param descriptions — `begin_time`/`end_time` spell out the string Unix-timestamp format, and the `filter`/`filters` params document their operator/value rules and supported keys.

### Fixed
- `auth login --store-domain` now validates the store at login: an invalid or inaccessible store yields a clear warning and is not set as the current store, instead of surfacing later as a confusing `404 store_not_found`. Login itself still succeeds.
- `auth login` no longer prints the store warning twice (stderr summary only, not repeated in the JSON).

## 2.0.3 - 2026-06-26

Products shortcut hardening.

### Added
- **`products +tag`** — add, remove, or replace a product's tags without clobbering the others (`--add` / `--remove` / `--set`).

### Changed
- **`products +set-price` redesigned** — target by `--variant-id` (exact) or `--sku`; a SKU that matches multiple variants is refused with the candidates listed, `--all` updates every matching variant, and giving both cross-checks that they agree. The old `--product-id` was removed. Prevents the previous silent mass price update.
- `app config link` writes the template default scopes (`read_customer write_cart_transform`) when neither the Dashboard nor the config supplies any (matching `app init`).
- Removed the redundant `products collections +create` shortcut — the generated `products collections create` already accepts `product_ids` inline.

### Fixed
- **`products +search` / `+count` filters** — `--published` sends the correct `published`/`unpublished`/`any` enum (`true`/`false` accepted as aliases, invalid values error); `+search --vendor` uses the correct `vendors` param; removed flags the endpoints don't support (`+search --tags`, `+count --vendor`), which were previously ignored silently.

### Notes
- `products +stock`: verified against staging that the inventory API only adds and cannot reduce stock, so `--set` correctly refuses a decrease. Behavior unchanged.

## 2.0.2 - 2026-06-18

### Added
- **Automatic update check** — the CLI checks npm for a newer version in the background and notes it on stderr; `shoplazza update` now checks first, shows live progress, and reports the before/after version. Skipped in CI.
- Version output now includes the build date.

### Changed
- Checkout build toolchain: replaced the deprecated `jscodeshift` dependency with `acorn` + `magic-string` in the HTML-inline step (smaller install, fewer transitive deps); bundle output verified unchanged via golden tests.

### Fixed
- `auth status` always shows `granted_scopes` (`[]` when empty) instead of omitting the field.
- `discounts +rebate` rejects combining `--target order` with product-scope flags locally, with a clear error instead of an opaque server 422.
- Shortcut commands reject stray positional args (catching space-separated-instead-of-comma mistakes) with a helpful hint.

## 2.0.1 - 2026-06-12

Maintenance release (packaging); no functional changes.

## 2.0.0 - 2026-06-12

First public release of the v2 CLI — a full rewrite in Go (the previous v1 was JavaScript).

### Added
- **Full OpenAPI command coverage** — every Shoplazza Open Platform REST endpoint now has a matching CLI command, generated from OpenAPI metadata (products, discounts, orders, customers, billing, shop, themes, webhook, …).
- **Three-layer command system** — shortcuts (`+…`, human/AI-friendly) → API commands (1:1 with endpoints) → raw `api rest` calls for full coverage.
- **20+ shortcut commands** for high-frequency operations — e.g. products `+search`/`+publish`, discounts `+rebate`/`+flashsale`/`+percent-code`/`+bxgy-code`, orders `+ship`/`+refund`/`+update-tracking`.
- **Schema introspection** (`schema`) — inspect any service's methods, parameters, required scopes, and response shape.
- **OAuth login** with OS-native keychain credential storage and automatic token refresh; non-interactive UAT login for CI.
- **`checkout build` / `checkout dev`** — build and hot-reload checkout extensions with a bundled Vite/Node toolchain.

### Upgraded — developer workflow commands
- **App lifecycle** — `app init`, `app dev` (dev server + HMR), `app deploy`, `app extension create` (checkout / theme / function), `app function compile/release/list`, `app versions`, `app config`.
- **Theme development** — `themes init`, `themes serve` (live reload), `pull`, `push`, `package`, `share`.

### Notes
- **Node.js >= 14.18.0** is required for `checkout build` / `checkout dev` (the CLI shells out to Node); both detect Node and fail with a clear hint otherwise.
- The npm package downloads the prebuilt binary for your platform on install. To build from source, use `make install` (Go 1.24+).
