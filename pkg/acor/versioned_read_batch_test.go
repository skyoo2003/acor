// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// v3ReadTripHook counts the round trips that read chunks and the most bytes one
// of them returned.
type v3ReadTripHook struct {
	trips, largest atomic.Int64
}

func (h *v3ReadTripHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}
func (h *v3ReadTripHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		h.record(cmd)
		return err
	}
}
func (h *v3ReadTripHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := next(ctx, cmds)
		h.record(cmds...)
		return err
	}
}
func (h *v3ReadTripHook) record(cmds ...redis.Cmder) {
	size, reads := int64(0), false
	for _, cmd := range cmds {
		if get, ok := cmd.(*redis.StringCmd); ok && strings.Contains(cmd.Args()[1].(string), ":chunk:") {
			reads = true
			size += int64(len(get.Val()))
		}
	}
	if reads {
		h.trips.Add(1)
		h.largest.Store(max(h.largest.Load(), size))
	}
}

// Reading a whole dictionary must cost a handful of round trips, not one per
// bucket: at 1 ms of latency the difference is seconds.
func TestVersionedWholeReadRoundTrips(t *testing.T) {
	const maxTrips = 1 + v3BucketCount/v3ReadBatch + 1
	ctx := context.Background()
	for _, shards := range []uint16{1, 4} {
		t.Run(fmt.Sprintf("%d shards", shards), func(t *testing.T) {
			server := miniredis.RunT(t)
			// No polling, for the same reason as the lock below.
			writer, err := OpenVersioned(ctx, &VersionedOptions{Redis: AhoCorasickArgs{Addr: server.Addr(), Name: "trips"}, PollInterval: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Close()
			words := v3ScaleWords(10000, "shared")
			r, err := writer.Replace(ctx, writer.Status().ServingVersion, words)
			if err != nil {
				t.Fatal(err)
			}
			if r, err = writer.Reshard(ctx, r.Version, shards); err != nil {
				t.Fatal(err)
			}
			waitV3(t, writer, r.Version)
			s, err := writer.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close(ctx) }()

			// Hold off a late refresh, which would add its own reads to the count.
			writer.refreshMu.Lock()
			defer writer.refreshMu.Unlock()
			hook := &v3ReadTripHook{}
			writer.client.AddHook(hook)
			for name, read := range map[string]func() error{
				"engine": func() error {
					serving := writer.current.Swap(nil) // As on a cold open: nothing to reuse.
					defer writer.current.Store(serving)
					buckets, downloaded, _, err := writer.engineBuckets(ctx, s)
					if err == nil && (downloaded < 3000 || len(slices.Concat(buckets[:]...)) != len(words)) {
						t.Errorf("shards=%d: read %d buckets", shards, downloaded)
					}
					return err
				},
				"diff": func() error {
					d, err := s.Diff(ctx, words)
					if err == nil && len(d.Retained) != len(words) {
						t.Errorf("shards=%d: retained %d of %d", shards, len(d.Retained), len(words))
					}
					return err
				},
				"replace": func() error {
					_, err := writer.Replace(ctx, s.Version(), words)
					return err
				},
				"reshard": func() error {
					_, err := writer.reshardBuckets(ctx, s.manifest, &v3Manifest{})
					return err
				},
			} {
				hook.trips.Store(0)
				if err := read(); err != nil {
					t.Fatal(shards, name, err)
				}
				if got := hook.trips.Load(); got == 0 || got > maxTrips {
					t.Errorf("shards=%d %s: %d round trips, want 1 to %d", shards, name, got, maxTrips)
				}
			}
		})
	}
}

// Chunk sizes are unknown until read, so a dictionary of long keywords must
// shrink the batch instead of buffering hundreds of large replies.
func TestVersionedReadBatchBytes(t *testing.T) {
	ctx := context.Background()
	v := openV3Test(t, miniredis.RunT(t), "batch-bytes")
	words := make([]string, 0, 40)
	for i := range 40 { // One shared prefix, so that building the engine stays cheap.
		words = append(words, strings.Repeat("a", 200_000+i))
	}
	r, err := v.Replace(ctx, v.Status().ServingVersion, words)
	if err != nil {
		t.Fatal(err)
	}
	waitV3(t, v, r.Version)
	s, err := v.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close(ctx) }()
	hook := &v3ReadTripHook{}
	v.client.AddHook(hook)
	got, err := s.all(ctx)
	if err != nil || len(got) != len(words) {
		t.Fatal(len(got), err)
	}
	// Batches are sized from the previous one, so a bucket holding two of the
	// keywords can push one a little past the target; 40 at once would be 8 MB.
	const maxBytes = v3ReadBytes * 3 / 2
	if trips, largest := hook.trips.Load(), hook.largest.Load(); trips > 15 || largest > maxBytes {
		t.Fatalf("%d round trips, largest %d bytes, want at most 15 of at most %d", trips, largest, maxBytes)
	}
}
