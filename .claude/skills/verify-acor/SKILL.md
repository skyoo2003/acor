---
name: verify-acor
description: Drive the real acor CLI against a private throwaway Redis and capture transcripts as proof. Use after changing cmd/acor, internal/app/acor, internal/engine or pkg/acor, or when asked to verify, reproduce or demo acor behavior (keywords, matching, presets, V3 dictionaries, schema migration) beyond unit tests.
---

# Verify acor

The surface is the `acor` CLI: short-lived commands, JSON on stdout, errors on stderr, state in Redis. No TTY is involved, so plain process runs are the user path; no tmux needed.

Not covered here: the Go library API (`pkg/acor`, use `go test ./...`) and the `server/` module, which ships handlers but no binary (`cd server && go test ./...`). CLI runs do exercise `pkg/acor` and `internal/engine` underneath.

Needs `go`, `redis-server`, `redis-cli`, `jq` on PATH. Docker is not needed.

Start every shell call, from the repo root, with these two lines. Pick a fresh id per run and reuse it for the whole run:

```bash
export VERIFY_RUN_ID=my-change-1
V=.claude/skills/verify-acor/scripts/verify.sh
```

## Launch

```bash
$V up
```

Builds the checkout, starts an empty Redis on a random loopback port, and waits until that port answers as the process it started. Ready is the line `ready: acor verify-<sha>[-dirty], redis 127.0.0.1:<port>, evidence <dir>`. No migrations or seed data: each feature file creates its own collection.

Runs with different ids are isolated and can go side by side. `up` refuses an id that already exists.

## Doctor

```bash
$V doctor
```

Read-only. `ok: ...` means the Redis on the port is ours and the binary matches the checkout. It fails on `stale build` after you edit sources: run `$V down`, then `$V up`. Run it first whenever anything looks off.

## Drive

```bash
$V acor <label> <acor args...>        # run the CLI; <label> names the transcript
printf 'a\nb\n' | $V acor -i <label> <acor args...>   # same, with stdin
$V redis <label> <redis-cli args...>  # look at stored state
$V seed-v1 <collection>               # legacy V1 data for {he, she}
```

stdout, stderr and the exit code are acor's own, so `| jq` and `&&` work. `[exit N] <file>` is added on stderr.

- acor's flags go **before** its command (`-name t find x`), except `dictionary`, whose own flags follow the subcommand.
- Exit codes: `0` success, `1` runtime error, `2` usage error.
- The harness supplies `-addr` and rejects address flags. Never run a bare `acor`: with no `-addr` it connects to `localhost:6379`, which may be the user's own Redis.

Recipes per feature: [features/README.md](features/README.md). Read the matching file before driving.

## Evidence

Transcripts (command, stdin, stdout, stderr, exit code) are numbered in run order in `tmp/verify-acor/<run id>/` at the repo root, which git ignores. A proof needs:

- the user's command, never a Go test helper or a direct Redis write (`seed-v1` is the one exception, because no current command writes V1);
- the action **and** the resulting state: after a write, read it back with a second acor command, and check keys with `$V redis` when storage changed;
- the failure path when the change touches one: exit code and stderr;
- for `-dry-run`, `$V redis` key listings before and after, not the flag's name.

Report a journey that fails as failed, with its transcript path.

## Cleanup

```bash
$V down
```

Shuts down only the Redis this run started and deletes its state dir (`$TMPDIR/verify-acor-<run id>`). Transcripts stay. Run it after failed attempts too, including a failed `up`.
