---
name: verify-v3-prune
description: Check, over every order of steps in a TLA+ model, that V3 Prune never deletes data that the active dictionary or a live snapshot still needs. Use before and after changing Prune, leases, maintenance keys, fencing, staging, commit or resharding in pkg/acor/versioned*.go, or their Lua scripts, or when V3 returns ErrVersionedCorrupt.
---

# Verify V3 Prune

**Property.** While a dictionary version is active, or a live snapshot lease pins it, every Redis record it needs still exists: its `gen:` record, shard manifests and chunks.

**Harm.** `Prune` deletes keys for good while other processes write and read. If it deletes one chunk of the active version, new processes fail in `OpenVersioned` with `ErrVersionedCorrupt`, and `Replace` fails too, because it reads the old buckets first.

The model is [model/V3Prune.tla](model/V3Prune.tla), checked with TLC 1.7.4. One action is one Lua script or Redis command. A process can stop for any time between two actions, and any lease or maintenance key can run out.

Needs `java` 11+, `git`, `curl` (first run downloads TLC, checksum pinned).

## Run

From the repo root:

```bash
R=.claude/skills/verify-v3-prune/scripts/run.sh
$R            # about a minute: compare covered code with model/covered.txt, then check the model
$R sync       # only the comparison, instant
$R variants   # remove one guard at a time; each must break the property
$R accept     # record the covered code as the code the model describes
```

TLC output goes to `tmp/verify-v3-prune/<config>.out` (git-ignored).

| Last line of `$R` | Exit | Meaning |
|---|---|---|
| `RESULT: verified in the model's scope` | 0 | Covered code is unchanged and the property holds |
| `RESULT: NOT VERIFIED` | 3 | Covered code changed. The model result is about the **old** code |
| `RESULT: the model does not behave as recorded` | 1 | A config broke that should hold |
| anything else | 2 | A tool or the coverage table is broken |

## Does my change touch it?

`$R sync` answers for the symbols below. It also lists other changed V3 files. The model cannot see a **new** script or function, so read those yourself: does it write or delete `active`, `gen:`, `chunk:`, `manifest:`, `writers`, `leases`, `maintenance` or `fence`? If it does, add it to the model and to this table.

`model/covered.txt` holds the text of these symbols that the model describes. Commit it with the code change, so a squash merge cannot separate them.

| File | Symbol | In the model |
|---|---|---|
| `pkg/acor/versioned_snapshot.go` | `acquire` | `SnapshotAcquire`, `WriterAcquire` |
| `pkg/acor/versioned_snapshot.go` | `renew` | an expired lease never returns: `*LeaseExpires` |
| `pkg/acor/versioned_snapshot.go` | `close` | same effect as `*LeaseExpires` |
| `pkg/acor/versioned_snapshot.go` | `release` | same effect as `*LeaseExpires` |
| `pkg/acor/versioned_snapshot.go` | `releaseUnreleased` | same effect as `*LeaseExpires`; no operation uses these leases |
| `pkg/acor/versioned_snapshot.go` | `releaseAbandoned` | same effect as `*LeaseExpires`; no operation uses these leases |
| `pkg/acor/versioned_shards.go` | `mirrorWriter` | `MirrorRead`, `MirrorWrite` |
| `pkg/acor/versioned_shards.go` | `loadManifest` | `ReadReferences` |
| `pkg/acor/versioned_shards.go` | `loadShards` | `ReadReferences` |
| `pkg/acor/versioned_write.go` | `change` | `Next1`, `ToStage` |
| `pkg/acor/versioned_write.go` | `Reshard` | `Next1`, `ToStage` |
| `pkg/acor/versioned_write.go` | `reshardBuckets` | `ToStage` |
| `pkg/acor/versioned_write.go` | `prepareCommit` | order of `Stage`, `StageGeneration`, `Commit` |
| `pkg/acor/versioned_write.go` | `v3NextManifest` | `Next1`, manifest staged last in `Stage` |
| `pkg/acor/versioned_write.go` | `stageAll` | `MirrorRead`, `Stage` |
| `pkg/acor/versioned_write.go` | `stageBatches` | order of `Stage`, `StageGeneration` |
| `pkg/acor/versioned_write.go` | `stageBatch` | `Stage`, `StageGeneration` |
| `pkg/acor/versioned_write.go` | `v3StageScript` | `Stage`, `StageGeneration` |
| `pkg/acor/versioned_write.go` | `commit` | `Commit` |
| `pkg/acor/versioned_write.go` | `v3CommitScript` | `Commit` |
| `pkg/acor/versioned_prune.go` | `v3MaintenanceTTL` | `GlobalMaintenanceExpires`: one TTL for both keys |
| `pkg/acor/versioned_prune.go` | `v3FenceScript` | `Fence` |
| `pkg/acor/versioned_prune.go` | `fence` | `Fence` |
| `pkg/acor/versioned_prune.go` | `Prune` | `PruneAcquire`, `ReleaseGlobal` |
| `pkg/acor/versioned_prune.go` | `pruneLocked` | order in `PruneStep` |
| `pkg/acor/versioned_prune.go` | `pruneKeep` | `ReadActive`, `ReadLeases`, `ReadGenerations` |
| `pkg/acor/versioned_prune.go` | `pruneReferences` | `ReadReferences` |
| `pkg/acor/versioned_prune.go` | `pruneCandidates` | `ListChunks`, `ListShardChunks`, `ListShardManifests` |
| `pkg/acor/versioned_prune.go` | `pruneShards` | order in `PruneStep` |
| `pkg/acor/versioned_prune.go` | `pruneShardFence` | `ShardFence` = `ShardGrant` then `Fence` |
| `pkg/acor/versioned_prune.go` | `pruneShard` | order in `PruneStep` |
| `pkg/acor/versioned_prune.go` | `pruneDelete` | `DeleteGlobal` |
| `pkg/acor/versioned_prune.go` | `pruneDeleteAt` | `DeleteGlobal`, `DeleteShard` |

## When covered code changed

1. Run `$R sync` and read each listed symbol next to its action in `V3Prune.tla`.
2. If the change cannot affect a guard, a step, or the order of steps (a rename, a comment, an error text), leave the model alone.
3. Otherwise edit the action so that it does what the new code does. Do this even if you believe the change is safe. A dropped check in Lua is a dropped conjunct; two scripts that swap places are two actions that swap places. Never merge two scripts into one action.
4. Run `$R`, then `$R variants`. If a config breaks, go to the next section.
5. When the model describes the code and the results are as expected, run `$R accept` and commit `model/covered.txt` with the change. Never run it just to silence exit 3.

A change that removes a needed guard shows up as exit 3 first, and as `BREAKS` once you have done step 3.

## Reading a result

Read every TLC result, passing or failing, with the pstack `/statechart` skill, on `model/V3Prune.tla` with the config that ran. It tells a violation as its shortest path in plain words. If it cannot find TLC, `$R` has left the pinned jar in `tmp/verify-v3-prune/`.

Then decide whether the path is a real bug:

- Walk it through the Go and Lua code, one action per script. If the code refuses a step that the model allows, the model is wrong: fix that action, and say which line of code refuses it.
- If the code allows every step, it is a bug. Replay it in a Go test: `TestVersionedPruneLateScriptKeepsActiveData` in `pkg/acor/versioned_shards_test.go` shows how to pause `Prune` at a chosen script and let the keys run out. Report it. Do not weaken `ActiveComplete`, `PinnedComplete` or the model.

## Why the shard fence ends in `.5`

go-redis retries a script that timed out, so Redis may run the first copy much later (config `late`). A late copy of the `pruneShardFence` grant could once give an expired `Prune` its shard back, after a writer had reused a chunk that this `Prune` was about to delete.

So `mirrorWriter` stores the shard fence as `F.5`: above every finished `Prune` (up to `F`), below the next one (`F+1`), and equal for writers that run at the same time.

Do not round it, and do not raise the global `fence` per write instead: that makes concurrent writers refuse each other with `ErrLeaseExpired`.

## Scope

Checked for every interleaving of:

| Config | Writes | Prunes | Snapshot | Start layout |
|---|---|---|---|---|
| `sharded` | 2 | 1 | no | sharded |
| `legacy` | 2 | 1 | no | legacy |
| `snapshot` | 2 | 1 | yes | sharded |
| `prunes` | 1 | 2 | yes | both |
| `late` | 2 | 1 | no | sharded, plus one late script |

Each has two chunks and one shard. A write may also reshard, or touch only other shards.

Assumed: Redis runs a script atomically and keeps acknowledged writes; both nodes count down a TTL at the same speed (their clocks may disagree); hashes and random IDs do not collide.

Not checked: Redis failover, eviction or lost writes; two shards at once; that retention keeps versions for 24 h; collection creation (`initialize`); search results, engine refresh and `WaitForVersion`; whether `Prune` finishes; V1 and V2.
