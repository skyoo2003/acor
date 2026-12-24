// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// afterReadHook runs fn once, after the first HMGET has its reply.
type afterReadHook struct {
	countingHook
	fn func()
}

func (h *afterReadHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if fn := h.fn; fn != nil && cmd.Name() == "hmget" {
			h.fn = nil
			fn()
		}
		return err
	}
}

// A write that lands between a cache load's read and its install must not be
// lost: the loaded data is already stale, and no further message will say so.
func TestV2CacheKeepsInvalidationDuringLoad(t *testing.T) {
	mr := miniredis.RunT(t)
	open := func(cache bool) *AhoCorasick {
		ac, err := Create(&AhoCorasickArgs{Addr: mr.Addr(), Name: "race", EnableCache: cache})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ac.Close() })
		return ac
	}
	reader, writer := open(true), open(false)
	if _, err := writer.Add("old"); err != nil {
		t.Fatal(err)
	}
	reader.ops.(*v2Operations).cache.invalidate()
	reader.redisClient.AddHook(&afterReadHook{fn: func() {
		if _, err := writer.Add("new"); err != nil {
			t.Error(err)
		}
		// Applied here as the listener would, so the test does not wait on Pub/Sub.
		reader.ops.(*v2Operations).cache.invalidate()
	}})
	if _, err := reader.Find("old new"); err != nil {
		t.Fatal(err)
	}
	// Past the load, the cache alone decides whether the write is seen.
	got, err := reader.Find("old new")
	if err != nil || len(got) != 2 {
		t.Fatalf("Find() = %v, %v; want both keywords", got, err)
	}
}
