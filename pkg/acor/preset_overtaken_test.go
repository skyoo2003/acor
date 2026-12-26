// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"sync/atomic"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// afterCommand runs fn once, after Redis has executed name and before the caller
// sees the reply. fn may itself send name.
type afterCommand struct {
	name string
	ran  atomic.Bool
	fn   func()
}

func (h *afterCommand) after(cmd redis.Cmder, err error) {
	if err == nil && cmd.Name() == h.name && h.ran.CompareAndSwap(false, true) {
		h.fn()
	}
}

func (h *afterCommand) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *afterCommand) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		err := next(ctx, cmds)
		for _, cmd := range cmds {
			h.after(cmd, err)
		}
		return err
	}
}
func (h *afterCommand) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		h.after(cmd, err)
		return err
	}
}

// A write whose reply arrives after a newer write was already handled must not put
// its own, older dictionary back.
func TestPresetOvertakenWriteStaysCurrent(t *testing.T) {
	writes := []struct {
		name  string
		reply string
		write func(*AhoCorasick) error
		want  []string
	}{
		{"add", "evalsha", func(ac *AhoCorasick) error { _, err := ac.Add("old"); return err }, []string{"new", "old"}},
		{"remove", "evalsha", func(ac *AhoCorasick) error { _, err := ac.Remove("seed"); return err }, []string{"new"}},
		{"batch", "evalsha", func(ac *AhoCorasick) error {
			_, err := ac.AddMany([]string{"old"}, &BatchOptions{Mode: BatchModeTransactional})
			return err
		}, []string{"new", "old"}},
		{"flush", "del", func(ac *AhoCorasick) error { return ac.Flush() }, []string{"new"}},
	}
	for _, w := range writes {
		for _, sameInstance := range []bool{false, true} {
			name := w.name + "/peer"
			if sameInstance {
				name = w.name + "/same instance"
			}
			t.Run(name, func(t *testing.T) {
				addr := miniredis.RunT(t).Addr()
				peer := openFaultTest(t, AhoCorasickArgs{}, addr)
				if _, err := peer.Add("seed"); err != nil {
					t.Fatal(err)
				}
				ac := openFaultTest(t, AhoCorasickArgs{Preset: PresetBalanced}, addr)
				preset := ac.ops.(*redisBackedAC)
				hook := &afterCommand{name: w.reply, fn: func() {
					newer := peer
					if sameInstance {
						newer = ac
					}
					if n, err := newer.Add("new"); n != 1 || err != nil {
						t.Errorf("newer write = (%d, %v)", n, err)
					}
					requireEventually(t, "the newer write to be handled", func() bool {
						return sameInstance || preset.serving.Load() == nil
					})
				}}
				preset.redisClient.AddHook(hook)
				if err := w.write(ac); err != nil {
					t.Fatal(err)
				}
				if !hook.ran.Load() {
					t.Fatal("the newer write never ran")
				}
				if !finds(t, ac, w.want...)() {
					got, _ := ac.Find("old new")
					t.Fatalf("found %v, want %v", got, w.want)
				}
			})
		}
	}
}
