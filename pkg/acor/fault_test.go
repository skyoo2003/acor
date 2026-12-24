// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// faultModes are the V2 modes that differ in what they keep locally.
var faultModes = []struct {
	name string
	args AhoCorasickArgs
}{
	{"uncached", AhoCorasickArgs{}},
	{"cache", AhoCorasickArgs{EnableCache: true}},
	{"preset", AhoCorasickArgs{Preset: PresetBalanced}},
}

func openFaultTest(t *testing.T, args AhoCorasickArgs, addr string) *AhoCorasick { //nolint:gocritic // a copy per instance is the point
	t.Helper()
	args.Addr, args.Name = addr, "faults"
	ac, err := Create(&args)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ac.Close() })
	return ac
}

func finds(t *testing.T, ac *AhoCorasick, want ...string) func() bool {
	return func() bool {
		t.Helper()
		got, err := ac.Find("old new")
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return slices.Equal(got, want)
	}
}

func TestV2WriteLostReply(t *testing.T) {
	writes := []struct {
		name  string
		write func(*AhoCorasick) (int, error)
		want  []string
	}{
		{"add", func(ac *AhoCorasick) (int, error) { return ac.Add("new") }, []string{"new", "old"}},
		{"remove", func(ac *AhoCorasick) (int, error) { return ac.Remove("old") }, []string{}},
	}
	for _, mode := range faultModes {
		for _, w := range writes {
			// go-redis resends the script, which must recognize its own commit.
			t.Run(mode.name+"/"+w.name+"/resent", func(t *testing.T) {
				server := miniredis.RunT(t)
				proxy := newFaultProxy(t, server.Addr())
				ac := openFaultTest(t, mode.args, proxy.addr)
				if _, err := ac.Add("old"); err != nil {
					t.Fatal(err)
				}
				peer := openFaultTest(t, mode.args, server.Addr())
				requireEventually(t, "peer to load", finds(t, peer, "old"))

				proxy.loseNextReply("evalsha")
				if n, err := w.write(ac); n != 1 || err != nil {
					t.Fatalf("write = (%d, %v), want (1, nil)", n, err)
				}
				if !finds(t, ac, w.want...)() {
					t.Fatal("writer still serves the old dictionary")
				}
				requireEventually(t, "peer to see the write", finds(t, peer, w.want...))
			})
			// Without a retry the outcome stays unknown, so everyone has to reload.
			t.Run(mode.name+"/"+w.name+"/unknown", func(t *testing.T) {
				server := miniredis.RunT(t)
				proxy := newFaultProxy(t, server.Addr())
				args := mode.args
				args.MaxRetries = -1
				ac := openFaultTest(t, args, proxy.addr)
				if _, err := ac.Add("old"); err != nil {
					t.Fatal(err)
				}
				peer := openFaultTest(t, mode.args, server.Addr())
				requireEventually(t, "peer to load", finds(t, peer, "old"))

				proxy.loseNextReply("evalsha")
				if _, err := w.write(ac); err == nil {
					t.Fatal("a lost reply without retries must surface")
				}
				if !finds(t, ac, w.want...)() {
					t.Fatal("writer still serves the old dictionary")
				}
				requireEventually(t, "peer to see the write", finds(t, peer, w.want...))
			})
		}
	}
}

func TestCreateKeepsConcurrentFirstWrite(t *testing.T) {
	for _, mode := range faultModes {
		t.Run(mode.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			proxy := newFaultProxy(t, server.Addr())
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			hook := func(req []byte) bool {
				if isCommand(req, "hset") || isCommand(req, "eval") || isCommand(req, "evalsha") {
					once.Do(func() { close(held); <-release })
				}
				return false
			}
			proxy.onRequest.Store(&hook)

			args := mode.args
			args.Addr, args.Name = proxy.addr, "faults"
			created := make(chan error, 1)
			go func() {
				ac, err := Create(&args)
				if err == nil {
					err = ac.Close()
				}
				created <- err
			}()
			<-held

			first := openFaultTest(t, AhoCorasickArgs{}, server.Addr())
			if _, err := first.Add("new"); err != nil {
				t.Fatal(err)
			}
			close(release)
			if err := <-created; err != nil {
				t.Fatal(err)
			}
			if !finds(t, first, "new")() {
				t.Fatal("initialization erased the first write")
			}
		})
	}
}

func TestReconnectRecoversMissedInvalidation(t *testing.T) {
	for _, mode := range faultModes[1:] {
		t.Run(mode.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			proxy := newFaultProxy(t, server.Addr())
			writer := openFaultTest(t, AhoCorasickArgs{}, server.Addr())
			if _, err := writer.Add("old"); err != nil {
				t.Fatal(err)
			}
			reader := openFaultTest(t, mode.args, proxy.addr)
			requireEventually(t, "reader to load", finds(t, reader, "old"))

			proxy.setRefuse(true)
			if _, err := writer.Add("new"); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Remove("old"); err != nil {
				t.Fatal(err)
			}
			if !finds(t, reader, "old")() {
				t.Fatal("reader was not isolated")
			}
			proxy.setRefuse(false)
			requireEventually(t, "reader to reload after resubscribing", finds(t, reader, "new"))
		})
	}
}

// cancelAfterScript cancels the caller's context once a script has returned.
type cancelAfterScript struct{ cancel context.CancelFunc }

func (h cancelAfterScript) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h cancelAfterScript) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h cancelAfterScript) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if cmd.Name() == "evalsha" && err == nil {
			h.cancel()
		}
		return err
	}
}

func TestCanceledCallerStillInvalidatesPeers(t *testing.T) {
	for _, mode := range faultModes {
		t.Run(mode.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			ac := openFaultTest(t, mode.args, server.Addr())
			if _, err := ac.Add("old"); err != nil {
				t.Fatal(err)
			}
			peer := openFaultTest(t, AhoCorasickArgs{EnableCache: true}, server.Addr())
			requireEventually(t, "peer to load", finds(t, peer, "old"))

			client := ac.redisClient
			if preset, ok := ac.ops.(*redisBackedAC); ok {
				client = preset.redisClient
			}
			ctx, cancel := context.WithCancel(context.Background())
			client.AddHook(cancelAfterScript{cancel})
			if n, err := ac.AddContext(ctx, "new"); n != 1 || err != nil {
				t.Fatalf("add = (%d, %v), want (1, nil)", n, err)
			}
			requireEventually(t, "peer to see the write", finds(t, peer, "new", "old"))
		})
	}
}

// A write without a PUBLISH stands in for a message lost on a live connection.
func TestPollRecoversLostInvalidation(t *testing.T) {
	for _, mode := range faultModes[1:] {
		t.Run(mode.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			args := mode.args
			args.InvalidationPollInterval = 20 * time.Millisecond
			ac := openFaultTest(t, args, server.Addr())
			if _, err := ac.Add("old"); err != nil {
				t.Fatal(err)
			}
			if !finds(t, ac, "old")() {
				t.Fatal("own write not visible")
			}
			server.HSet(trieKey("faults"), fieldKeywords, `["new"]`, fieldVersion, "123")
			requireEventually(t, "poll to notice the version", finds(t, ac, "new"))
		})
	}
}

func TestMissingCollectionIsNotEmpty(t *testing.T) {
	for _, mode := range faultModes {
		t.Run(mode.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			args := mode.args
			args.InvalidationPollInterval = 20 * time.Millisecond
			ac := openFaultTest(t, args, server.Addr())
			if _, err := ac.Add("old"); err != nil {
				t.Fatal(err)
			}
			server.FlushAll()

			requireEventually(t, "reads to report the loss", func() bool {
				_, err := ac.Find("old new")
				return errors.Is(err, ErrCollectionMissing)
			})
			if _, err := ac.Add("new"); !errors.Is(err, ErrCollectionMissing) {
				t.Fatalf("Add error = %v, want ErrCollectionMissing", err)
			}
			if _, err := ac.RemoveMany([]string{"old"}, &BatchOptions{Mode: BatchModeTransactional}); !errors.Is(err, ErrCollectionMissing) {
				t.Fatalf("RemoveMany error = %v, want ErrCollectionMissing", err)
			}
			if keys := server.Keys(); len(keys) != 0 {
				t.Fatalf("a failed write created %v", keys)
			}

			// Flush is the explicit way to accept the loss.
			if err := ac.Flush(); err != nil {
				t.Fatal(err)
			}
			if _, err := ac.Add("new"); err != nil {
				t.Fatal(err)
			}
			requireEventually(t, "the new keyword", finds(t, ac, "new"))
		})
	}
}

func TestVersionedOpenRefusesPartialLoss(t *testing.T) {
	for _, lost := range [][]string{{"meta"}, {"meta", "active"}, {"meta", "generations"}} {
		server := miniredis.RunT(t)
		v := openV3Test(t, server, "partial")
		r, err := v.Add(t.Context(), v.Status().ServingVersion, "kept")
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range lost {
			server.Del(v.key(key))
		}
		_, err = OpenVersioned(t.Context(), &VersionedOptions{Redis: AhoCorasickArgs{Addr: server.Addr(), Name: "partial"}})
		if !errors.Is(err, ErrVersionedCorrupt) {
			t.Fatalf("open without %v = %v, want ErrVersionedCorrupt", lost, err)
		}
		if active, err := server.Get(v.key("active")); err == nil && active != string(r.Version) {
			t.Fatalf("open without %v replaced the active version", lost)
		}
	}
}

func TestDeadlineInterruptsUnresponsiveRedis(t *testing.T) {
	const deadline, limit = 100 * time.Millisecond, 2 * time.Second
	within := func(t *testing.T, call func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), deadline)
		defer cancel()
		start := time.Now()
		if err := call(ctx); err == nil {
			t.Fatal("a call without a reply succeeded")
		}
		if took := time.Since(start); took > limit {
			t.Fatalf("a %v deadline took %v", deadline, took)
		}
	}
	t.Run("find", func(t *testing.T) {
		proxy := newFaultProxy(t, miniredis.RunT(t).Addr())
		ac := openFaultTest(t, AhoCorasickArgs{}, proxy.addr)
		proxy.mute.Store(true)
		within(t, func(ctx context.Context) error { _, err := ac.FindContext(ctx, "old"); return err })
	})
	for _, mode := range faultModes[1:] {
		t.Run("create/"+mode.name, func(t *testing.T) {
			proxy := newFaultProxy(t, miniredis.RunT(t).Addr())
			hook := func(req []byte) bool {
				if isCommand(req, "subscribe") {
					proxy.mute.Store(true)
				}
				return false
			}
			proxy.onRequest.Store(&hook)
			args := mode.args
			args.Addr, args.Name = proxy.addr, "faults"
			within(t, func(ctx context.Context) error {
				ac, err := CreateContext(ctx, &args)
				if err == nil {
					_ = ac.Close()
				}
				return err
			})
		})
	}
}

// invalidateEachRead stands in for peers that write faster than a reload finishes.
type invalidateEachRead struct {
	kvStorage
	stale func()
}

func (s *invalidateEachRead) HMGet(ctx context.Context, key string, fields ...string) (map[string]string, error) {
	data, err := s.kvStorage.HMGet(ctx, key, fields...)
	s.stale()
	return data, err
}

func TestPresetReadsFinishDuringConstantWrites(t *testing.T) {
	ac := newTestPresetRedis(t, PresetBalanced)
	if _, err := ac.Add("old"); err != nil {
		t.Fatal(err)
	}
	rb := ac.ops.(*redisBackedAC)
	rb.storage = &invalidateEachRead{rb.storage, rb.markStale}
	rb.markStale()
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		got, err := ac.FindContext(ctx, "old")
		cancel()
		if err != nil || !slices.Equal(got, []string{"old"}) {
			t.Fatalf("Find = %v, %v, want [old]", got, err)
		}
	}
}

// A call made after an invalidation must not share a reload that read Redis before it.
func TestPresetReadAfterInvalidationWaitsForFreshData(t *testing.T) {
	ac := newTestPresetRedis(t, PresetBalanced)
	if _, err := ac.Add("old"); err != nil {
		t.Fatal(err)
	}
	rb, held := holdPreset(t, ac)
	early := startPresetRead(ac, t.Context())
	<-held.started
	if err := rb.redisClient.HSet(t.Context(), trieKey(rb.name), fieldKeywords, `["new"]`, fieldVersion, "123").Err(); err != nil {
		t.Fatal(err)
	}
	rb.markStale()
	type reply struct {
		found []string
		err   error
	}
	late := make(chan reply, 1)
	go func() {
		found, err := ac.Find("old new")
		late <- reply{found, err}
	}()
	awaitPresetWaiters(t, rb)
	close(held.release)
	if err := awaitPresetError(t, early); err != nil {
		t.Fatal(err)
	}
	if got := <-late; got.err != nil || !slices.Equal(got.found, []string{"new"}) {
		t.Fatalf("late Find = %v, %v, want [new]", got.found, got.err)
	}
}
