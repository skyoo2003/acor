# Migrate from V1

A user with a collection written by an old acor release previews the upgrade to the current storage format, runs it, and can return to the old data if they kept it.

## Sub-features

- `mig-before` reads old data that has not been converted, and refuses writes to it.
- `mig-dry-run` previews without changing data.
- `mig-run` converts the collection and keeps its keywords.
- `mig-rollback` returns to the kept old data.
- `mig-guard` refuses a collection that is already current.

## How to get to it (user POV)

- `acor -name <name> -dry-run migrate`
- `acor -name <name> [-keep-old-keys] migrate`
- `acor -name <name> -force migrate-rollback`

## Driving it with verify.sh

Preconditions:

- Baseline. Seed with `$V seed-v1 old`.

- **Keys before.** `$V redis mig-before keys '{old}*'` lists seven keys and no `{old}:trie`.
- **Read the old data.** `$V acor mig-find-v1 -name old find ushers` prints `{"matches":["she","he"]}`, and `$V acor mig-schema-v1 -name old schema-version` prints `{"schema_version":1}`.
- **Refuse writes.** `$V acor mig-add-v1 -name old add his` prints `V1 collections are read-only; migrate with MigrateV1ToV2`, exit 1.
- **Preview.** `$V acor mig-dry-run -name old -dry-run migrate` should print `"status":"dry-run"` and `"keywords":2`, exit 0.
- **Preview changed nothing.** `$V redis mig-after-dry keys '{old}*'` should list the same seven keys.
- **Migrate.** `$V acor mig-run -name old -keep-old-keys migrate` should print `"status":"success"` and `"keywords":2`, exit 0.
- **Keywords survived.** `$V acor mig-find -name old find ushers` should print `{"matches":["she","he"]}`.
- **Roll back needs consent.** `$V acor mig-rollback-refused -name old migrate-rollback` names `-force` on stderr, exit 2.
- **Roll back.** `$V acor mig-rollback -name old -force migrate-rollback` prints `{"status":"rolled_back"}`, and `$V redis mig-after-rollback keys '{old}*'` lists the seven original keys. `$V acor mig-find-back -name old find ushers` still prints `{"matches":["she","he"]}`.
- **Guard.** `$V acor mig-guard-seed -name current add he`, then `$V acor mig-guard -name current migrate` prints `collection is already on V2 schema`, exit 1.

## Gotchas

- `flush` after `-keep-old-keys migrate` leaves the old keys. Later commands do not show them, but another `migrate` brings those keywords back. This is documented behavior.
- Flags go before the command. `migrate --dry-run` exits 2 with `command "migrate" does not accept arguments`.
- `seed-v1` writes the old layout by hand, because no current command can. It has not been compared with data from a real old release.
