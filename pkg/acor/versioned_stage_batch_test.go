// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// stageSizes records the records and bytes in each stage pipeline.
type stageSizes struct {
	mu      sync.Mutex
	records []int
	bytes   []int
	last    string
}

func (h *stageSizes) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (h *stageSizes) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (h *stageSizes) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.mu.Lock()
		records, size := 0, 0
		for _, cmd := range cmds {
			args := cmd.Args()
			if cmd.Name() != "eval" || args[1] != v3StageScript {
				continue
			}
			records++
			size += len(args[8].([]byte))
			h.last = args[5].(string)
		}
		if records > 0 {
			h.records, h.bytes = append(h.records, records), append(h.bytes, size)
		}
		h.mu.Unlock()
		return next(ctx, cmds)
	}
}

func TestVersionedReplaceSplitsStagePipelines(t *testing.T) {
	many := make([]string, 2000)
	for i := range many {
		many[i] = fmt.Sprintf("word-%d", i)
	}
	large := make([]string, 12)
	for i := range large {
		large[i] = fmt.Sprintf("%d-%s", i, strings.Repeat("x", 1<<20))
	}
	for name, words := range map[string][]string{"many buckets": many, "large chunks": large} {
		for _, shards := range []uint16{1, 2} {
			t.Run(fmt.Sprintf("%s/%d shards", name, shards), func(t *testing.T) {
				ctx := context.Background()
				v, err := OpenVersioned(ctx, &VersionedOptions{ShardCount: shards,
					Redis: AhoCorasickArgs{Addr: miniredis.RunT(t).Addr(), Name: "batches"}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = v.Close() }()
				hook := &stageSizes{}
				v.client.AddHook(hook)
				r, err := v.Replace(ctx, v.Status().ServingVersion, words)
				if err != nil {
					t.Fatal(err)
				}
				hook.mu.Lock()
				for i := range hook.records {
					if hook.records[i] > 64 || hook.bytes[i] > 4<<20 {
						t.Errorf("pipeline %d has %d records and %d bytes", i, hook.records[i], hook.bytes[i])
					}
				}
				if hook.last != v.key("gen:"+string(r.Version)) {
					t.Errorf("last staged record is %s, not the generation", hook.last)
				}
				hook.mu.Unlock()
				s, err := v.Snapshot(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = s.Close(ctx) }()
				if s.Count() != len(words) {
					t.Fatalf("stored %d keywords, want %d", s.Count(), len(words))
				}
			})
		}
	}
}
