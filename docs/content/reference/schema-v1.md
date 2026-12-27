---
title: "Schema V1 (Deprecated)"
weight: 3
---

# Schema V1 (Deprecated)

> **V1 is deprecated and read-only as of `v1.5.0`.** Reads, `Suggest`, and `Info` work,
> and `MigrateV1ToV2` converts a collection in place, but `Add` and `Remove` return
> `ErrV1ReadOnly`. `Flush` still works and still deletes every key — read-only refuses
> keyword writes, it does not protect the collection. V1 gains no features: preset engines
> and `EnableCache` both require V2. The read path stays for the whole `v1` line and is
> removed no earlier than `v2`.

V1 spreads one collection across many keys: three fixed keys, plus at least two per keyword.

| Key pattern | Purpose |
|-------------|---------|
| `{name}:keyword` | Set of keywords |
| `{name}:prefix` | Trie prefix edges |
| `{name}:suffix` | Trie suffix links |
| `{name}:output:{state}` | Output keywords per state |
| `{name}:node:{keyword}` | Node metadata |
| `{name}:rolledback` | Marks a rollback until the next migration or `Flush`. Do not delete it: it stops instances still open as V2 from writing |

`Find()` costs one round trip, or two when `Create` detected the schema by itself. `Add()` cost O(M×3-10) for a
keyword of length M — no longer reachable, and recorded only to explain what migration is
worth. Compare against [Schema V2](../schema-v2/#against-v1).

## Migrating

```bash
acor -name mycollection -dry-run migrate          # preview
acor -name mycollection -keep-old-keys migrate    # execute, keeping the V1 keys
acor -name mycollection -force migrate-rollback   # back to the kept V1 keys
```

Without `-keep-old-keys`, `migrate` deletes the V1 keys and there is nothing to roll back
to. `migrate-rollback` deletes every keyword added since the migration, so it refuses to run
without `-force`. Restart every other V2 instance of the collection afterwards. Until then
it finds an empty dictionary, and its `Add` returns `ErrV1ReadOnly`. An instance of v1.10.0 or
earlier must stop before the rollback, because its `Add` creates V2 keys that hide the V1 data
again.

## Which schema opens

With `SchemaVersion` unset, `Create` and every CLI command look at the stored keys:

| `{name}:trie` | `{name}:keyword` | Opens as |
|---------------|------------------|----------|
| Exists, even without keywords | Either | V2 |
| Missing | Exists | V1, read-only |
| Missing | Missing | New V2 collection |

On a collection that opens as V1, `EnableCache` fails with `ErrCacheRequiresV2` and a preset
fails with `ErrPresetRequiresV2`. Set `SchemaVersion` to `SchemaV1` or `SchemaV2` to skip the
check.

Restart long-running instances after migrating. An instance that opened the collection as V1
by this check returns `ErrAlreadyV2` from reads, `Suggest`, `Info`, and `Flush` once another
process has migrated it. That safeguard costs one extra round trip per read.

## Kept V1 keys and `Flush`

`Flush` on a V2 collection does not delete V1 keys kept by `-keep-old-keys`. They stay hidden,
but running `migrate` again while the V2 collection is empty brings the old keywords back. If
V2 has keywords, `migrate` refuses with `ErrAlreadyV2` and reports how many V1 keywords
remain; it does not merge them.
