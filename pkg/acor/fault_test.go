// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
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
