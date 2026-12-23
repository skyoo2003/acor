# Migrate from V1

A user with a collection written by an old acor release previews the upgrade to the current storage format, runs it, and can return to the old data if they kept it.

## Sub-features

- `mig-dry-run` previews without changing data.
- `mig-run` converts the collection and keeps its keywords.
- `mig-rollback` returns to the kept old data.
- `mig-guard` refuses a collection that is already current.

## How to get to it (user POV)

- `acor -name <name> -dry-run migrate`
- `acor -name <name> [-keep-old-keys] migrate`
- `acor -name <name> migrate-rollback`

## Driving it with verify.sh

Preconditions:

- Baseline. Seed with `$V seed-v1 old`. Run no other acor command on `old` before the first bullet.

- **Keys before.** `$V redis mig-before keys '{old}*'` lists seven keys and no `{old}:trie`.
- **Preview.** `$V acor mig-dry-run -name old -dry-run migrate` should print `"status":"dry-run"` and `"keywords":2`, exit 0.
- **Preview changed nothing.** `$V redis mig-after-dry keys '{old}*'` should list the same seven keys.
- **Migrate.** `$V acor mig-run -name old -keep-old-keys migrate` should print `"status":"success"` and `"keywords":2`, exit 0.
- **Keywords survived.** `$V acor mig-find -name old find ushers` should print `{"matches":["she","he"]}`.
- **Roll back.** `$V acor mig-rollback -name old migrate-rollback` prints `{"status":"rolled_back"}`, and `$V redis mig-after-rollback keys '{old}*'` lists the seven original keys.
- **Guard.** `$V acor mig-guard-seed -name current add he`, then `$V acor mig-guard -name current migrate` prints `collection is already on V2 schema`, exit 1.

## Gotchas

- **Known failure at 14025bd.** Preview and Migrate exit 1 with `collection is already on V2 schema`, `{old}:trie` appears after the preview, and `find` returns no matches. Any acor command that connects creates an empty current-format collection next to the old data, and `migrate` then takes that as already migrated. Report these bullets as failed until it is fixed; do not delete `{old}:trie` or call the library to get past it.
- The old data is not lost: Roll back restores the seven keys, but the next acor command hides them again.
- Flags go before the command. `migrate --dry-run`, as the V1 schema docs page shows it, exits 2 with `command "migrate" does not accept arguments`.
- `seed-v1` writes the old layout by hand, because no current command can. It has not been compared with data from a real old release.
