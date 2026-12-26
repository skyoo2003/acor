// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
)

// loseCommits puts Redis back to version, as a failover does when the replica had not
// received the later commits.
func loseCommits(ctx context.Context, t *testing.T, v *VersionedCollection, version Version, lost ...Version) {
	t.Helper()
	if err := v.client.Set(ctx, v.key("active"), string(version), 0).Err(); err != nil {
		t.Fatal(err)
	}
	for _, l := range lost {
		if err := v.client.Del(ctx, v.key("committed:"+string(l)), v.key("gen:"+string(l))).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// After a failover drops commits, the next ones reuse their sequence numbers. An
// instance that serves a lost version must not report a new one as ready.
func TestVersionedWaitIgnoresLostVersion(t *testing.T) {
	for _, commits := range []int{1, 3} {
		t.Run(strconv.Itoa(commits), func(t *testing.T) {
			ctx := context.Background()
			addr := miniredis.RunT(t).Addr()
			reader, writer := openV3NoPoll(t, addr), openV3NoPoll(t, addr)
			initial := writer.Status().ServingVersion
			version, lost := initial, []Version{}
			for i := range commits {
				r, err := writer.Add(ctx, version, "lost"+strconv.Itoa(i))
				if err != nil {
					t.Fatal(err)
				}
				version = r.Version
				lost = append(lost, version)
			}
			waitV3(t, reader, version)

			// Hold the reader on the lost version while the replacement commits.
			reader.refreshMu.Lock()
			loseCommits(ctx, t, writer, initial, lost...)
			kept, err := writer.Add(ctx, initial, "kept")
			if err != nil {
				reader.refreshMu.Unlock()
				t.Fatal(err)
			}
			short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			err = reader.WaitForVersion(short, kept.Version)
			reader.refreshMu.Unlock()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("WaitForVersion on the lost version = %v, want DeadlineExceeded", err)
			}

			waitV3(t, reader, kept.Version)
			got, err := reader.Find(ctx, "lost0 kept")
			if err != nil || len(got) != 1 || got[0] != "kept" {
				t.Fatalf("Find after WaitForVersion = (%v, %v), want [kept]", got, err)
			}
		})
	}
}

func TestVersionedWaitAcceptsLaterCommit(t *testing.T) {
	ctx := context.Background()
	addr := miniredis.RunT(t).Addr()
	reader, writer := openV3NoPoll(t, addr), openV3NoPoll(t, addr)
	first, err := writer.Add(ctx, writer.Status().ServingVersion, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := writer.Add(ctx, first.Version, "second")
	if err != nil {
		t.Fatal(err)
	}
	waitV3(t, reader, second.Version)
	waitV3(t, reader, first.Version)
	if got := reader.Status().ServingVersion; got != second.Version {
		t.Fatalf("serving %s, want the later commit", got)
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
			if err = v.client.Del(ctx, keys...).Err(); err != nil {
				t.Fatal(err)
			}
			if _, err = v.Add(ctx, r.Version, "word"); !errors.Is(err, ErrVersionedCorrupt) {
				t.Errorf("write = %v, want ErrVersionedCorrupt", err)
			}
			_, err = OpenVersioned(ctx, &VersionedOptions{Redis: AhoCorasickArgs{Addr: addr, Name: "no-poll"}})
			if !errors.Is(err, ErrVersionedCorrupt) {
				t.Errorf("open = %v, want ErrVersionedCorrupt", err)
			}
		})
	}
}
