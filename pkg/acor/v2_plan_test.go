// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

// fullOutputs computes the complete outputs hash for a keyword set from scratch,
// the way every write did before planning was limited to the states that change.
func fullOutputs(keywords []string) (prefixes []string, outputs map[string][]string) {
	keywordSet, prefixSet := map[string]struct{}{}, map[string]struct{}{"": {}}
	for _, kw := range keywords {
		keywordSet[kw] = struct{}{}
		for i := range kw {
			prefixSet[kw[:i]] = struct{}{}
		}
		prefixSet[kw] = struct{}{}
	}
	outputs = map[string][]string{}
	for p := range prefixSet {
		if outs := computeOutputs(p, prefixSet, newKeywordIndex(keywordSet)); len(outs) > 0 {
			outputs[p] = outs
		}
	}
	return slices.Sorted(maps.Keys(prefixSet)), outputs
}

// The outputs hash must hold exactly what a full recomputation gives after any
// sequence of writes: older instances sharing the collection still match from it.
func TestPlansKeepTheOutputsHashComplete(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // G404: reproducible test input.
	// Few letters, so that keywords are often suffixes and prefixes of others.
	alphabet := []string{"a", "b", "한", "é", "\xff"}
	word := func() string {
		w := ""
		for range 1 + rng.IntN(5) {
			w += alphabet[rng.IntN(len(alphabet))]
		}
		return w
	}
	for range 50 {
		snap := &trieSnapshot{Prefixes: []string{""}}
		stored := map[string][]string{}
		for step := range 30 {
			batch := []string{word(), word(), word()}[:1+rng.IntN(3)]
			if rng.IntN(3) > 0 {
				outputs, _ := planAddMany(snap, batch)
				maps.Copy(stored, outputs)
			} else if outputs, removed := planRemoveMany(snap, batch); len(removed) > 0 {
				stored = outputs
			}
			prefixes, want := fullOutputs(snap.Keywords)
			if !maps.EqualFunc(stored, want, slices.Equal) {
				t.Fatalf("step %d, keywords %q:\nstored %q\nwant   %q", step, snap.Keywords, stored, want)
			}
			if got := slices.Sorted(slices.Values(snap.Prefixes)); !slices.Equal(got, prefixes) {
				t.Fatalf("step %d: prefixes %q, want %q", step, got, prefixes)
			}
		}
	}
}

// Every output an Add sends is an HSET inside a script that blocks the server.
func TestPlanAddSendsOnlyChangedOutputs(t *testing.T) {
	snap := &trieSnapshot{Prefixes: []string{""}}
	planAddMany(snap, []string{"she", "ushers", "other"})
	for i := range 1000 {
		planAdd(snap, fmt.Sprintf("keyword%d", i))
	}
	outputs, _ := planAdd(snap, "he")
	want := map[string][]string{"he": {"he"}, "she": {"she", "he"}, "ushe": {"she", "he"}, "othe": {"he"}}
	if !maps.EqualFunc(outputs, want, slices.Equal) {
		t.Fatalf("outputs = %q, want %q", outputs, want)
	}
}

func BenchmarkPlan(b *testing.B) {
	for _, n := range []int{1000, 5000, 10000} {
		rng := rand.New(rand.NewPCG(1, uint64(n))) //nolint:gosec // G404: reproducible benchmark input.
		words := make([]string, n)
		for i := range words {
			w := make([]byte, 4+rng.IntN(9))
			for j := range w {
				w[j] = byte('a' + rng.IntN(26)) //nolint:gosec // G115: below 26.
			}
			words[i] = string(w)
		}
		base := &trieSnapshot{Prefixes: []string{""}}
		planAddMany(base, words)
		b.Run(fmt.Sprintf("add/%dkw", n), func(b *testing.B) {
			for b.Loop() {
				snap := *base
				planAdd(&snap, "zzextra")
			}
		})
		b.Run(fmt.Sprintf("remove/%dkw", n), func(b *testing.B) {
			for b.Loop() {
				snap := *base
				planRemove(&snap, words[0])
			}
		})
	}
}
