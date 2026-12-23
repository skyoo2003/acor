# Manage keywords

A user builds a named collection of keywords, one at a time or in batches, checks its size, and empties it.

## Sub-features

- `kw-add` adds one keyword and reports whether it was new.
- `kw-remove` removes one keyword.
- `kw-batch` adds or removes many, from arguments or stdin, reporting each outcome.
- `kw-transactional` rejects a whole batch when any keyword is bad.
- `kw-info` reports size.
- `kw-flush` empties the collection.

## How to get to it (user POV)

- `acor add <keyword>`, `acor remove <keyword>`
- `acor add-many <keyword>...` and `acor remove-many <keyword>...`, or `-` for one per line on stdin
- `acor info`, `acor flush`

## Driving it with verify.sh

Preconditions:

- Baseline. Collection `kw` is unused.

- **Add.** `$V acor kw-add -name kw add he` prints `{"count":1}`.
- **Add again.** `$V acor kw-add-dup -name kw add he` prints `{"count":0}`, exit 0.
- **Batch from stdin.** `printf 'she\nhis\nhers\n\nhe\n' | $V acor -i kw-batch -name kw add-many -` lists `she`, `his`, `hers` in `added`, `he` in `skipped`, and the blank line in `failed` with `keyword cannot be empty`. Exit 0.
- **Size.** `$V acor kw-info -name kw info` prints `{"keywords":4,"nodes":10}`.
- **Transactional batch.** `$V acor kw-tx -name kw -batch-mode transactional add-many zz ""` prints `keyword cannot be empty` on stderr, exit 1.
- **Nothing was written.** `$V acor kw-tx-check -name kw contains zz` prints `{"contains":false}`.
- **Remove.** `$V acor kw-remove -name kw remove his` prints `{"count":1}`.
- **Batch remove.** `$V acor kw-remove-many -name kw remove-many she nope` lists `she` in `removed` and `nope` in `skipped`.
- **Read back.** `$V acor kw-after-remove -name kw find-set "ushers his"` prints `{"matches":["he","hers"]}`.
- **Flush.** `$V acor kw-flush -name kw flush` prints `{"status":"ok"}`.
- **Proof.** `$V acor kw-empty -name kw info` prints `{"keywords":0,"nodes":1}` and `$V redis kw-keys keys '{kw}*'` lists only `{kw}:trie`.

## Gotchas

- `best-effort` batches exit 0 even with entries in `failed`. Assert on the JSON.
- An empty collection still has one node and one key.
