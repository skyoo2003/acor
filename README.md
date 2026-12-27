# ACOR

**Aho-Corasick for Go, with the dictionary in Redis.**

[![Current Release](https://img.shields.io/github/release/skyoo2003/acor.svg)](https://github.com/skyoo2003/acor/releases/latest)
[![CI Status](https://github.com/skyoo2003/acor/actions/workflows/ci.yaml/badge.svg)](https://github.com/skyoo2003/acor/actions/workflows/ci.yaml)
[![Docs](https://img.shields.io/badge/docs-github_pages-1b6b57)](https://skyoo2003.github.io/acor/)
[![Go Reference](https://pkg.go.dev/badge/github.com/skyoo2003/acor/pkg/acor.svg)](https://pkg.go.dev/github.com/skyoo2003/acor/pkg/acor)
[![License](https://img.shields.io/github/license/skyoo2003/acor.svg)](LICENSE)
[![Sponsor](https://img.shields.io/badge/sponsor-GitHub-pink)](https://github.com/sponsors/skyoo2003)

ACOR (**A**ho-**C**orasick **O**n **R**edis) finds many keywords in a text at once. It keeps
one dictionary in Redis or Valkey and reaches it from a Go library, a CLI, and an
experimental server module. Every application instance shares that dictionary and can update
it at runtime. With a [preset](#choosing-a-preset), each instance matches against its own
in-memory copy and reloads it from Redis when the dictionary changes.

Typical uses: content filtering, keyword extraction, intrusion detection, search
highlighting, real-time text classification.

## Highlights

- **Shared state** — every instance reads the same Redis-backed dictionary
- **Runtime updates** — Pub/Sub invalidation, with optional polling for missed messages;
  other instances catch up eventually, not instantly
- **Local reads** — with a preset, a loaded engine matches in memory with 0 round trips;
  without a preset or cache, `Find` reads Redis
- **Topologies** — standalone Redis, Sentinel, Cluster, Ring, and Valkey
- **Full matching API** — occurrences, positions, sets, streams, batches, parallel scans
  (set `AutoOverlap` so parallel scans keep keywords that cross a chunk boundary)

## Install

Requires Go 1.26+ and Redis 4.0+ or Valkey 7.2+. V3 dictionaries need Redis 5.0+.

```sh
go get github.com/skyoo2003/acor/pkg/acor@latest
```

## Quick start

Start Redis locally, then:

<!-- doccheck -->
```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/skyoo2003/acor/pkg/acor"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ac, err := acor.CreateContext(ctx, &acor.AhoCorasickArgs{
		Addr:   "localhost:6379",
		Name:   "sample",
		Preset: acor.PresetBalanced,
	})
	if err != nil {
		return fmt.Errorf("create collection: %w", err)
	}
	defer func() { _ = ac.Close() }()

	if _, err := ac.AddManyContext(ctx, []string{"he", "her", "him"}, nil); err != nil {
		return fmt.Errorf("add keywords: %w", err)
	}

	matches, err := ac.FindMatchesContext(ctx, "he is him", nil)
	if err != nil {
		return fmt.Errorf("find matches: %w", err)
	}
	fmt.Println(matches)
	return nil
}
```

New collections use the optimized V2 Redis schema.

## Choosing a preset

| Goal | Preset |
| ---- | ------ |
| General-purpose speed and memory | `PresetBalanced` |
| Highest matching throughput | `PresetSpeed` |
| Lowest memory usage | `PresetMemoryEfficient` |

Redis stays the source of truth for every preset. Trade-offs are in the
[preset guide](docs/content/guides/preset-engine.md); multi-instance invalidation is in the
[Redis-backed engine guide](docs/content/guides/redis-backed-engine.md).

## Large dictionaries (V3)

`OpenVersioned` opens a separate V3 collection with leased snapshots, expected-version
writes, and background engine replacement. V1/V2 APIs are unaffected. See the
[V3 guide](docs/content/reference/versioned.md), its
[performance report](docs/content/reference/versioned-performance.md), and
[bounded text processing](docs/content/reference/text-processing.md) for `Scan`,
`MaskText`, and `ReplaceText`.

For a new V3 dictionary, `VersionedOptions.ShardCount` selects a fixed storage and
engine shard count (powers of two, up to 256); zero or one preserves legacy V3.
Existing dictionaries keep their stored layout until an explicit `Reshard` commit.
Sharded storage uses separate Redis hash tags, while each serving replica still holds
the complete searchable dictionary in RAM. Searches make no Redis calls. Plan for
the previous engine and replacement shards to coexist during refresh; shard count
alone does not establish a memory or latency improvement. CI reshards a V3
dictionary and stops one master on a six-node Cluster. The sharded release still requires
controlled scale qualification.

## Documentation

The [documentation site](https://skyoo2003.github.io/acor/) covers Redis topologies, the
matching and streaming API, batch and parallel guides, the V2 schema and benchmarks,
deployment and troubleshooting, the `acor` CLI, the experimental server module, and what
the `v1` line promises. Package signatures are on
[pkg.go.dev](https://pkg.go.dev/github.com/skyoo2003/acor/pkg/acor).

## Project

[Contributing](CONTRIBUTING.md) · [Support](SUPPORT.md) · [Security](SECURITY.md) ·
[Code of Conduct](CODE_OF_CONDUCT.md) · [Governance](GOVERNANCE.md) ·
[Changelog](CHANGELOG.md)

## License

[Apache License 2.0](LICENSE) — Copyright 2016-2026 Sungkyu Yoo
