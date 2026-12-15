# Preview variable placement without reading any values

Use `variables plan-local` to review **which application names would be
added or removed** and which would be visible during a build or at runtime.
It is a metadata exercise, not a way to import, set or resolve real
variables. Use only synthetic names. Don't supply an environment file,
variable values, credentials, provider paths or a production inventory.

## Try the pinned example

After [building the Go binary](GO.md#build-and-verify), run from the source
root:

```sh
"$bin" variables plan-local - \
  --sha256 a0b140e6670f4cd95b300351d264feb2fbd7d5784e9374fe83f4900c445f619b \
  < cmd/noust-go/testdata/variables.json
```

This [fixture](../cmd/noust-go/testdata/variables.json) produces:

| Result | Application variable names |
| --- | --- |
| Added | `ASSET_PATH`, `DISPLAY_NAME` |
| Removed | `OLD_SETTING` |
| Build only | `ASSET_PATH`, `COLOR_MODE` |
| Runtime, including names also visible to a build | `DISPLAY_NAME`, `LOG_STYLE` |
| Hidden from the build | `LOG_STYLE` |

`DISPLAY_NAME` follows the explicitly declared project → environment → app
field chain. The same-named server source is **not** a fallback. The
consumer defaults to both audiences even though its source has a different
audience. `COLOR_MODE` retains its previous build-only reference without
trying to resolve it again. This does **not** prove that a future deployment
would resolve it. An unused stored runtime row with no corresponding
file name is not counted as a removal.

The JSON report flags `preview_only`, `synthetic` and `metadata_only`.
`rows` names the app metadata rows the planner would need. Each `bindings`
entry gives only an application name, audience, effective source kind,
retention flag and ordered scope categories (`via`). It omits source keys,
IDs, app domains and field contents. `via: []` means no new traversal.
This is not an equality comparison of values.

## Input rules

- Supply one UTF-8 JSON document on standard input, at most 65,536 bytes.
  Use the lowercase SHA-256 of those exact bytes, including any final
  newline. The pin protects the fixture, not the authenticity or authority
  of its declarations. When changing the sample, review it and update
  the pin deliberately. Do not hash or supply real variables.
- Use `format: "noust-vars-lab-v1"`, `synthetic: true` and a canonical
  lowercase `.test` app subject. The target and inventory subjects must
  match in every domain and ID field. The inventory is a declaration,
  not login or authorization. Set `complete: true`, declare `builds`
  and all field availability flags, and give explicit arrays, even
  when empty, for `file_names`, `stored`, `shared`, `desired` and `overrides`.
- **Desired is a complete replacement**, not a patch. Use `literal` as
  a placeholder with no value, `reference` with one exact scope and
  source name, or `retain` for an unchanged prior binding. Retain is
  only valid in the desired set. The command does not parse expressions.
  An audience override wins over stored metadata, which wins over
  the default `both`. A build-only binding requires a build.
- Unknown, duplicate, differently cased, missing or null fields are
  refused. Each app set and shared scope has at most 500 names of up to
  128 ASCII bytes. The input byte limit also applies. A requested
  reference must resolve in at most six shared hops, plus an optional
  available app field. Missing sources, cycles and mismatched owners
  produce a fixed diagnostic on stderr and no partial plan.

The command only reads the supplied stream. It does not access the
process environment, a snapshot, a provider, the network or the live
application. No HTTP route or write action is enabled. See
[precedence details](../internal/varplan/README.md).

```sh
go test -race -count=1 ./internal/varplan
go test -race -count=1 -run '^Test(Variables|Database)' ./cmd/noust-go
```
