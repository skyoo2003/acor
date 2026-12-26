// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// stalledRedis stops answering when a write stages its first chunk, until resumed is
// closed. A stalled command never reaches Redis.
type stalledRedis struct {
	once    sync.Once
	stalled chan struct{}
	resumed chan struct{}
}

func (h *stalledRedis) wait(ctx context.Context) error {
	select {
	case <-h.stalled:
	default:
		return nil
	}
	select {
	case <-h.resumed:
		return nil
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.resumed:
		return errors.New("connection lost")
	}
}

func (h *stalledRedis) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *stalledRedis) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if err := h.wait(ctx); err != nil {
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}
func (h *stalledRedis) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			for _, arg := range cmd.Args() {
				if key, ok := arg.(string); ok && cmd.Name() == "eval" && strings.Contains(key, "}:chunk:") {
					h.once.Do(func() { close(h.stalled) })
				}
			}
		}
		if err := h.wait(ctx); err != nil {
			for _, cmd := range cmds {
				cmd.SetErr(err)
			}
			return err
		}
		return next(ctx, cmds)
	}
}

func TestVersionedStalledRedisKeepsDeadline(t *testing.T) {
	bg := context.Background()
	server := miniredis.RunT(t)
	v, observer := openShardedV3Test(t, server, "stalled"), openShardedV3Test(t, server, "stalled")
	version := v.Status().ServingVersion
	hook := &stalledRedis{stalled: make(chan struct{}), resumed: make(chan struct{})}
	v.client.AddHook(hook)

	ctx, cancel := context.WithTimeout(bg, 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := v.Add(ctx, version, "word")
	elapsed := time.Since(start)
	leases := func() (n int64) {
		n = observer.client.ZCard(bg, v.key(v3Writers)).Val()
		for shard := range v.Status().ShardCount {
			n += observer.client.ZCard(bg, v.shardKey(shard, v3Writers)).Val()
		}
		return n
	}
	held := leases()
	close(hook.resumed)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("Add with a 200 ms deadline returned after %v", elapsed)
	}
	if held != 2 {
		t.Fatalf("%d leases during the stall, want the global one and its shard mirror", held)
	}
	requireEventually(t, "the leases to be released", func() bool { return leases() == 0 })
	if _, err := observer.Prune(bg); err != nil {
		t.Errorf("Prune after the stall: %v", err)
	}
}
