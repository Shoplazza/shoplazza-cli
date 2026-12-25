# shop pages & redirects — custom pages, URL redirect rules

## Pages (custom storefront pages: About Us, policies, brand story)

Content pages, **not** theme/template editing.

```bash
shop pages list         --page-size 10                  # page_size optional (default 10, ≥1)
shop pages get          --page-id <id>
shop pages count        --title …                     # optional title filter
shop pages search       --url /pages/about-us         # url REQUIRED
shop pages batch-get    --data '{"ids":[1,2,3]}'
shop pages create       --data '{"page":{"title":"关于我们","content":"…"}}'
shop pages update       --page-id <id> --data '{"page":{"title":"…"}}'
shop pages delete       --page-id <id>                     # --dry-run first
shop pages batch-delete --data '{"ids":[1,2,3]}'                     # ALWAYS --dry-run + restate count
```

Body (`page` wrapper object): `title` **required on create** — the only required field; optional
`content` (HTML), `url` (with the prefix: `/pages/about-us`; a bare `about-us` is replaced by
a path made from the title), `meta_title` (saved only with `independent_seo: true`, otherwise
it is the title), `meta_keywords` (array), `meta_description`. On create, send title +
whatever content the user gave — **do not fabricate SEO fields or a URL handle**.
`pages update` takes the same fields; send only what changes, omitted ones are kept.

## Redirects (301-style URL rules)

```bash
shop redirects list
shop redirects get    --redirect-id <id>
shop redirects search --data '{"from_url":"/old-sale"}'              # from_url REQUIRED, POST
shop redirects create --data '{"redirect":{"from_url":"/old-sale","redirect_url":"/new-sale","status":"open"}}'
shop redirects update --redirect-id <id> --data '{"redirect":{"redirect_url":"…"}}'
shop redirects delete --redirect-id <id>                         # --dry-run first
```

- Body (`redirect` wrapper object): `from_url`, `redirect_url`, `status` — **all three
  required on create**; on update send only what changes, omitted ones are kept.
- Direction: `from_url` = the OLD path being redirected, `redirect_url` = the NEW
  destination. Don't swap them.
- `status`: `open` (active) or `close` (off); 301 / permanent is not a status.

## Boundaries

- 页面装修 / 模板 / theme sections → `themes` module, not `shop pages`.
- Blog posts → [blogs-articles.md](blogs-articles.md).
