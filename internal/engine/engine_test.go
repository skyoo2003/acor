// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// allPresets is every user-selectable preset. Optimizations must never change
// match results, so every case below is asserted against all three.
var allPresets = []Preset{PresetSpeed, PresetBalanced, PresetMemoryEfficient}

func keywordSet(kws ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(kws))
	for _, kw := range kws {
		m[kw] = struct{}{}
	}
	return m
}

// bruteFindIndex is a naive O(n*m) reference: every rune-aligned occurrence of
// each keyword. Aho-Corasick reports every occurrence (overlaps included), so
// this is the ground truth for both Find and FindIndex.
func bruteFindIndex(keywords map[string]struct{}, text string) map[string][]int {
	runes := []rune(text)
	m := make(map[string][]int)
	for kw := range keywords {
		kwr := []rune(kw)
		if len(kwr) == 0 {
			continue
		}
		for i := 0; i+len(kwr) <= len(runes); i++ {
			if string(runes[i:i+len(kwr)]) == kw {
				m[kw] = append(m[kw], i)
			}
		}
	}
	return m
}

func bruteFind(keywords map[string]struct{}, text string) []string {
	idx := bruteFindIndex(keywords, text)
	out := make([]string, 0)
	for kw, starts := range idx {
		for range starts {
			out = append(out, kw)
		}
	}
	sort.Strings(out)
	return out
}

func sortedStrings(s []string) []string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	return c
}

func TestEngineResultInvariance(t *testing.T) {
	cases := []struct {
		name     string
		keywords []string
		text     string
	}{
		{"empty-text", []string{"he", "she"}, ""},
		{"no-match", []string{"abc", "xyz"}, "the quick brown fox"},
		{"overlapping", []string{"he", "she", "his", "hers", "hello"}, "ushers say hello to his heroes"},
		// Input must exit the "ab" state on an in-alphabet rune to exercise the
		// Speed DFA's fail-fallback row; "abab" does, a text like "abracadabra"
		// dodges it (always leaving "ab" via an out-of-alphabet rune).
		{"single-char", []string{"a", "b", "ab"}, "abab"},
		{"repeats", []string{"na"}, "bananana"},
		{"multibyte-hangul", []string{"한국", "국어", "안녕"}, "안녕 한국어 공부"},
		{"multibyte-emoji", []string{"🙂", "🙂🙂"}, "hi 🙂🙂 there 🙂"},
		{"mixed-alphabet", []string{"café", "안녕", "ab"}, "un café 안녕 abc"},
		{"out-of-alphabet", []string{"cat"}, "a cat zzz ☃ cat"},
		{"prefix-chain", []string{"a", "aa", "aaa"}, "aaaa"},
		// A suffix chain (each keyword a suffix of the next) is what walks the
		// output-link chain to full depth: landing on "aaaw" must report "aaw",
		// "aw" and "w" too. A prefix chain never exercises more than one link.
		{"suffix-chain", []string{"w", "aw", "aaw", "aaaw"}, "aaaw aw baaaw"},
	}

	for _, tc := range cases {
		kws := keywordSet(tc.keywords...)
		wantFind := bruteFind(kws, tc.text)
		wantIndex := bruteFindIndex(kws, tc.text)
		for _, p := range allPresets {
			t.Run(tc.name+"/"+p.String(), func(t *testing.T) {
				e := New(p)
				e.Build(kws)

				gotFind := sortedStrings(e.Find(tc.text))
				if len(gotFind) != 0 || len(wantFind) != 0 {
					if !reflect.DeepEqual(gotFind, wantFind) {
						t.Errorf("Find = %v, want %v", gotFind, wantFind)
					}
				}

				gotIndex := e.FindIndex(tc.text)
				if len(gotIndex) == 0 && len(wantIndex) == 0 {
					return // nil vs empty map are equivalent
				}
				if !reflect.DeepEqual(gotIndex, wantIndex) {
					t.Errorf("FindIndex = %v, want %v", gotIndex, wantIndex)
				}
			})
		}
	}
}

// TestOutputStorageStaysLinear pins the bound that output links exist for. Eager
// suffix merging copied each state's whole output list into every state that
// failed to it, so a suffix-nested dictionary stored O(n^2) keyword entries —
// 500 keywords produced 125,250. Each keyword now occupies exactly one state's
// own slot, so the total is n regardless of nesting.
//
// The assertion is on storage rather than time because that is what regressed:
// a reintroduced merge would still return the right matches.
func TestOutputStorageStaysLinear(t *testing.T) {
	for _, n := range []int{10, 100, 500} {
		// w, aw, aaw, aaaw, ...: every keyword is a suffix of the next.
		kws := make(map[string]struct{}, n)
		kw := "w"
		for i := 0; i < n; i++ {
			kws[kw] = struct{}{}
			kw = "a" + kw
		}

		t.Run(fmt.Sprintf("%dkw", n), func(t *testing.T) {
			se := newSpeedEngine()
			se.buildFromKeywords(kws)
			if got := countAssigned(se.out.own); got != n {
				t.Errorf("speedEngine stored %d keyword entries, want %d", got, n)
			}

			be := newBalancedEngine(defaultBandDepth)
			be.buildFromKeywords(kws)
			if got := countAssigned(be.banded.dat.out.own); got != n {
				t.Errorf("balancedEngine stored %d keyword entries, want %d", got, n)
			}

			// Deepest keyword present means the whole chain must be reported.
			deepest := kw[1:]
			for _, p := range allPresets {
				e := New(p)
				e.Build(kws)
				if got := len(e.Find(deepest)); got != n {
					t.Errorf("preset %v: Find(deepest) reported %d matches, want %d", p, got, n)
				}
				if got := e.Info().Keywords; got != n {
					t.Errorf("preset %v: Info().Keywords = %d, want %d", p, got, n)
				}
			}
		})
	}
}

// TestCollidingKeywordsCountOnce pins how distinct keywords that decode to the
// same rune path land in the automaton. Invalid UTF-8 is an accepted input and
// each invalid byte decodes to RuneError, so "\xff" and "\xfe" share one
// terminal state: the last write wins and every preset counts one keyword.
// Interning a second id for the same terminal would orphan a table entry and
// skew Info().Keywords per preset.
func TestCollidingKeywordsCountOnce(t *testing.T) {
	kws := keywordSet("\xff", "\xfe")
	for _, p := range allPresets {
		t.Run(p.String(), func(t *testing.T) {
			e := New(p)
			e.Build(kws)
			if got := e.Info().Keywords; got != 1 {
				t.Errorf("Info().Keywords = %d, want 1", got)
			}
			// Which keyword wins depends on build iteration order; that it is
			// exactly one of the two is the contract.
			got := e.Find("\xff")
			if len(got) != 1 || (got[0] != "\xff" && got[0] != "\xfe") {
				t.Errorf("Find = %q, want exactly one of the colliding keywords", got)
			}
		})
	}
}

func countAssigned(own []int32) int {
	n := 0
	for _, id := range own {
		if id != 0 {
			n++
		}
	}
	return n
}

// TestEngineEmptyKeywords guards the degenerate build (no keywords): every
// preset must return no matches rather than panic.
func TestEngineEmptyKeywords(t *testing.T) {
	for _, p := range allPresets {
		t.Run(p.String(), func(t *testing.T) {
			e := New(p)
			e.Build(keywordSet())
			if got := e.Find("anything"); len(got) != 0 {
				t.Errorf("Find on empty automaton = %v, want none", got)
			}
			if got := e.FindIndex("anything"); len(got) != 0 {
				t.Errorf("FindIndex on empty automaton = %v, want none", got)
			}
		})
	}
}

func TestMemoryEfficientRootIndex(t *testing.T) {
	e := newMemEfficientEngine()
	e.buildFromKeywords(keywordSet("alpha", "한국", "🦊", "\U0010ffff"))
	for _, ch := range []rune{'a', '한', '🦊', '\U0010ffff'} {
		if child := e.trie.root.child(ch); child == 0 || e.trie.label[child] != ch {
			t.Errorf("root child of %q = %d", ch, child)
		}
	}
	// Same page as a child, no page, past the last page, and not a rune at all.
	for _, ch := range []rune{'z', '핝', 'あ', 0x110000, -1} {
		if child := e.trie.root.child(ch); child != 0 {
			t.Errorf("root child of %#x = %d, want none", ch, child)
		}
	}
}
