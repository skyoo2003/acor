---
title: "Troubleshooting"
weight: 3
---

# Troubleshooting

## Errors from `Create` and the matching API

| Error | Cause | Fix |
| ----- | ----- | --- |
| `ErrRedisConflictingTopology` | More than one topology configured at once | Use exactly one of `Addr`, `Addrs` (+`MasterName` for Sentinel), or `RingAddrs`. `Addr` next to `RingAddrs` is ignored without an error. See [Redis topologies](../../getting-started/quick-start/#redis-topologies) |
| `ErrRedisClusterDB` | Non-zero `DB` together with `Addrs` | Cluster has no database selection; drop `DB`, or use `Addr` for a single standalone server |
| `ErrEmptyKeyword` | Blank keyword in `AddMany`, `RemoveMany`, or a V3 write | Trim and reject before calling. A V2 `Add` or `Remove` of a blank keyword returns `(0, nil)` instead |
| `ErrInvalidKeyword` | Keyword with invalid UTF-8 on a `CaseSensitive` collection | Convert the text to UTF-8 before calling |
| `ErrCollectionMissing` | The V2 keys are gone from Redis: evicted, expired, or deleted | Restore the data, or call `Flush` to start empty. See [eviction](../deployment/#do-not-let-redis-evict-a-dictionary) |
| `ErrInvalidChunkSize` | Non-positive `ParallelOptions.ChunkSize` | `ChunkSize` is required and must be > 0 |
| `ErrRedisAlreadyClosed` | Operation on a closed instance | `defer ac.Close()` once, at the owning function's exit |
| `ErrV1ReadOnly` | `Add`/`Remove` on a V1 collection, or on a V2 instance after `RollbackToV1` | Migrate: `acor -name mycollection migrate`. Restart an instance that was open during a rollback |
| `ErrCacheRequiresV2`, `ErrPresetRequiresV2` | `EnableCache` or `Preset` on a collection still stored in V1 | Migrate first, without `-cache` or `-preset` |
| `ErrAlreadyV2` from a read or `Flush` | Another process migrated the collection after this instance opened it as V1 | Create a new instance — see [Schema V1](../../reference/schema-v1/#which-schema-opens) |
| `ErrAlreadyV2` from `migrate`, naming leftover keywords | V2 keywords and V1 keywords are stored side by side | They are not merged. Re-add the V1 keywords you need; `redis-cli smembers '{mycollection}:keyword'` lists them |
| `ErrSuggestRequiresRedis` | `Suggest` in `Preset` mode | Suggest needs the Redis path; use a non-preset instance for it |

### Invalid arguments

| Error | Cause |
| ----- | ----- |
| `ErrNilArgs` | `Create` got `nil` arguments |
| `ErrInvalidName` | The collection name contains `:` |
| `ErrRedisAddrs` | `Addrs` has only blank entries |
| `ErrRedisSentinelAddrs` | `MasterName` is set without `Addrs` |
| `ErrRedisRingAddrs` | `RingAddrs` has no usable address |
| `ErrPresetRequiresRedis` | `Preset` is set without a Redis address |

### Migration

| Error | Cause | Fix |
| ----- | ----- | --- |
| `ErrMigrationRequiresRedis` | The instance has a `Preset` | Migrate with an instance created without one |
| `ErrMigrationInProg` | Another migration holds the lock, or this one outlived its five-minute lock | Wait for the other migration, then retry. This one changed nothing |
| `ErrNoDataToMigrate` | The collection has no V1 data | Check the collection name |

### V3 dictionaries

| Error | Cause | Fix |
| ----- | ----- | --- |
| `ErrCasePolicy` | `CaseSensitive` differs from the stored setting | Open with the setting used at creation |
| `ErrInvalidVersion` | A `Version` is malformed or belongs to another collection | Take the version from a snapshot of this collection |
| `ErrConcurrencyConflict` | Another writer committed first | Read the new version and apply the change again |
| `ErrCommitUnknown` | The reply to a commit was lost | Call `ResolveOperation`. See [ambiguous commits](../../reference/versioned/#ambiguous-commits) |
| `ErrLeaseExpired` | A snapshot or writer lost its lease | Take a new snapshot. After a failover, see [leases and pruning](../../reference/versioned/#leases-and-pruning) |
| `ErrMaintenance` | `Prune` is running, or a writer lease blocks it | Retry later |
| `ErrVersionedCorrupt` | Stored data is missing or fails validation | Restore the data from a backup |
| `ErrVersionedClosed` | The collection or snapshot is closed | Open a new one |

## Redis connection

| Message | Check |
| ------- | ----- |
| `connection refused` | `redis-cli ping`, the address, the firewall, network reachability |
| `NOAUTH Authentication required` | Set `Password`, and `Username` if the `default` user is off |
| `WRONGPASS` | `Username` and `Password`. Without `Username`, Redis checks the `default` user |
| `EOF` or `connection reset` right after connecting | The port may expect TLS: set `TLSConfig`, or `-tls` on the CLI |
| `NOPERM` | The ACL user lacks a command, key, or channel: see [the ACL that ACOR needs](../deployment/#limit-what-acor-can-access) |
| `TRYAGAIN` | The Cluster is [moving the slot](../deployment/#moving-a-cluster-slot-pauses-writes) of the collection; retry when it is done |
| `context deadline exceeded` | Redis load, network latency, and the timeouts below |

Zero values keep the go-redis defaults across every topology. Tune from measurements, not
from guesses:

<!-- doccheck -->
```go
args := &acor.AhoCorasickArgs{
    Addr:         "localhost:6379",
    Name:         "my-collection",
    DialTimeout:  5 * time.Second,
    ReadTimeout:  3 * time.Second,
    WriteTimeout: 3 * time.Second,
    MaxRetries:   3,
}
_ = args
```

`PoolSize` is the knob for measured connection contention.

## Local copy looks stale

`Preset` and `EnableCache` reload through best-effort Pub/Sub. A subscriber that
reconnects reloads by itself, but a message lost on a live connection is not noticed. In
multi-instance deployments, enable polling:

```go
args.InvalidationPollInterval = 30 * time.Second
```

Disabled by default, and ignored without `Preset` or `EnableCache`. **The interval is not a freshness
bound** — recovery needs a successful version poll *and* a successful reload on the next
search. When updates stay invisible, check `CacheStats().PresetPollFailures` and
`PresetReloadFailures`; reload errors are returned to searches rather than silently served
from the retained engine. See
[invalidation safety](../../guides/redis-backed-engine/#invalidation-safety).

## Slow reads or high memory

```bash
acor -name mycollection schema-version   # V1 cannot use EnableCache or a Preset
acor -name mycollection info             # keyword and node counts
redis-cli info memory
```

- On V1, [migrate to V2](../../reference/schema-v2/) first, because `EnableCache` and `Preset`
  need it.
- On V2, a read-heavy workload wants `EnableCache` or a `Preset`; the schema alone does
  not make reads fast ([benchmarks](../../reference/benchmarks/#what-the-numbers-mean)).
- For large texts, use [parallel matching](../../guides/parallel-matching/).
- For high memory, remove unused keywords or move to `PresetMemoryEfficient`.

## Debugging

```bash
acor -name mycollection -debug find "test text"   # CLI debug logging
redis-cli keys "{mycollection}:*"                 # what the collection actually stores
```

In library code, set `Debug: true` for the default stdout logger, or supply your own
`Logger`.
