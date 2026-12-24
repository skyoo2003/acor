# Match text

A user scans text for every keyword in a collection, choosing the shape of the answer, and can look keywords up by prefix. Large text can be scanned in parallel, with a local cache or engine.

## Sub-features

- `match-find`, `match-index`, `match-set`, `match-spans`, `match-contains` give the five answer shapes.
- `match-leftmost` picks non-overlapping whole words.
- `match-stdin` reads the text from stdin.
- `match-parallel` scans arguments or stdin in chunks.
- `match-local` gives the same answers through `-cache` and each `-preset`.
- `match-suggest` completes a prefix.

## How to get to it (user POV)

- `acor find|find-index|find-set|find-matches|contains <text>`, or `-` for stdin
- `acor find-parallel|find-index-parallel <text>`, or `-` for stdin
- `acor suggest|suggest-index <prefix>`
- Global flags `-cache`, `-preset speed|balanced|memory-efficient`, `-match-kind`, `-whole-word`

## Driving it with verify.sh

Preconditions:

- Baseline. Seed with `$V acor match-seed -name mt add-many he she his hers`.

- **Every occurrence.** `$V acor match-find -name mt find "ushers he"` prints `{"matches":["she","he","hers","he"]}`.
- **Start offsets.** `$V acor match-index -name mt find-index "ushers he"` prints `{"matches":{"he":[2,7],"hers":[2],"she":[1]}}`.
- **Distinct.** `$V acor match-set -name mt find-set "ushers he"` prints `{"matches":["she","he","hers"]}`.
- **Spans.** `$V acor match-spans -name mt find-matches "ushers he"` includes `{"keyword":"hers","start":2,"end":6}`; four matches.
- **Whole words.** `$V acor match-leftmost -name mt -match-kind leftmost-longest -whole-word find-matches "ushers he"` returns only `{"keyword":"he","start":7,"end":9}`.
- **Hit and miss.** `$V acor match-hit -name mt contains ushers` prints `{"contains":true}`; `$V acor match-miss -name mt find zzz` prints `{"matches":[]}`, exit 0.
- **Stdin.** `for c in find find-index find-set find-matches contains; do printf 'ushers he' | $V acor -i match-stdin-$c -name mt $c -; done` prints the same five answers as the arguments above.
- **Parallel.** `printf 'ushers he\nhis' | $V acor -i match-parallel -name mt -workers 2 -chunk-size 8 -overlap 4 -boundary line find-index-parallel -` prints `{"matches":{"he":[2,7],"hers":[2],"his":[10],"she":[1]}}`: offsets are into the whole text, not the chunk.
- **Long keyword across chunks.** `K=$(printf 'k%.0s' {1..60})`, `$V acor match-long-seed -name mtlong add "$K"`, then `T=$(printf 'z%.0s' {1..945})$K$(printf 'z%.0s' {1..970})` and `$V acor match-long -name mtlong find-index-parallel "$T"` reports the keyword at `945`.
- **Cache.** `$V acor match-cache -name mt -cache find "ushers he"` equals the plain `find`.
- **Presets.** `for p in speed balanced memory-efficient; do $V acor match-$p -name mt -preset $p find "ushers he"; done` equals the plain `find` three times.
- **Suggest.** `$V acor match-suggest -name mt suggest h` returns `he`, `his`, `hers`.
- **Suggest under a preset.** `$V acor match-suggest-preset -name mt -preset balanced suggest h` prints `"suggest" is unavailable in preset mode`, exit 2.

## Gotchas

- `find` and `find-set` look alike until a keyword occurs twice. Keep the trailing `he` in the input.
- Offsets count runes, not bytes. Use non-ASCII text when a change touches offsets.
- `-whole-word` drops nearly every match in text without spaces, such as Korean or Japanese. That is documented behavior.
- `find-parallel` returns each keyword once; use `find-index-parallel` to check occurrences.
- Each CLI call is a new process, so these runs prove cached answers are correct, not that a cache was reused or invalidated.
