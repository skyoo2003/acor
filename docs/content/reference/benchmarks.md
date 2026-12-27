---
title: "Benchmarks"
weight: 5
---

# Benchmarks

Every performance number ACOR publishes is here, with the command that produces it.
Nothing is an estimate.

The evidence comes in two kinds:

- **Round trips** are structural — counted at the storage seam, identical on miniredis and
  on a real server, and enforced by tests on every CI run.
- **Timings** are hardware-bound. Absolute nanoseconds will not match yours. The
  reproducible quantity is the **ratio** between configurations.

## Round trips per operation

Enforced by `TestRTT*` in `pkg/acor/rtt_claims_test.go`; a change fails CI.

| Operation | V1 | V2 |
|---|---|---|
| `Find()` | 1 | 1 |
| `Find()` with `EnableCache`, warm | n/a | 0 |
| `Find()` with a `Preset` engine | n/a | 0 |
| `FindParallel()` / `FindIndexParallel()`, 63 chunks | 1 | 1 |
| `FindMany()`, 3 texts | 1 | 1 |
| `Add()`, 5-character keyword | 53 | 2 |
| `Add()`, 26-character keyword | 507 | 2 |

V1 `Add()` figures come from the old write code, which only the tests still contain. V1 has
been read-only since `v1.5.0`.

Both schemas read in one round trip: V1 issues one `SMEMBERS`, V2 one `HGET` of
its keyword list. V1's cost is on **writes**, where it walks the trie node by node — so
it grows with the length of the keyword being added, not with the dictionary.

Multi-scan reads cost the same as one `Find()`, and do not grow with chunk count or batch
size: the automaton is loaded once per call and every chunk or text is scanned against
that snapshot. Before `v1.5.0` each chunk loaded its own, so a 63-chunk text issued 63
reads.

```sh
go test -run RTT ./pkg/acor

# The same counts against a real server, which is what makes them structural
ACOR_INTEGRATION_ADDR=localhost:6379 go test -run RTT ./pkg/acor
```

## Timings

Apple M4, `darwin/arm64`, Go 1.26, Redis 8 on loopback, `-benchtime=200x`. This produces
the tables below in about 20 seconds:

```sh
redis-server --port 6379 --save "" --daemonize yes
ACOR_INTEGRATION_ADDR=localhost:6379 \
  go test -bench RealServer -benchmem -benchtime=200x -run '^$' ./pkg/acor
```

`make bench` runs the full sweep including the miniredis benchmarks — several minutes, and
its timings are not published (see [Caveats](#caveats)).

The Find tables are the median of three such runs on a laptop that was doing other work,
so their absolute times run high. The Add and bulk load tables are older, from an idle one.

### Find, 1000 keywords

| Configuration | ns/op | B/op | allocs/op | vs V1 |
|---|---|---|---|---|
| V1 | 370,914 | 38,999 | 1,065 | baseline |
| V2, no cache | 263,535 | 18,582 | 26 | ~1.4x faster |
| V2 + `EnableCache`, warm | 13,942 | 4,803 | 17 | ~27x faster |
| `PresetBalanced` | 4,110 | 2,048 | 4 | **~90x faster** |

### Find, 100 keywords

| Configuration | ns/op | B/op | allocs/op | vs V1 |
|---|---|---|---|---|
| V1 | 240,195 | 8,001 | 158 | baseline |
| V2, no cache | 183,819 | 4,033 | 14 | ~1.3x faster |
| V2 + `EnableCache`, warm | 5,787 | 2,489 | 5 | ~42x faster |
| `PresetBalanced` | 4,112 | 2,048 | 4 | ~58x faster |

At 100 keywords V1 and V2 are close enough that the winner can change between runs; the
1000-keyword gap is stable.

### Find, 10,000 keywords

V1 is left out because seeding it takes minutes.

| Configuration | ns/op | B/op | allocs/op |
|---|---|---|---|
| V2, no cache | 581,786 | 170,405 | 139 |
| V2 + `EnableCache`, warm | 170,270 | 31,587 | 130 |
| `PresetBalanced` | 4,354 | 2,048 | 4 |

The `EnableCache` rows include the one load that fills the cache, spread over 200
iterations. Every later read costs about what a preset read does.

### Add

| Configuration | ns/op | vs V1 |
|---|---|---|
| V1 | 4,956,892 | baseline |
| V2 | 353,149 | **~14x faster** |

The V1 row is historical: `Add` on V1 now returns `ErrV1ReadOnly`.

### Bulk load, `AddMany`

`AddMany` plans the whole batch in one pass and commits it in a single transaction, so it
costs two round trips regardless of batch size. One sample on the setup above:

| Keywords | ns/op | B/op | allocs/op |
|---|---|---|---|
| 100 | 422,665 | 199,850 | 1,079 |
| 1,000 | 2,958,026 | 1,668,568 | 8,816 |

Reproduce with `ACOR_INTEGRATION_ADDR=localhost:6379 make bench-module`.

### Run-to-run variance

The `ns/op` columns are one run. Repeat runs on the same idle laptop moved every absolute
number by 20-25% while the ratios held to within about 15% — which is why ratios are
stated approximately and raw numbers are labelled a sample. Absolute figures differing
from ours is expected; *ratios* differing substantially is worth an issue.

## What the numbers mean

**V2 without caching is about level with V1 at 100 keywords and faster at 1000.** Both
cost one trip and fetch only the keyword list, which V1 receives as one reply element per
keyword and V2 as a single string. Both memoize the automaton, so an unchanged collection
is not parsed again between reads.

**The large read speedups come from caching, not from the schema.** 27x to 90x belongs to
`EnableCache` and the `Preset` engines. Choosing V2 alone does not deliver them.

**V2's unambiguous win is writes** — ~14x on `Add()`, and it is the only schema supporting
caching or preset engines at all. Use `AddMany` rather than a loop over `Add`: in the
sample above, 1,000 keywords cost 3.0 ms instead of the ~350 ms the same writes cost one
at a time.

Practical reading: choose V2, and enable `EnableCache` or a `Preset` if reads dominate. V2
with neither is the one configuration these numbers do not recommend.

## Caveats

- Loopback Redis has almost no network latency. Over a real network both schemas still pay
  one round trip on `Find()`, so the gap between them narrows, and V1's per-node `Add()` cost grows with the added latency.
- These figures compare ACOR configurations against each other, not against other
  Aho-Corasick implementations. A single process with a static dictionary is better served
  by an in-memory library; ACOR earns its cost when several instances share one dictionary
  that changes at runtime.
- Every other benchmark in the repository runs on miniredis, an in-process emulator with
  no round-trip cost. Those exist for regression detection and are deliberately not
  published here.
