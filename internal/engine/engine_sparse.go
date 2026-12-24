// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"unicode/utf8"
)

// sparseTrie stores only the edges that exist, in flat arrays.
//
// States are numbered breadth-first with the root as 0, and siblings in label
// order, so the children of s are exactly the states first[s] to first[s+1]-1.
// An edge therefore needs no target: it is its child's label.
type sparseTrie struct {
	label []rune
	first []int32
	fail  []int32
	root  rootIndex
	depth int
	out   outputs
}

const (
	rootPageBits = 8
	rootPageSize = 1 << rootPageBits
	// linearEdges is the fan-out up to which scanning labels beats bisecting them.
	linearEdges = 8
)

// rootIndex maps a rune to the root's child, or 0. Most characters of most texts
// are looked up at the root, so it gets a direct index, in pages because an
// alphabet is usually a few dense blocks of Unicode. Page 0 is empty and serves
// every block without a child.
type rootIndex struct {
	pages []uint16
	table []int32
}

func (x *rootIndex) set(ch rune, child int32) {
	page := int(ch >> rootPageBits)
	if len(x.table) == 0 {
		x.table = make([]int32, rootPageSize)
	}
	for len(x.pages) <= page {
		x.pages = append(x.pages, 0)
	}
	if x.pages[page] == 0 {
		x.pages[page] = uint16(len(x.table) >> rootPageBits) //nolint:gosec // G115: Unicode has 4,352 pages.
		x.table = append(x.table, make([]int32, rootPageSize)...)
	}
	x.table[int(x.pages[page])<<rootPageBits|int(ch)&(rootPageSize-1)] = child
}

func (x *rootIndex) child(ch rune) int32 {
	// Unsigned, so that a negative rune from a caller-supplied stream is out of range.
	page := uint32(ch) >> rootPageBits //nolint:gosec // G115: as above.
	if int(page) >= len(x.pages) {
		return 0
	}
	return x.table[int(x.pages[page])<<rootPageBits|int(ch)&(rootPageSize-1)]
}

// child returns the child of a state other than the root on ch, or 0.
func (t *sparseTrie) child(state int32, ch rune) int32 {
	lo, hi := t.first[state], t.first[state+1]
	for hi-lo > linearEdges {
		mid := lo + (hi-lo)/2
		if t.label[mid] <= ch {
			lo = mid
		} else {
			hi = mid
		}
	}
	for ; lo < hi; lo++ {
		if t.label[lo] == ch {
			return lo
		}
	}
	return 0
}

// step follows failure links to the deepest state that continues with ch. It
// returns 0, the root, when no keyword does; the root carries no output.
func (t *sparseTrie) step(state int32, ch rune) int32 {
	for state != 0 {
		if next := t.child(state, ch); next != 0 {
			return next
		}
		state = t.fail[state]
	}
	return t.root.child(ch)
}

// Compile-time check that memEfficientEngine satisfies matchEngine.
var _ matchEngine = (*memEfficientEngine)(nil)

// memEfficientEngine implements matchEngine using a sparse trie with standard NFA
// (failure links). Used by PresetMemoryEfficient.
type memEfficientEngine struct {
	guard *buildGuard
	trie  sparseTrie
}

func newMemEfficientEngine() *memEfficientEngine {
	return &memEfficientEngine{}
}

func (e *memEfficientEngine) buildFromKeywords(keywords map[string]struct{}) {
	e.buildFromSequence(maps.Keys(keywords), len(keywords))
}

// buildFromSequence numbers the states straight from the sorted keywords: the
// keywords below a state are one run of the sorted list, and splitting each run by
// its next rune, level by level, yields the states in their final order.
func (e *memEfficientEngine) buildFromSequence(keywords iter.Seq[string], count int) {
	paths, original := e.sortedPaths(keywords, count)

	// run is the part of paths below a state, which spells their first size bytes.
	type run struct{ lo, hi, size int32 }
	t := sparseTrie{label: []rune{0}, out: outputs{own: []int32{0}, keywords: make([]string, 1, len(paths)+1), runeLens: make([]int32, 1, len(paths)+1)}}
	level, next := []run{{hi: int32(len(paths))}}, []run(nil) //nolint:gosec // G115: a state id per keyword bounds the count.
	for ; len(level) > 0; level, next = next, level[:0] {
		for _, r := range level {
			e.guard.check()
			state := len(t.first)
			t.first = append(t.first, int32(len(t.label))) //nolint:gosec // G115: memory runs out long before 2^31 states.
			i := r.lo
			if i < r.hi && len(paths[i]) == int(r.size) {
				kw := paths[i]
				if stored, ok := original[kw]; ok {
					kw = stored
				}
				t.out.own[state] = t.out.assignID(kw)
				i++
			}
			for i < r.hi {
				ch, width := utf8.DecodeRuneInString(paths[i][r.size:])
				end := i + 1
				for ; end < r.hi; end++ {
					e.guard.check()
					if other, _ := utf8.DecodeRuneInString(paths[end][r.size:]); other != ch {
						break
					}
				}
				t.label = append(t.label, ch)
				t.out.own = append(t.out.own, 0)
				next = append(next, run{i, end, r.size + int32(width)}) //nolint:gosec // G115: width is at most 4.
				i = end
			}
		}
		if len(next) > 0 {
			t.depth++
		}
	}
	t.first = append(t.first, int32(len(t.label))) //nolint:gosec // G115: as above.
	for child := t.first[0]; child < t.first[1]; child++ {
		t.root.set(t.label[child], child)
	}
	e.linkFailures(&t)
	e.trie = t
}

// sortedPaths returns the distinct rune paths of the keywords in order. Invalid
// UTF-8 is matched as U+FFFD, so such a keyword's path differs from its bytes;
// original maps those paths back to the last keyword that spelled them. An empty
// keyword would end at the root, where own == 0 already means "no keyword". The
// public API rejects it; skipping keeps this engine correct on its own.
func (e *memEfficientEngine) sortedPaths(keywords iter.Seq[string], count int) (paths []string, original map[string]string) {
	paths = make([]string, 0, count)
	for kw := range keywords {
		e.guard.check()
		if kw == "" {
			continue
		}
		path := kw
		if utf8.ValidString(kw) {
			delete(original, path)
		} else {
			path = string([]rune(kw))
			if original == nil {
				original = make(map[string]string)
			}
			original[path] = kw
		}
		paths = append(paths, path)
	}
	slices.SortFunc(paths, func(a, b string) int {
		e.guard.check()
		return cmp.Compare(a, b)
	})
	return slices.Compact(paths), original
}

// linkFailures fills fail and outLink. Ids are breadth-first and a fail target is
// strictly shallower, so both are already final for every state step visits.
func (e *memEfficientEngine) linkFailures(t *sparseTrie) {
	t.fail = make([]int32, len(t.label))
	t.out.outLink = make([]int32, len(t.label))
	for s := range t.out.outLink {
		t.out.outLink[s] = outNone
	}
	for s := int32(1); int(s) < len(t.label); s++ { //nolint:gosec // G115: as above.
		for child := t.first[s]; child < t.first[s+1]; child++ {
			e.guard.check()
			fail := t.step(t.fail[s], t.label[child])
			t.fail[child] = fail
			// Link to the nearest keyword-carrying state on the failure path instead
			// of copying its outputs in.
			if t.out.own[fail] != 0 {
				t.out.outLink[child] = fail
			} else {
				t.out.outLink[child] = t.out.outLink[fail]
			}
		}
	}
}

func (e *memEfficientEngine) find(text string) []string {
	matched := make([]string, 0)
	state := int32(0)
	for _, ch := range text {
		if state = e.trie.step(state, ch); state != 0 {
			matched = e.trie.out.appendChain(matched, int(state))
		}
	}
	return matched
}

// findSet reports which keywords appear, without one entry per occurrence. The
// dedup bookkeeping lives in setCollector, shared with the other engines.
func (e *memEfficientEngine) findSet(text string) []string {
	var c setCollector
	state := int32(0)
	for _, ch := range text {
		if state = e.trie.step(state, ch); state != 0 {
			c.collectChain(&e.trie.out, int(state))
		}
	}
	return c.result()
}

func (e *memEfficientEngine) findIndex(text string) map[string][]int {
	matched := make(map[string][]int)
	state := int32(0)
	runeIndex := 0
	for _, ch := range text {
		runeIndex++
		if state = e.trie.step(state, ch); state != 0 {
			e.trie.out.indexChain(matched, int(state), runeIndex)
		}
	}
	return matched
}

// matchString is matchStream over an in-memory string; see the matchEngine
// interface for why the loop is duplicated rather than shared through a closure.
func (e *memEfficientEngine) matchString(text string, emit func(keyword string, start, end int) bool) {
	state := int32(0)
	runeIndex := 0
	for _, ch := range text {
		runeIndex++
		if state = e.trie.step(state, ch); state != 0 && !e.trie.out.emitChain(int(state), runeIndex, emit) {
			return
		}
	}
}

func (e *memEfficientEngine) matchStream(next func() (rune, bool), emit func(keyword string, start, end int) bool) {
	if len(e.trie.label) <= 1 {
		return
	}
	state := int32(0)
	runeIndex := 0
	for {
		ch, ok := next()
		if !ok {
			return
		}
		runeIndex++
		if state = e.trie.step(state, ch); state != 0 && !e.trie.out.emitChain(int(state), runeIndex, emit) {
			return
		}
	}
}

func (e *memEfficientEngine) info() *InMemoryInfo {
	return &InMemoryInfo{
		Keywords:    e.trie.out.keywordCount(),
		Nodes:       len(e.trie.label),
		Preset:      PresetMemoryEfficient,
		MemoryBytes: e.trie.memoryBytes(),
		TrieDepth:   e.trie.depth,
	}
}

func (t *sparseTrie) memoryBytes() int64 {
	return int64(len(t.label)+len(t.first)+len(t.fail)+len(t.root.table))*4 +
		int64(len(t.root.pages))*2 + t.out.memoryBytes()
}
