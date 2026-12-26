// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"strings"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
)

func TestRollbackToV1InvalidatesPeers(t *testing.T) {
	for _, mode := range faultModes[1:] {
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
