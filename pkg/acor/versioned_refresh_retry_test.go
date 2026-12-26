// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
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
