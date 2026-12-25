// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"
	"strings"
	"time"

	redis "github.com/redis/go-redis/v9"
)

const (
	defaultRedisClusterPingTimeout = 5 * time.Second
	// A dead master refuses connections instead of answering MOVED, so only this
	// reload finds its replacement. The go-redis default of 60s blocks writes that long.
	redisClusterStateReloadInterval = 10 * time.Second
)

func newRedisClient(args *AhoCorasickArgs) (redis.UniversalClient, error) {
	addrs := normalizeAddrs(args.Addr, args.Addrs)
	ringAddrs := normalizeRingAddrs(args.RingAddrs)

	if err := validateRedisTopology(args, addrs, ringAddrs); err != nil {
		return nil, err
	}

	switch {
	case len(ringAddrs) > 0:
		return newRingRedisClient(args, ringAddrs), nil
	case strings.TrimSpace(args.MasterName) != "":
		return newSentinelRedisClient(args, addrs), nil
	case selectsCluster(args, ringAddrs):
		return newClusterRedisClient(args, addrs)
	default:
		return newStandaloneRedisClient(args, addrs), nil
	}
}

// selectsCluster reports whether newRedisClient builds a cluster client for
// these args. validateRedisTopology shares the predicate so the DB-selection
// check cannot disagree with the topology actually chosen.
func selectsCluster(args *AhoCorasickArgs, ringAddrs map[string]string) bool {
	return len(ringAddrs) == 0 && strings.TrimSpace(args.MasterName) == "" && len(args.Addrs) > 0
}

func validateRedisTopology(args *AhoCorasickArgs, addrs []string, ringAddrs map[string]string) error {
	hasSentinel := strings.TrimSpace(args.MasterName) != ""

	if strings.TrimSpace(args.Addr) != "" && len(args.Addrs) > 0 {
		return ErrRedisConflictingTopology
	}

	// Only ring can conflict: sentinel and cluster are mutually exclusive by
	// construction, since selectsCluster requires a blank MasterName. The cluster
	// half tests args.Addrs rather than the merged addrs, so it agrees with
	// selectsCluster: any non-empty Addrs means cluster, a one-element list
	// included. Addr survives alongside RingAddrs because it never reaches
	// args.Addrs — that combination is documented as Addr being ignored.
	if len(ringAddrs) > 0 && (hasSentinel || len(args.Addrs) > 0) {
		return ErrRedisConflictingTopology
	}
	if hasSentinel && len(args.Addrs) == 0 {
		return ErrRedisSentinelAddrs
	}
	// Reject an Addrs list that normalizes to nothing: go-redis's Cluster() and
	// Failover() converters substitute their own localhost defaults for an empty
	// address list, which would silently retarget the client.
	if len(args.Addrs) > 0 && len(addrs) == 0 {
		return ErrRedisAddrs
	}
	if len(args.RingAddrs) > 0 && len(ringAddrs) == 0 {
		return ErrRedisRingAddrs
	}
	if selectsCluster(args, ringAddrs) && args.DB != 0 {
		return ErrRedisClusterDB
	}

	return nil
}

// universalOptions collects the connection knobs every topology shares. The
// per-topology option structs are derived from it with go-redis's own
// converters (Failover/Cluster/Simple), which is also what drops DB for
// cluster mode. Topology selection stays in newRedisClient rather than using
// redis.NewUniversalClient, whose "more than one address means cluster" rule
// differs from the documented behavior of AhoCorasickArgs.
func universalOptions(args *AhoCorasickArgs, addrs []string) *redis.UniversalOptions {
	return &redis.UniversalOptions{
		Addrs:        addrs,
		MasterName:   strings.TrimSpace(args.MasterName),
		Username:     args.Username,
		Password:     args.Password,
		TLSConfig:    args.TLSConfig,
		DB:           args.DB,
		DialTimeout:  args.DialTimeout,
		ReadTimeout:  args.ReadTimeout,
		WriteTimeout: args.WriteTimeout,
		MaxRetries:   args.MaxRetries,
		PoolSize:     args.PoolSize,
		// Without it go-redis ignores the caller's deadline while it waits on a socket.
		ContextTimeoutEnabled: true,
	}
}

// newRingRedisClient is hand-built: Ring is the one topology UniversalOptions
// has no converter for.
func newRingRedisClient(args *AhoCorasickArgs, ringAddrs map[string]string) redis.UniversalClient {
	return redis.NewRing(&redis.RingOptions{
		Addrs:        ringAddrs,
		Username:     args.Username,
		Password:     args.Password,
		TLSConfig:    args.TLSConfig,
		DB:           args.DB,
		DialTimeout:  args.DialTimeout,
		ReadTimeout:  args.ReadTimeout,
		WriteTimeout: args.WriteTimeout,
		MaxRetries:   args.MaxRetries,
		PoolSize:     args.PoolSize,

		ContextTimeoutEnabled: true,
	})
}

func newSentinelRedisClient(args *AhoCorasickArgs, addrs []string) redis.UniversalClient {
	return redis.NewFailoverClient(universalOptions(args, addrs).Failover())
}

func newClusterRedisClient(args *AhoCorasickArgs, addrs []string) (redis.UniversalClient, error) {
	opts := universalOptions(args, addrs).Cluster()
	opts.ClusterStateReloadInterval = redisClusterStateReloadInterval
	client := redis.NewClusterClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), defaultRedisClusterPingTimeout)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("failed to connect to Redis cluster: %w", err)
	}
	return client, nil
}

func newStandaloneRedisClient(args *AhoCorasickArgs, addrs []string) redis.UniversalClient {
	addr := strings.TrimSpace(args.Addr)
	if addr == "" && len(addrs) > 0 {
		addr = addrs[0]
	}
	// A one-element slice, even when empty: Simple() only substitutes its own
	// default for an empty slice, and go-redis then fills in localhost:6379 as
	// AhoCorasickArgs.Addr documents.
	return redis.NewClient(universalOptions(args, []string{addr}).Simple())
}

func normalizeAddrs(addr string, addrs []string) []string {
	normalized := make([]string, 0, len(addrs)+1)
	seen := make(map[string]struct{}, len(addrs)+1)
	appendAddr := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		normalized = append(normalized, trimmed)
	}

	appendAddr(addr)
	for _, candidate := range addrs {
		appendAddr(candidate)
	}

	return normalized
}

func normalizeRingAddrs(addrs map[string]string) map[string]string {
	normalized := make(map[string]string, len(addrs))
	for name, addr := range addrs {
		trimmedName := strings.TrimSpace(name)
		trimmedAddr := strings.TrimSpace(addr)
		if trimmedName == "" || trimmedAddr == "" {
			continue
		}
		normalized[trimmedName] = trimmedAddr
	}
	return normalized
}
