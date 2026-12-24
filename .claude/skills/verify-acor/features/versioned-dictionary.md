# Versioned dictionaries

A user publishes a whole keyword list as one atomic version, guarded by the version they last saw, then pages through it, compares it with a candidate list, copies an existing collection into it, and prunes old versions.

## Sub-features

- `dict-status` reports the active version.
- `dict-replace` publishes a list when the expected version matches.
- `dict-conflict` refuses a stale version.
- `dict-list` pages with a cursor.
- `dict-find` searches text with the dictionary.
- `dict-diff` compares without writing.
- `dict-copy` imports a normal collection.
- `dict-empty` needs explicit consent to publish nothing.
- `dict-prune` removes expired versions.
- `dict-usage` explains itself and refuses options that do not apply.

## How to get to it (user POV)

- `acor -name <name> dictionary status|replace|list|diff|copy-v2|prune`; `replace` and `diff` read a JSON string array on stdin.
- `acor -name <name> dictionary find <text>`, or `-` for stdin

## Driving it with verify.sh

Preconditions:

- Baseline. Collection `dict` is unused.
- Run the bullets in one shell call, because `OLD`, `CUR` and `CURSOR` carry over.

- **Status.** `OLD=$($V acor dict-status -name dict dictionary status | jq -r .ActiveVersion)` sets `OLD` to a `<hex>.<hex>` token.
- **Replace.** `printf '["한국","hello","Zed"]' | $V acor -i dict-replace -name dict dictionary replace --expected-version "$OLD"` prints `"Added":3,"Removed":0` and a new `Version`.
- **Stale version.** `printf '["x"]' | $V acor -i dict-conflict -name dict dictionary replace --expected-version "$OLD"` prints `concurrency conflict - please retry` on stderr and nothing on stdout, exit 1.
- **Find.** `$V acor dict-find -name dict dictionary find "say HELLO 한국"` prints `{"matches":[{"keyword":"hello","start":4,"end":9},{"keyword":"한국","start":10,"end":12}]}`; `printf 'zzz' | $V acor -i dict-find-miss -name dict dictionary find -` prints `{"matches":[]}`.
- **First page.** `CURSOR=$($V acor dict-list-1 -name dict dictionary list --limit 1 | jq -r .NextCursor)` sets a non-empty cursor; the transcript has one keyword.
- **Next page.** `$V acor dict-list-2 -name dict dictionary list --limit 1 --cursor "$CURSOR"` shows a different keyword and the same `Version`.
- **Diff.** `printf '["hello","new"]' | $V acor -i dict-diff -name dict dictionary diff` shows `Added` `new`, `Removed` `zed` and `한국`, `Retained` `hello`.
- **Seed a source.** `$V acor dict-copy-seed -name dictsrc add-many he she` adds two keywords.
- **Copy.** `CUR=$($V acor dict-status-2 -name dict dictionary status | jq -r .ActiveVersion)`, then `$V acor dict-copy -name dict dictionary copy-v2 --source dictsrc --expected-version "$CUR"` prints `"Count":2` and `"Added":2,"Removed":3`.
- **Read back.** `$V acor dict-list-all -name dict dictionary list` holds exactly `he` and `she`.
- **Refuse empty.** `CUR=$($V acor dict-status-3 -name dict dictionary status | jq -r .ActiveVersion)`, then `printf '[]' | $V acor -i dict-empty-refused -name dict dictionary replace --expected-version "$CUR"` prints `empty replacement requires --allow-empty`, exit 2.
- **Allow empty.** `printf '[]' | $V acor -i dict-empty -name dict dictionary replace --expected-version "$CUR" --allow-empty` prints `"Added":0,"Removed":2`.
- **Prune.** `$V acor dict-prune -name dict dictionary prune` prints `{"Generations":0,"Chunks":0}`.
- **Help.** `$V acor dict-help -name dict dictionary -h` lists the subcommands and `$V acor dict-help-list -name dict dictionary list -h` only the options of `list`, both exit 0.
- **Option that does not apply.** `$V acor dict-bad-option -name dict dictionary status --cursor abc` and `$V acor dict-bad-global -name dict -cache dictionary status` both exit 2.
- **Proof.** `$V acor dict-final -name dict dictionary list` prints `"Keywords":[]`.

## Gotchas

- Output keys are Go-style (`ActiveVersion`), unlike the snake_case of other commands.
- Keywords are lowercased unless the collection was first opened with `--case-sensitive`. That choice is permanent: a different one later fails with `collection case policy mismatch`.
- `find` and `info` do not read versioned dictionaries. `acor -name dict find hello` looks at a separate, normal collection called `dict`, creates it, and returns no matches. Use `dictionary find`.
- Prune keeps recently replaced versions, so 0 right after a replace is expected. This recipe proves the command runs, not that it deletes.
