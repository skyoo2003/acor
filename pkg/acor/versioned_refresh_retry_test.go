// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// openV3NoPoll opens a collection that polls too rarely to hide a missing retry.
func openV3NoPoll(t *testing.T, addr string) *VersionedCollection {
	t.Helper()
	v, err := OpenVersioned(context.Background(), &VersionedOptions{
		Redis: AhoCorasickArgs{Addr: addr, Name: "no-poll"}, PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v
}

func requireServes(t *testing.T, v *VersionedCollection, version Version) {
	t.Helper()
	requireEventually(t, "the reader to serve the write", func() bool {
		return v.Status().ServingVersion == version
	})
}

func TestVersionedRefreshRetriesAfterMaintenance(t *testing.T) {
	ctx := context.Background()
	addr := miniredis.RunT(t).Addr()
	reader, writer := openV3NoPoll(t, addr), openV3NoPoll(t, addr)
	// Keep the reader from finishing its refresh before maintenance starts.
	reader.refreshMu.Lock()
	r, err := writer.Add(ctx, writer.Status().ServingVersion, "new")
	if err != nil {
		reader.refreshMu.Unlock()
		t.Fatal(err)
	}
	writer.client.Set(ctx, writer.key(v3Maintenance), "99", 0)
	reader.refreshMu.Unlock()
	requireEventually(t, "a refresh to fail", func() bool { return reader.Status().LastError != "" })

	writer.client.Del(ctx, writer.key(v3Maintenance))
	requireServes(t, reader, r.Version)
	if status := reader.Status(); status.LastError != "" {
		t.Fatalf("LastError = %q after recovery", status.LastError)
	}
}

func TestVersionedReconnectSeesMissedWrite(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	proxy := newFaultProxy(t, server.Addr())
	reader, writer := openV3NoPoll(t, proxy.addr), openV3NoPoll(t, server.Addr())
	requireEventually(t, "both to subscribe", func() bool {
		return writer.client.PubSubNumSub(ctx, writer.key("events")).Val()[writer.key("events")] == 2
	})

	proxy.setRefuse(true)
	r, err := writer.Add(ctx, writer.Status().ServingVersion, "new")
	if err != nil {
		t.Fatal(err)
	}
	proxy.setRefuse(false)
	requireServes(t, reader, r.Version)
}

// cancelOnGet cancels the caller's context while a write reads the manifest.
type cancelOnGet struct{ cancel context.CancelFunc }

func (h cancelOnGet) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h cancelOnGet) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h cancelOnGet) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "get" {
			h.cancel()
		}
		return next(ctx, cmd)
	}
}

func TestVersionedCanceledCallReleasesLease(t *testing.T) {
	calls := map[string]func(context.Context, *VersionedCollection) error{
		"write": func(ctx context.Context, v *VersionedCollection) error {
			_, err := v.Add(ctx, v.Status().ServingVersion, "new")
			return err
		},
		"reshard": func(ctx context.Context, v *VersionedCollection) error {
			_, err := v.Reshard(ctx, v.Status().ServingVersion, 2)
			return err
		},
		"snapshot": func(ctx context.Context, v *VersionedCollection) error {
			_, err := v.Snapshot(ctx)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			bg := context.Background()
			addr := miniredis.RunT(t).Addr()
			v, observer := openV3NoPoll(t, addr), openV3NoPoll(t, addr)
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			// Let the refresh that the first subscription triggers pass, so that only
			// the call under test reaches the hook.
			v.refreshMu.Lock()
			defer v.refreshMu.Unlock()
			v.client.AddHook(cancelOnGet{cancel})
			if err := call(ctx, v); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want Canceled", err)
			}
			for _, set := range []string{"writers", "leases"} {
				if n := observer.client.ZCard(bg, v.key(set)).Val(); n != 0 {
					t.Errorf("%d leases left in %s", n, set)
				}
			}
			if _, err := observer.Prune(bg); err != nil {
				t.Errorf("Prune after a canceled call: %v", err)
			}
		})
	}
}

// dropAcquireReply loses the reply to the next lease request, and calls onResend
// before go-redis's second copy reaches Redis.
func dropAcquireReply(proxy *faultProxy, set string, onResend func()) {
	var seen atomic.Int32
	hook := func(req []byte) bool {
		if !bytes.Contains(req, []byte("return {active,member}")) || !bytes.Contains(req, []byte("}:"+set+"\r\n")) {
			return false
		}
		n := seen.Add(1)
		if n == 2 && onResend != nil {
			onResend()
		}
		return n == 1
	}
	proxy.onRequest.Store(&hook)
}

func openV3Proxied(t *testing.T, retries int) (v, observer *VersionedCollection, proxy *faultProxy) {
	t.Helper()
	server := miniredis.RunT(t)
	proxy = newFaultProxy(t, server.Addr())
	v, err := OpenVersioned(context.Background(), &VersionedOptions{PollInterval: time.Hour,
		Redis: AhoCorasickArgs{Addr: proxy.addr, Name: "no-poll", MaxRetries: retries}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	return v, openV3NoPoll(t, server.Addr()), proxy
}

func TestVersionedLostLeaseReplyIsReleased(t *testing.T) {
	calls := map[string]func(*VersionedCollection) error{
		"writers": func(v *VersionedCollection) error {
			_, err := v.Add(context.Background(), v.Status().ServingVersion, "new")
			return err
		},
		"leases": func(v *VersionedCollection) error {
			_, err := v.Snapshot(context.Background())
			return err
		},
	}
	for set, call := range calls {
		t.Run(set, func(t *testing.T) {
			ctx := context.Background()
			v, observer, proxy := openV3Proxied(t, -1)
			count := func() int64 { return observer.client.ZCard(ctx, v.key(set)).Val() }
			// The observer's own lease must survive the cleanup.
			kept, _, err := observer.acquire(ctx, "", set == "writers")
			if err != nil {
				t.Fatal(err)
			}
			dropAcquireReply(proxy, set, nil)
			if err := call(v); err == nil {
				t.Fatal("a lost reply without retries must surface")
			}
			requireEventually(t, "the unanswered lease to be released", func() bool { return count() == 1 })
			if err := kept.check(ctx); err != nil {
				t.Fatalf("another lease was released: %v", err)
			}
			if err := kept.close(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := observer.Prune(ctx); err != nil {
				t.Fatalf("Prune = %v", err)
			}
		})
	}
}

func TestVersionedResentLeaseConflictLeavesNothing(t *testing.T) {
	ctx := context.Background()
	v, observer, proxy := openV3Proxied(t, 1)
	expected := v.Status().ServingVersion
	dropAcquireReply(proxy, "writers", func() {
		if _, err := observer.Add(ctx, expected, "other"); err != nil {
			t.Error(err)
		}
	})
	if _, err := v.Add(ctx, expected, "new"); !errors.Is(err, ErrConcurrencyConflict) {
		t.Fatalf("err = %v, want ErrConcurrencyConflict", err)
	}
	if n := observer.client.ZCard(ctx, v.key("writers")).Val(); n != 0 {
		t.Fatalf("%d writer leases left", n)
	}
}
