# acor verification map

The maintained source for verifying the acor CLI. Read this, then the file for the feature you changed.

## Baseline preconditions

- `VERIFY_RUN_ID` and `V` are set as in [SKILL.md](../SKILL.md), `$V up` succeeded, and `$V doctor` prints `ok`.
- Each file uses its own collection name and starts from an empty one. To repeat a file, use a new run.

## Driving conventions

- Commands are literal; run them from the repo root, in order.
- Results are what acor prints. Array order in `matches` for `find` is scan order; do not rely on the order of `suggest` or `keys`.

## Proof and skip reporting

- Follow Evidence in SKILL.md. Cite transcript paths with the sub-feature id.
- Report an unreachable path with the attempted command and the unmet precondition. Another entry point passing does not cover it.

## Feature entry contract

An H1, one paragraph, then four H2s in order: `Sub-features`, `How to get to it (user POV)`, `Driving it with verify.sh`, `Gotchas`. No implementation details.

## Features

- [Manage keywords](./manage-keywords.md): add, remove, batches, info, flush.
- [Match text](./match-text.md): every find variant, suggest, parallel, cache and presets.
- [Versioned dictionaries](./versioned-dictionary.md): V3 replace, list, diff, copy, prune.
- [Migrate from V1](./migrate-schema.md): preview, migrate, roll back. **Fails today**; see its gotchas.
