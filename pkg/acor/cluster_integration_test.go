// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func integrationAddrs(t *testing.T, env string) []string {
	t.Helper()
	addrs := os.Getenv(env)
	if addrs == "" {
		t.Skip(env + " not set; start the nodes with scripts/start-cluster.sh")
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

// While a slot moves, its keys are split between two nodes. Reads must stay right, and a
// write may fail but not be lost.
func TestClusterSlotMigration(t *testing.T) {
	addrs := clusterAddrs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cluster := redis.NewClusterClient(&redis.ClusterOptions{Addrs: addrs})
	defer func() { _ = cluster.Close() }()

	v2, err := Create(&AhoCorasickArgs{Addrs: addrs, Name: "cluster-slot"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v2.Close() }()
	v3 := openV3Integration(t, ctx, &VersionedOptions{
		Redis: AhoCorasickArgs{Addrs: addrs, Name: "cluster-slot"}, ShardCount: 16,
	})
	for name, tc := range map[string]struct {
		key  string
		add  func(word string) error
		find func(text string) ([]string, error)
	}{
		"V2": {trieKey("cluster-slot"), func(word string) error { _, err := v2.Add(word); return err }, v2.Find},
		"V3 dictionary": {v3.key("active"), func(word string) error { return addToLatest(ctx, v3, word) },
			func(text string) ([]string, error) { return v3.Find(ctx, text) }},
		"V3 shard": {v3.shardKey(3, "manifests"), func(word string) error { return addToLatest(ctx, v3, word) },
			func(text string) ([]string, error) { return v3.Find(ctx, text) }},
	} {
		t.Run(name, func(t *testing.T) {
			stored := []string{"seed"}
			finds := func(word string) bool {
				got, err := tc.find(word)
				return err == nil && slices.Equal(got, []string{word})
			}
			if err := tc.add("seed"); err != nil {
				t.Fatal(err)
			}
			if !eventually(t, 10*time.Second, func() bool { return finds("seed") }) {
				t.Fatal("the first write does not show")
			}
			moveSlot(t, ctx, cluster, tc.key, func() {
				for i := range 5 {
					word := "moving-" + strconv.Itoa(i)
					if err := tc.add(word); err == nil {
						stored = append(stored, word)
					}
					if !finds("seed") {
						t.Error("the first word does not match during the move")
					}
				}
			})
			if !eventually(t, 10*time.Second, func() bool { return tc.add("after") == nil }) {
				t.Fatal("writes do not work after the move")
			}
			for _, word := range append(stored, "after") {
				if !eventually(t, 10*time.Second, func() bool { return finds(word) }) {
					t.Errorf("%q was reported as stored and is gone", word)
				}
			}
		})
	}
}

func moveSlot(t *testing.T, ctx context.Context, c *redis.ClusterClient, key string, halfway func()) {
	t.Helper()
	do := func(node *redis.Client, args ...any) {
		if err := node.Do(ctx, args...).Err(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	slot := c.ClusterKeySlot(ctx, key).Val()
	from, err := c.MasterForKey(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	to := from
	for i := 0; to.String() == from.String(); i++ {
		if to, err = c.MasterForKey(ctx, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	fromID, toID := from.ClusterMyID(ctx).Val(), to.ClusterMyID(ctx).Val()
	host, port, err := net.SplitHostPort(to.Options().Addr)
	if err != nil {
		t.Fatal(err)
	}
	move := func(count int) (moved int) {
		keys, err := from.ClusterGetKeysInSlot(ctx, int(slot), count).Result()
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range keys {
			do(from, "migrate", host, port, k, 0, 5000)
		}
		return len(keys)
	}

	do(to, "cluster", "setslot", slot, "importing", fromID)
	do(from, "cluster", "setslot", slot, "migrating", toID)
	move(1)
	if from.ClusterCountKeysInSlot(ctx, int(slot)).Val() == 0 {
		t.Fatalf("slot %d has a single key, so it cannot be split", slot)
	}
	halfway()
	for move(100) > 0 {
	}
	do(to, "cluster", "setslot", slot, "node", toID)
	do(from, "cluster", "setslot", slot, "node", toID)
}

func addToLatest(ctx context.Context, v *VersionedCollection, word string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := v.Snapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close(ctx) }()
	_, err = v.Add(ctx, s.Version(), word)
	return err
}

func TestClusterLostWrites(t *testing.T) {
	testLostWrites(t, &AhoCorasickArgs{Addrs: clusterAddrs(t)}, func(ctx context.Context, replica *redis.Client) error {
		return replica.Do(ctx, "cluster", "failover", "takeover").Err()
	})
}

func TestSentinelLostWrites(t *testing.T) {
	args := &AhoCorasickArgs{Addrs: integrationAddrs(t, "ACOR_INTEGRATION_SENTINEL_ADDRS"), MasterName: "mymaster"}
	testLostWrites(t, args, func(ctx context.Context, _ *redis.Client) error {
		sentinel := redis.NewSentinelClient(&redis.Options{Addr: args.Addrs[0]})
		defer func() { _ = sentinel.Close() }()
		return sentinel.Failover(ctx, args.MasterName).Err()
	})
}

// A master cut off from its replica still takes writes from the clients that reach it.
// Redis drops them when the replica is promoted.
func testLostWrites(t *testing.T, args *AhoCorasickArgs, promote func(context.Context, *redis.Client) error) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	opts := &VersionedOptions{Redis: *args, ShardCount: 1, PollInterval: 500 * time.Millisecond}
	opts.Redis.Name = "lost-writes"
	v3 := openV3Integration(t, ctx, opts)
	master := dictionaryMaster(t, ctx, v3)

	v2Args := *args
	v2Args.EnableCache = true
	// On Cluster, a demoted master keeps the subscription open, so only a poll finds the change.
	v2Args.InvalidationPollInterval = opts.PollInterval
	v2Args.Name = nameOnMaster(t, ctx, v3.client, master)
	v2, err := Create(&v2Args)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v2.Close() }()
	add := func(word string) error {
		_, errV2 := v2.Add(word)
		return errors.Join(errV2, addToLatest(ctx, v3, word))
	}
	finds := func(want ...string) func() bool {
		return func() bool {
			fromV2, errV2 := v2.Find("kept lost after")
			fromV3, errV3 := v3.Find(ctx, "kept lost after")
			slices.Sort(fromV2)
			slices.Sort(fromV3)
			return errV2 == nil && errV3 == nil && slices.Equal(fromV2, want) && slices.Equal(fromV3, want)
		}
	}

	if err = add("kept"); err != nil {
		t.Fatal(err)
	}
	if n, waitErr := master.Wait(ctx, 1, 10*time.Second).Result(); n != 1 {
		t.Fatalf("%d replicas hold the first write: %v", n, waitErr)
	}
	replica := cutReplication(t, ctx, v3)
	for _, word := range []string{"lost", "lost-2", "lost-3"} {
		if err = add(word); err != nil {
			t.Fatal(err)
		}
	}
	if !eventually(t, 10*time.Second, finds("kept", "lost")) {
		t.Fatal("the cut-off master does not serve its own write")
	}
	// This instance keeps serving the lost writes until resume is called.
	reader := openV3Integration(t, ctx, opts)
	reader.refreshMu.Lock()
	resume := sync.OnceFunc(reader.refreshMu.Unlock)
	defer resume()
	if err = promote(ctx, replica); err != nil {
		t.Fatal(err)
	}
	if !eventually(t, 30*time.Second, finds("kept")) {
		t.Fatal("an instance still serves words that the new master does not hold")
	}
	if !eventually(t, 10*time.Second, func() bool { return add("after") == nil }) {
		t.Fatal("writes do not work on the new master")
	}
	if !eventually(t, 10*time.Second, finds("after", "kept")) {
		t.Fatal("an instance does not see the write to the new master")
	}
	testWaitAfterLostWrites(t, ctx, reader, v3.Status().ServingVersion, resume)
}

// reader serves the last of several lost writes until resume is called. The version
// after has a lower sequence than that write.
func testWaitAfterLostWrites(t *testing.T, ctx context.Context, reader *VersionedCollection, after Version, resume func()) {
	t.Helper()
	wait := func(timeout time.Duration) error {
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return reader.WaitForVersion(waitCtx, after)
	}
	if !eventually(t, 10*time.Second, func() bool {
		err := wait(500 * time.Millisecond)
		if err == nil {
			t.Fatal("WaitForVersion accepts an instance that serves lost writes")
		}
		return errors.Is(err, context.DeadlineExceeded)
	}) {
		t.Fatal("the instance cannot reach the new master")
	}
	resume()
	if err := wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	got, err := reader.Find(ctx, "kept lost after")
	if err != nil || len(got) != 2 || slices.Contains(got, "lost") {
		t.Fatalf("Find after WaitForVersion = (%v, %v), want kept and after", got, err)
	}
}

func nameOnMaster(t *testing.T, ctx context.Context, client redis.UniversalClient, master *redis.Client) string {
	t.Helper()
	c, ok := client.(*redis.ClusterClient)
	for i := 0; ; i++ {
		name := "lost-writes-" + strconv.Itoa(i)
		if !ok {
			return name
		}
		node, err := c.MasterForKey(ctx, trieKey(name))
		if err != nil {
			t.Fatal(err)
		}
		if node.String() == master.String() {
			return name
		}
	}
}

func cutReplication(t *testing.T, ctx context.Context, v *VersionedCollection) *redis.Client {
	t.Helper()
	fields := make(map[string]string)
	for pair := range strings.SplitSeq(masterInfo(t, ctx, v, "slave0"), ",") {
		name, value, _ := strings.Cut(pair, "=")
		fields[name] = value
	}
	replica := redis.NewClient(&redis.Options{Addr: net.JoinHostPort(fields["ip"], fields["port"])})
	t.Cleanup(func() {
		if err := replica.ConfigSet(context.Background(), "masterauth", "").Err(); err != nil {
			t.Error(err)
		}
		_ = replica.Close()
	})
	if err := replica.ConfigSet(ctx, "masterauth", "wrong").Err(); err != nil {
		t.Fatal(err)
	}
	if err := dictionaryMaster(t, ctx, v).ClientKillByFilter(ctx, "type", "replica").Err(); err != nil {
		t.Fatal(err)
	}
	if !eventually(t, 10*time.Second, func() bool {
		return masterInfo(t, ctx, v, "connected_slaves") == "0"
	}) {
		t.Fatal("the replica is still connected")
	}
	return replica
}

func TestClusterFailover(t *testing.T) {
	testFailover(t, &AhoCorasickArgs{Addrs: clusterAddrs(t)})
}

func TestSentinelFailover(t *testing.T) {
	testFailover(t, &AhoCorasickArgs{
		Addrs: integrationAddrs(t, "ACOR_INTEGRATION_SENTINEL_ADDRS"), MasterName: "mymaster",
	})
}

// An unresponsive master looks like a node behind a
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

//nolint:gocyclo // One outage is followed from the seed writes to the final word list.
func followOutage(t *testing.T, args *AhoCorasickArgs, atLeast time.Duration, outage ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	opts := &VersionedOptions{Redis: *args, ShardCount: 16}
	v, reader := openV3Integration(t, ctx, opts), openV3Integration(t, ctx, opts)
	var stored []string
	write := func() error {
		word := "word-" + strconv.Itoa(len(stored))
		err := addToLatest(ctx, v, word)
		if err == nil {
			stored = append(stored, word)
		}
		return err
	}
	for range 5 {
		if err := write(); err != nil {
			t.Fatal(err)
		}
	}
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
