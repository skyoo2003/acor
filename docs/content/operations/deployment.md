---
title: "Deployment"
weight: 1
---

# Deployment

ACOR is a library: you deploy your application, and it connects to Redis. Connection
fields per topology are in
[Redis topologies](../../getting-started/quick-start/#redis-topologies) — standalone for
development and small workloads, Sentinel for failover, Cluster for horizontal scaling,
Ring for client-side sharding.

Read credentials from the environment rather than the source:

```go
ac, err := acor.Create(&acor.AhoCorasickArgs{
    Addr:     os.Getenv("REDIS_ADDR"),
    Password: os.Getenv("REDIS_PASSWORD"),
    Name:     "production",
})
if err != nil {
    panic(err)
}
```

## Connect with TLS and an ACL user

Managed Redis services often accept only TLS, and some require a user name. Both fields
work on every topology and in `VersionedOptions.Redis`:

<!-- doccheck -->
```go
args := &acor.AhoCorasickArgs{
    Addr:      "cache.example.com:6379",
    Username:  "acor",
    Password:  os.Getenv("REDIS_PASSWORD"),
    TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
    Name:      "production",
}
ac, err := acor.Create(args)
if err != nil {
    panic(err)
}
defer ac.Close()
```

This config checks the server certificate against the system roots. For a private
certificate authority, set `RootCAs`. In Sentinel mode TLS also applies to the sentinels,
but `Username` and `Password` do not.

### Limit what ACOR can access

This ACL is enough for one V2 collection named `mycollection`, with or without a preset,
and for all V3 dictionaries:

```text
ACL SETUSER acor on >password resetkeys resetchannels
  ~{mycollection}:* ~{acor-v3-* &acor:invalidate:mycollection &{acor-v3-*
  -@all +hello +auth +client +ping +subscribe +unsubscribe +publish +eval +evalsha
  +get +set +exists +del +incr +pexpire +time +multi +exec
  +hget +hmget +hgetall +hset +hdel
  +zadd +zscore +zrem +zcard +zrange +zrangebyscore +zremrangebyscore
```

Enter it as one line. V3 key names contain a hash of the collection name, so
`~{acor-v3-*` allows every V3 dictionary. The list was checked on a standalone Redis 8.12.
V1 migration, `Reshard`, Sentinel, and Cluster may need more commands. `ACL LOG` shows
what Redis denied.

## Kubernetes

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: acor-config
data:
  REDIS_ADDR: "redis-service:6379"
  ACOR_COLLECTION: "production"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: acor-app
spec:
  replicas: 3
  selector:
    matchLabels:
      app: acor-app
  template:
    metadata:
      labels:
        app: acor-app
    spec:
      containers:
        - name: app
          image: myapp:latest
          envFrom:
            - configMapRef:
                name: acor-config
```

## Docker Compose

```yaml
services:
  redis:
    image: redis:7-alpine
    ports:
      - "6379:6379"

  app:
    build: .
    depends_on:
      - redis
    environment:
      - REDIS_ADDR=redis:6379
```

## Health endpoints

> `server/health` belongs to the experimental `acor/server` module, versioned separately
> and not covered by the core compatibility promise. See [Server](../../server/).

`health.RegisterHTTPHandlers(mux, checker)` registers two Kubernetes-compatible routes:

| Route | Meaning |
| ----- | ------- |
| `/healthz` | Liveness — `200 OK` while the process is up. Put nothing about Redis here |
| `/readyz` | Readiness — runs every registered `Checker`, `503` if any is unhealthy |

Keep Redis reachability out of liveness: a Redis outage would fail every replica's
liveness probe at once, restart all of them, and repair nothing. It is a *take me out of
the load balancer* signal.

The complete `main` — checker with its own deadline, mux composition, graceful shutdown —
is [Running a Server](../../server/running/), which also explains why a readiness check
built on `Info()` costs what the dictionary costs.

## Checklist

1. Use the V2 schema for new collections (the default).
2. Set timeouts and pool size from measurements, not from guesses.
3. Set `maxmemory-policy` to `noeviction` on the Redis that holds your dictionaries.
4. Monitor Redis memory and the [cache counters](../monitoring/).
5. Call `Close()` on shutdown.

### Do not let Redis evict a dictionary

ACOR keys have no expiry, so an `allkeys-*` policy can evict them when memory runs out. The
`volatile-*` policies and `noeviction` leave them alone.

- On V2, reads and writes then fail with `ErrCollectionMissing`. An `EnableCache` or
  `Preset` instance notices at its next reload.
- On V3, opening the collection fails with `ErrVersionedCorrupt`. Processes that are
  already running keep their last engine.
- If every key that identifies the collection is gone, the next process to start cannot
  tell the loss from a new collection and creates an empty one.

### Failover can lose the last writes

Redis replicates after it answers. If a master takes writes while it is cut off from its
replica, and the replica is then promoted, those writes are gone although ACOR reported
success. To limit the loss, set `min-replicas-to-write 1` and `min-replicas-max-lag`, so that
a master without a replica refuses writes. After a failover, check that your latest changes
are still there.

Running instances then move to the older dictionary. Plain V2 does so at the next read, and V3
when it subscribes again or at the next poll, 30 seconds by default. A `Preset` or `EnableCache` instance can keep serving
the lost words while the old master stays up, so set
[`InvalidationPollInterval`](../../guides/redis-backed-engine/#invalidation-safety).

### Moving a Cluster slot pauses writes

While Redis moves the slot of a collection key by key, reads work and writes can fail with
`TRYAGAIN`. Retry the write when the slot has moved. If V3 reports `ErrCommitUnknown`,
[resolve the operation](../../reference/versioned/#ambiguous-commits) first.

### Ring can lose writes

A Ring client moves keys to the remaining shards when a shard stops answering. During that
time ACOR returns `ErrCollectionMissing` for the collections of the lost shard. If you
recreate one with `Create` or `Flush`, its writes go to another shard and disappear from
view when the first shard returns. Use Sentinel or Cluster for a dictionary that you cannot
rebuild.
