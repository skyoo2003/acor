// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"errors"
	"strings"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
)

func TestRollbackToV1InvalidatesPeers(t *testing.T) {
	for _, mode := range faultModes {
		t.Run(mode.name, func(t *testing.T) {
			addr := miniredis.RunT(t).Addr()
			ac, err := Create(&AhoCorasickArgs{Addr: addr, Name: "faults", SchemaVersion: SchemaV1})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ac.Close() }()
			if _, err := v1Writable(t, ac).Add("old"); err != nil {
				t.Fatal(err)
			}
			if _, err := ac.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: true}); err != nil {
				t.Fatal(err)
			}
			peer := openFaultTest(t, mode.args, addr)
			requireEventually(t, "peer to load", finds(t, peer, "old"))
			if err := ac.RollbackToV1(); err != nil {
				t.Fatal(err)
			}
			requireEventually(t, "peer to drop the deleted dictionary", finds(t, peer))

			if n, err := peer.Add("new"); n != 0 || !errors.Is(err, ErrV1ReadOnly) {
				t.Errorf("Add on a V2 peer = (%d, %v), want ErrV1ReadOnly", n, err)
			}
			if _, err := peer.AddMany([]string{"new"}, &BatchOptions{Mode: BatchModeTransactional}); !errors.Is(err, ErrV1ReadOnly) {
				t.Errorf("AddMany on a V2 peer = %v, want ErrV1ReadOnly", err)
			}
			restarted := openFaultTest(t, AhoCorasickArgs{}, addr)
			if !finds(t, restarted, "old")() {
				t.Error("the V1 data is hidden after a write by a V2 peer")
			}

			// Both documented ways forward make the collection writable again.
			migrate := func() error {
				_, err := restarted.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: true})
				return err
			}
			for _, forward := range []func() error{migrate, peer.Flush} {
				if err := restarted.RollbackToV1(); err != nil {
					t.Fatal(err)
				}
				if err := forward(); err != nil {
					t.Fatal(err)
				}
				if n, err := peer.Add("new"); n != 1 || err != nil {
					t.Errorf("Add = (%d, %v), want (1, nil)", n, err)
				}
			}
		})
	}
}

func TestParallelLargeOverlapFindsBoundaryMatches(t *testing.T) {
	const keyword = "end. start"
	ac := openFaultTest(t, AhoCorasickArgs{}, miniredis.RunT(t).Addr())
	if _, err := ac.Add(keyword); err != nil {
		t.Fatal(err)
	}
	for _, overlap := range []int{10, 40, 60, 80, 100, 150} {
		for pad := range 100 {
			text := strings.Repeat("x", pad) + keyword + strings.Repeat("y", 150)
			opts := &ParallelOptions{ChunkSize: 100, Overlap: overlap, Boundary: ChunkBoundarySentence}
			if got, err := ac.FindParallel(text, opts); err != nil || len(got) != 1 {
				t.Errorf("overlap %d, position %d: FindParallel = (%v, %v)", overlap, pad, got, err)
			}
			index, err := ac.FindIndexParallel(text, opts)
			if at := index[keyword]; err != nil || len(at) != 1 || at[0] != pad {
				t.Errorf("overlap %d, position %d: FindIndexParallel = (%v, %v)", overlap, pad, index, err)
			}
		}
	}
}
