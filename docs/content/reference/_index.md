---
title: "Reference"
description: "Public API, storage schemas, and measurements."
weight: 3
---

# Reference

- [API Reference](api/) — constructors, matching, batch, parallel, and the option types
- [Compatibility](compatibility/) — what the `v1` line promises, and what it excludes
- [Schema V2](schema-v2/) — the current storage layout
- [Schema V1](schema-v1/) — deprecated, read-only
- [Versioned dictionaries (V3)](versioned/) — leased snapshots, expected-version writes, cutover
- [Bounded text processing](text-processing/) — `Scan`, `MaskText`, `ReplaceText` over source positions

## Measurements

- [Benchmarks](benchmarks/) — round trips and timings, with the commands that produce them
- [V3 performance report](versioned-performance/) — the archived R1 million-keyword baseline
- [R2/R3 verification](r2-r3-performance/) — incremental download, engine memory, bounded APIs
- [V3 single-engine benchmark](v3-single-engine-20260915/) — current Redis measurements after overlay removal
- [V3 delta-search dashboard](versioned-delta-dashboard/) — final Redis/Valkey p95 and release-gate results
