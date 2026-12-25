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

// integrationAddrs gates the tests that need several disposable nodes. Start them with
// scripts/start-cluster.sh, and again for every run: the tests stop masters.
func integrationAddrs(t *testing.T, env string) []string {
	t.Helper()
	addrs := os.Getenv(env)
	if addrs == "" {
		t.Skip(env + " not set; skipping multi-node test")
	}
	return strings.Split(addrs, ",")
}

func clusterAddrs(t *testing.T) []string {
	t.Helper()
	return integrationAddrs(t, "ACOR_INTEGRATION_CLUSTER_ADDRS")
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

func TestClusterFailover(t *testing.T) {
	testFailover(t, &AhoCorasickArgs{Addrs: clusterAddrs(t)})
}

func TestSentinelFailover(t *testing.T) {
	testFailover(t, &AhoCorasickArgs{
		Addrs: integrationAddrs(t, "ACOR_INTEGRATION_SENTINEL_ADDRS"), MasterName: "mymaster",
	})
}

// A write must resume soon after a master is lost, and none that succeeded may be gone.
// A stopped master refuses connections. An unresponsive one looks like a node behind a
// network partition: it answers nobody, then comes back believing it is still the master.
func testFailover(t *testing.T, args *AhoCorasickArgs) {
	const silence = 25 * time.Second
	t.Run("unresponsive", func(t *testing.T) {
		args.Name = "failover-unresponsive"
		followOutage(t, args, silence+5*time.Second, "debug", "sleep", silence.Seconds())
	})
	t.Run("stopped", func(t *testing.T) {
		args.Name = "failover-stopped"
		followOutage(t, args, 0, "shutdown", "nosave")
	})
}

// followOutage sends the command that takes the master away, and keeps writing until
// writes work again and the given time has passed.
//
//nolint:gocyclo // One outage is followed from the seed writes to the final word list.
func followOutage(t *testing.T, args *AhoCorasickArgs, atLeast time.Duration, outage ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	opts := &VersionedOptions{Redis: *args, ShardCount: 16}
	v, reader := openV3Integration(t, ctx, opts), openV3Integration(t, ctx, opts)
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
	// The replica may be the master that an earlier outage took away.
	if !eventually(t, 30*time.Second, func() bool {
		return strings.Contains(masterInfo(t, ctx, v, "slave0"), "state=online")
	}) {
		t.Fatal("the master has no replica to promote")
	}

	before, start := masterInfo(t, ctx, v, "tcp_port"), time.Now()
	// The error is ignored, because a master that goes away does not reply. The deadline
	// keeps go-redis from repeating the command on the next master.
	command, done := context.WithTimeout(ctx, time.Second)
	defer done()
	_ = dictionaryMaster(t, ctx, v).Do(command, outage...).Err()
	err := write()
	for ; err != nil && time.Since(start) < 90*time.Second; err = write() {
		time.Sleep(100 * time.Millisecond)
	}
	recovery := time.Since(start)
	t.Logf("writes resumed after %v", recovery.Round(100*time.Millisecond))
	if err != nil || recovery > 45*time.Second {
		t.Fatalf("writes took %v to resume: %v", recovery, err)
	}
	if masterInfo(t, ctx, v, "tcp_port") == before {
		t.Fatalf("the node on port %s is still the master, so nothing was tested", before)
	}
	// A write may fail while the old master comes back, but not be lost.
	for time.Since(start) < atLeast {
		_ = write()
		time.Sleep(100 * time.Millisecond)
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
	v3IntegrationWait(t, ctx, reader, s.Version())
}

func dictionaryMaster(t *testing.T, ctx context.Context, v *VersionedCollection) *redis.Client {
	t.Helper()
	c, ok := v.client.(*redis.ClusterClient)
	if !ok {
		return v.client.(*redis.Client)
	}
	node, err := c.MasterForKey(ctx, v.key("active"))
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func masterInfo(t *testing.T, ctx context.Context, v *VersionedCollection, field string) string {
	t.Helper()
	info, err := dictionaryMaster(t, ctx, v).InfoMap(ctx).Result()
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range info {
		if value, ok := section[field]; ok {
			return value
		}
	}
	return ""
}
