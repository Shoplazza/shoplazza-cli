# shop languages — store locales (多语言)

A store language is a locale merchants can enable for storefront visitors and publish to
one or more markets. The standard rollout is a **three-step flow**: add → enable →
publish.

## Flow

```bash
# 0. Find the exact code (e.g. ja-JP, case-sensitive) — add SILENTLY DROPS codes it does not know
shop languages supported --jq '.data.languages'

# 1. Add (newly added languages are DISABLED by default)
shop languages add --data '{"codes":["ja-JP"]}'

# 2. Enable (make it visible to storefront visitors)
shop languages enable --language-code ja-JP

# 3. Publish to markets — FULL REPLACEMENT of the market relations. The body you send
#    becomes the language's ENTIRE relation set: anything you omit is UNPUBLISHED.
#    So: merge the language's CURRENT market ids with the new one — never send only
#    the new market. The runnable merge pattern:
MIDS=$(shop languages list --jq '[.data.languages[] | select(.code=="ja-JP") | .markets[]?.id] + ["<new-mid>"]')
shop languages publish --language-code ja-JP --data "{\"market_ids\":$MIDS}" --dry-run
# then restate which markets the language ends up in, and wait for the user's go-ahead
```

**Publish is a destructive-capable write**: sending only the new market silently unpublishes
the language everywhere else (`market_ids: []` removes ALL relations). Always `--dry-run` +
restate which markets the language will end up in, and wait for the user's go-ahead.

## All commands

```bash
shop languages list        # languages + enabled state + market relations
shop languages supported   # system-supported codes → .data.languages[] {code,name}
shop languages markets     # configurable markets for publishing
shop languages add     --data '{"codes":["ja-JP","ko-KR"]}'
shop languages enable  --language-code ja-JP
shop languages disable --language-code ja-JP
shop languages publish --language-code ja-JP --data '{"market_ids":[…]}'
shop languages delete  --language-code ja-JP   # --dry-run first
```

## Gotchas

- `add` **silently drops codes that are unsupported or already added**, and fails only when none is
  left — verify against `languages supported` first, then confirm with `languages list` after adding.
- Newly added languages are **disabled by default** — without `enable`, nothing shows on
  the storefront.
- `publish` is a **full replacement**: send the complete target `market_ids` list every
  time; `"market_ids": []` removes ALL market relations for that language.
- `publish` **ignores, without an error, a market whose `language_manageable` is `false`** (`languages
  markets`). A new market is like that until it has its own sub-path: ask the user, then
  `shop markets update-domain` with `"domain_type":"sub_path"`, and publish again.
- Disabling a language, or leaving out a market whose default language it is, switches that market to
  the store's default language.
- A disabled language can still be published (configured) but takes effect only once
  enabled.
- `delete` removes only the configuration; the translation corpus is retained.

## Boundaries

- Market default language → `shop markets update-default-language` (the language must
  already be published to that market) — see [markets.md](markets.md).
