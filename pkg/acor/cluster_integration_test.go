// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

// clusterAddrs gates the tests that need a disposable multi-node cluster. Start one
// with scripts/start-cluster.sh, and a fresh one per run: a test stops a master.
func clusterAddrs(t *testing.T) []string {
	t.Helper()
	addrs := os.Getenv("ACOR_INTEGRATION_CLUSTER_ADDRS")
	if addrs == "" {
		t.Skip("ACOR_INTEGRATION_CLUSTER_ADDRS not set; skipping multi-node cluster test")
	}
	return strings.Split(addrs, ",")
}

func TestClusterV2Modes(t *testing.T) {
	addrs := clusterAddrs(t)
	for name, args := range map[string]AhoCorasickArgs{
		"uncached": {},
		"cached":   {EnableCache: true},
		"preset":   {Preset: PresetBalanced},
	} {
		t.Run(name, func(t *testing.T) {
			args.Addrs, args.Name = addrs, "cluster-v2-"+name
			var instances [2]*AhoCorasick
			for i := range instances {
				ac, err := Create(&args)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ac.Close() })
				instances[i] = ac
			}
			writer, reader := instances[0], instances[1]
			finds := func(want ...string) func() bool {
				return func() bool {
					got, err := reader.Find("he is him")
					slices.Sort(got)
					return err == nil && slices.Equal(got, want)
				}
			}
			if _, err := writer.AddMany([]string{"he", "him"}, nil); err != nil {
				t.Fatal(err)
			}
			if !eventually(t, 5*time.Second, finds("he", "him")) {
				t.Fatal("the other instance does not see the added keywords")
			}
			if _, err := writer.Remove("him"); err != nil {
				t.Fatal(err)
			}
			if !eventually(t, 5*time.Second, finds("he")) {
				t.Fatal("the other instance still sees the removed keyword")
			}
			if err := writer.Flush(); err != nil {
				t.Fatal(err)
			}
			if !eventually(t, 5*time.Second, finds()) {
				t.Fatal("the other instance still sees flushed keywords")
			}
		})
	}
}

func TestClusterV3Reshard(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	opts := &VersionedOptions{Redis: AhoCorasickArgs{Addrs: clusterAddrs(t), Name: "cluster-v3"}, ShardCount: 16}
	writer, reader := openV3Integration(t, ctx, opts), openV3Integration(t, ctx, opts)
	r, err := writer.Replace(ctx, writer.Status().ServingVersion, []string{"he", "him", "한국어"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err = writer.Reshard(ctx, r.Version, 64); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	v3IntegrationWait(t, ctx, reader, r.Version)
	v3IntegrationFind(t, ctx, reader, "he 한국어", []string{"he", "한국어"})
}

// A write must resume soon after a master dies, and none that succeeded may be lost.
// go-redis refreshes its view of the cluster on a timer, so the client setting decides
// how long the outage lasts, not the promotion of the replica.
//
//nolint:gocyclo // One outage is followed from the seed writes to the final word list.
func TestClusterFailover(t *testing.T) {
	addrs := clusterAddrs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	v := openV3Integration(t, ctx, &VersionedOptions{
		Redis: AhoCorasickArgs{Addrs: addrs, Name: "cluster-failover"}, ShardCount: 16,
	})
	var stored []string
	write := func() error {
		attempt, done := context.WithTimeout(ctx, 5*time.Second)
		defer done()
		s, err := v.Snapshot(attempt)
		if err != nil {
			return err
		}
		defer func() { _ = s.Close(attempt) }()
		word := "word-" + strconv.Itoa(len(stored))
		if _, err = v.Add(attempt, s.Version(), word); err == nil {
			stored = append(stored, word)
		}
		return err
	}
	for range 5 {
		if err := write(); err != nil {
			t.Fatal(err)
		}
	}

	master, err := v.client.(*redis.ClusterClient).MasterForKey(ctx, v.key("active"))
	if err != nil {
		t.Fatal(err)
	}
	if err = master.ShutdownNoSave(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	start, failures := time.Now(), 0
	for err = write(); err != nil && time.Since(start) < 90*time.Second; err = write() {
		failures++
		time.Sleep(100 * time.Millisecond)
	}
	recovery := time.Since(start)
	t.Logf("writes resumed after %v and %d failures", recovery.Round(100*time.Millisecond), failures)
	if err != nil || recovery > 30*time.Second {
		t.Fatalf("writes took %v to resume: %v", recovery, err)
	}
	if failures == 0 {
		t.Fatal("no write failed, so the stopped node did not hold the dictionary")
	}
	for range 5 {
		if err = write(); err != nil {
			t.Fatal(err)
		}
	}
	s := v3IntegrationSnapshot(t, ctx, v)
	words := v3IntegrationList(t, ctx, s)
	for _, word := range stored {
		if !slices.Contains(words, word) {
			t.Errorf("%q was reported as stored and is gone", word)
		}
	}
}
