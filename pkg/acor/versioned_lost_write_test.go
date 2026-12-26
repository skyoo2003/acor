// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
)

// After a failover drops the newest commit, the next commit gets the same sequence.
// The instance that serves the lost version must not report the new one as ready.
func TestVersionedWaitIgnoresLostVersion(t *testing.T) {
	ctx := context.Background()
	addr := miniredis.RunT(t).Addr()
	reader, writer := openV3NoPoll(t, addr), openV3NoPoll(t, addr)
	initial := writer.Status().ServingVersion
	lost, err := writer.Add(ctx, initial, "lost")
	if err != nil {
		t.Fatal(err)
	}
	waitV3(t, reader, lost.Version)

	// Hold the reader on the lost version while the replacement commits.
	reader.refreshMu.Lock()
	writer.client.Set(ctx, writer.key("active"), string(initial), 0)
	kept, err := writer.Add(ctx, initial, "kept")
	reader.refreshMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitV3(t, reader, kept.Version)
	got, err := reader.Find(ctx, "lost kept")
	if err != nil || len(got) != 1 || got[0] != "kept" {
		t.Fatalf("Find after WaitForVersion = (%v, %v), want [kept]", got, err)
	}
}

func TestVersionedMissingDataIsCorrupt(t *testing.T) {
	ctx := context.Background()
	for _, record := range []string{"chunk:", "gen:"} {
		t.Run(record, func(t *testing.T) {
			addr := miniredis.RunT(t).Addr()
			v := openV3NoPoll(t, addr)
			r, err := v.Add(ctx, v.Status().ServingVersion, "word")
			if err != nil {
				t.Fatal(err)
			}
			keys, err := v.client.Keys(ctx, "*"+record+"*").Result()
			if err != nil || len(keys) == 0 {
				t.Fatalf("keys = (%v, %v)", keys, err)
			}
			if err := v.client.Del(ctx, keys...).Err(); err != nil {
				t.Fatal(err)
			}
			if _, err := v.Add(ctx, r.Version, "word"); !errors.Is(err, ErrVersionedCorrupt) {
				t.Errorf("write = %v, want ErrVersionedCorrupt", err)
			}
			_, err = OpenVersioned(ctx, &VersionedOptions{Redis: AhoCorasickArgs{Addr: addr, Name: "no-poll"}})
			if !errors.Is(err, ErrVersionedCorrupt) {
				t.Errorf("open = %v, want ErrVersionedCorrupt", err)
			}
		})
	}
}
