---
title: "Installation"
weight: 1
---

# Installation

Requires **Go 1.26+** and **Redis 4.0+** or **Valkey 7.2+**.
[Versioned dictionaries (V3)](../../reference/versioned/) need **Redis 5.0+**. CI tests Redis 8
and Valkey 8.

ACOR speaks RESP through [go-redis v9](https://github.com/redis/go-redis), so any
server compatible with those versions works. RESP3 is negotiated on connect and falls back
to RESP2 on servers older than `HELLO`.

## Library

```bash
go get github.com/skyoo2003/acor/pkg/acor@latest
```

Verify it with the [Quick Start](../quick-start/) program.

## CLI

Pick one way to install the `acor` command:

```bash
brew install skyoo2003/tap/acor                        # Homebrew cask
go install github.com/skyoo2003/acor/cmd/acor@latest   # from source
docker run --rm ghcr.io/skyoo2003/acor:latest-alpine version
```

The [releases page](https://github.com/skyoo2003/acor/releases/latest) has archives for macOS,
Linux, and Windows, with a `CHECKSUMS` file. The image also has a tag for each version, such as
`v1.10.1-alpine`. It contains the CLI, not the [server](../../server/).

```bash
acor --help     # command list and every flag's default
acor version    # needs no Redis; prints `dev` for a binary built with `go install`
```

What the commands do — option ordering, batch modes, matching shapes, parallel chunking,
the local cache — is the [CLI](../../cli/) section.
