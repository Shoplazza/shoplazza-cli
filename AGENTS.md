# AGENTS.md — machine-consumer contract

This file is the contract for AI agents (and any program) that drive the
shoplazza CLI and parse its output. Humans want prose; agents want a stable,
parseable shape. This document pins that shape.

## Output channels

- **stdout = data.** On success, the answer only. Never progress, warnings, or
  hints. Safe to pipe.
- **stderr = everything else.** Progress bars, warnings, hints, and the error
  envelope. Never mix into stdout.

Keeping them separate is what lets `... | jq` and NDJSON streaming work.

## Success envelope

`--format json` (the default when stdout is not a terminal) wraps every API success as:

```json
{ "ok": true, "data": <payload> }
```

Branch on `.ok`. Read the payload from `.data`. `pretty` / `table` / `ndjson`
render the raw payload **without** the envelope — use `json` when you need to
branch programmatically.

## Error envelope

Errors are written to **stderr** as:

```json
{
  "ok": false,
  "error": {
    "type": "validation",
    "subtype": "unknown_flag",
    "message": "unknown flag: --bogus",
    "hint": "run the command with --help to list valid flags"
  }
}
```

- **`type`** — coarse class. Pairs 1:1 with the exit code (see below). Branch on
  this first.
- **`subtype`** — stable, machine-branchable id within a `type` (e.g.
  `unknown_command`, `unknown_flag`, `missing_required_flag`,
  `invalid_flag_value`, `invalid_argument`). Recover on this, not on `message`.
  Spec leaves add five, with `param` set to the (first) key or field:
  `unknown_param` (a `--params` key the command does not declare),
  `misplaced_param` (a `--params` key that is a body field: move it into
  `--data`; or a top-level `--data` key that is a path / query parameter:
  pass it as its flag), `missing_required_param` (required path / query
  parameters absent, empty or left as a placeholder such as `<id>`; all listed
  in one error), `unknown_field` (a `--data` field the command's body does not
  declare, at any depth; `param` is its path, such as
  `product.variants[0].pricee`, and all are listed in one error) and
  `missing_required_field` (a required body field is absent from `--data`, at
  the top or inside an object or array item that was sent; `param` is its
  path, such as `product.images[0].src`, and all are listed in one error).
  `invalid_token` (type `auth`): the store rejected the access token; log in
  again. `missing_scope` (type `auth`): the token lacks the scopes in
  `error.required_scopes`.
  `jq_failed_after_request`: the request was sent and succeeded, but `-q` failed
  on its response. The whole `{ok,data}` response is on stdout and `detail`
  names the request (shortcuts that send several requests leave it empty). Do
  not resend the request; fix `-q` or read stdout.
- **`param`** — the offending flag/parameter name, when known.
- **`message` / `hint`** — human text and a next step. Never parse `message`.
- **`code` / `detail`** — server business code and HTTP context (`status_code`,
  `request_id`, `method`, `path`), present on api/auth errors.

Even cobra usage errors (unknown command / flag, missing required flag, bad
argument) come through this envelope — stderr is parseable JSON unless the
format is `pretty` / `table` and stderr is a terminal.

## Exit codes

| code | type         | meaning                          |
|------|--------------|----------------------------------|
| 0    | —            | success                          |
| 1    | `api`        | API / generic error              |
| 2    | `validation` | invalid flag or argument         |
| 3    | `auth`       | unauthenticated / token expired  |
| 4    | `network`    | network unreachable / timeout    |
| 5    | `internal`   | unexpected internal error        |

## `_notice` (staleness)

json envelopes (success, error and `--dry-run`) may carry a top-level `_notice`
when the CLI or its Agent Skills are stale:

```json
{ "ok": true, "data": {...},
  "_notice": {
    "update": { "current": "2.0.9", "latest": "2.1.0", "message": "..." },
    "skills": { "installed": false, "message": "..." }
  } }
```

It is never inside `data`. When a successful command's output carries no envelope
(`--jq`, `pretty`/`table`/`ndjson`/`csv`, local commands such as `auth status`),
`update.message` goes to stderr as one line instead, and stdout stays the same:

```
⚡ shoplazza-cli 2.1.0 is available (current 2.0.9) — run 'shoplazza update'
```

## Streaming large lists

Use `--format ndjson` for large list reads: one compact JSON record per line,
so the result doesn't inflate into one giant array that overflows a tool-result
limit. The `{ok,data}` envelope is dropped in this mode — you get the records
directly, without `cursor` / `has_more`; page through a list with `json`.

## Environment opt-outs

| var                        | effect                                  |
|----------------------------|-----------------------------------------|
| `SHOPLAZZA_CLI_NO_NOTICE=1`| suppress `_notice` and its stderr line (a terminal still shows the line) |
| `SHOPLAZZA_CLI_SKIP_SKILLS=1`| skip the post-update skills refresh    |
| `NO_COLOR`                 | disable ANSI color (also off when non-TTY)|

## Safety

Before any write, run with `--dry-run` to print the request without sending it.
See the `shoplazza-common` skill for the full safety protocol and the three
command tiers (shortcuts → spec leaves → `api rest`).
