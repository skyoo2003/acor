---
title: ACOR Documentation
description: Aho-Corasick keyword matching for Go, with one dictionary in Redis or Valkey shared by every instance.
hero_title: Aho-Corasick for Go, with the dictionary in Redis.
hero_text: ACOR stores and queries Aho-Corasick patterns in Redis, and reaches you three ways — a Go library, an acor CLI, and an experimental server module speaking HTTP and gRPC. All three drive the same collection, across standalone Redis, Sentinel, Cluster, and Ring.
topologies:
  - Redis
  - Valkey
  - Sentinel
  - Cluster
  - Ring
---

## Why ACOR

- **Shared state** — every instance reads the same Redis-backed dictionary.
- **Runtime updates** — change keywords without a redeploy; other instances catch up
  eventually, not instantly.
- **Local reads** — with a [preset](guides/preset-engine/), a loaded engine matches in memory
  with no Redis round trips. Without a preset or cache, `Find` reads Redis.
- **Full matching API** — occurrences, positions, sets, streams, batches, and parallel scans.

## Getting Started

ACOR requires Go 1.26 or newer and Redis 4.0 or newer, or Valkey 7.2 or newer.
[Versioned dictionaries (V3)](reference/versioned/) need Redis 5.0 or newer.

```sh
go get github.com/skyoo2003/acor/pkg/acor@latest
```

```go
package main

import (
  "fmt"

  "github.com/skyoo2003/acor/pkg/acor"
)

func main() {
  ac, err := acor.Create(&acor.AhoCorasickArgs{
    Addr: "localhost:6379",
    Name: "sample",
  })
  if err != nil {
    panic(err)
  }
  defer ac.Close()

  _, _ = ac.Add("redis")
  matched, _ := ac.Find("redis-backed matching")
  fmt.Println(matched)
}
```
