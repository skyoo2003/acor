// SPDX-License-Identifier: Apache-2.0

package acor

// This file holds the pure, side-effect-free half of a V2 write: given a trie
// snapshot and one or more keywords, work out the new snapshot and the output
// lists that changed. Both V2 callers — v2Operations (Redis-resident reads) and
// redisBackedAC (preset mode, local engine) — plan identically and differ only
// in what they do after the Lua script commits, so the planning lives here once.
//
// The *Many variants are the primitives and the single-keyword forms wrap them.
// Planning a batch in one pass is what keeps AddMany linear: every plan call
// rebuilds the keyword and prefix sets and visits every existing prefix, so doing
// that per keyword made a batch quadratic.

// planAdd computes the trie mutation for inserting keyword. On success snap is
// updated in place and outputs maps each state whose output list changed to its
// new value. changed is false when the keyword is already present, in which case
// snap is untouched and no write is needed.
func planAdd(snap *trieSnapshot, keyword string) (outputs map[string][]string, changed bool) {
	outputs, added := planAddMany(snap, []string{keyword})
	return outputs, len(added) > 0
}

// planAddMany computes one trie mutation covering every keyword in keywords. It
// returns the states whose output lists changed and the keywords that were
// actually new; added is empty (and outputs nil) when every keyword was already
// present, in which case snap is untouched.
//
// The stored result is identical to applying planAdd to each keyword in turn: a
// state's outputs depend only on the final keyword set, and every state that gains
// one is rewritten in full. Folding N passes into one changes cost, not outcome.
func planAddMany(snap *trieSnapshot, keywords []string) (outputs map[string][]string, added []string) {
	keywordSet := make(map[string]struct{}, len(snap.Keywords)+len(keywords))
	for _, kw := range snap.Keywords {
		keywordSet[kw] = struct{}{}
	}
	prefixSet := make(map[string]struct{}, len(snap.Prefixes))
	for _, p := range snap.Prefixes {
		prefixSet[p] = struct{}{}
	}

	var newPrefixes []string
	addPrefix := func(prefix string) {
		if _, exists := prefixSet[prefix]; !exists {
			newPrefixes = append(newPrefixes, prefix)
			prefixSet[prefix] = struct{}{}
		}
	}
	for _, keyword := range keywords {
		if keyword == "" {
			continue
		}
		if _, exists := keywordSet[keyword]; exists {
			continue
		}
		keywordSet[keyword] = struct{}{}
		added = append(added, keyword)

		eachPrefix(keyword, addPrefix)
	}
	if len(added) == 0 {
		return nil, nil
	}

	index := newKeywordIndex(keywordSet)
	outputs = make(map[string][]string)
	for _, prefix := range newPrefixes {
		if outs := computeOutputs(prefix, prefixSet, index); len(outs) > 0 {
			outputs[prefix] = outs
		}
	}
	// Pre-existing states can gain an output too, but only the ones a new keyword
	// is a suffix of. The rest keep the value already stored, so sending them again
	// would only lengthen the script, which blocks the whole server.
	addedSet := make(map[string]struct{}, len(added))
	for _, keyword := range added {
		addedSet[keyword] = struct{}{}
	}
	addedIndex := newKeywordIndex(addedSet)
	for _, prefix := range snap.Prefixes {
		if !hasSuffixIn(prefix, addedIndex) {
			continue
		}
		if outs := computeOutputs(prefix, prefixSet, index); len(outs) > 0 {
			outputs[prefix] = outs
		}
	}

	snap.Keywords = append(snap.Keywords, added...)
	snap.Prefixes = append(snap.Prefixes, newPrefixes...)
	return outputs, added
}

// planRemove computes the trie mutation for deleting keyword. On success snap is
// updated in place and outputs holds the full replacement output set (the remove
// script clears the outputs hash first, so this is not a delta). changed is false
// when the keyword is absent.
func planRemove(snap *trieSnapshot, keyword string) (outputs map[string][]string, changed bool) {
	outputs, removed := planRemoveMany(snap, []string{keyword})
	return outputs, len(removed) > 0
}

// planRemoveMany computes one trie mutation deleting every keyword in keywords,
// returning the full replacement output set and the keywords actually present.
// removed is empty (and outputs nil) when none of them were.
func planRemoveMany(snap *trieSnapshot, keywords []string) (outputs map[string][]string, removed []string) {
	doomed := make(map[string]struct{}, len(keywords))
	for _, kw := range keywords {
		doomed[kw] = struct{}{}
	}

	newKeywords := make([]string, 0, len(snap.Keywords))
	for _, kw := range snap.Keywords {
		if _, drop := doomed[kw]; drop {
			removed = append(removed, kw)
			continue
		}
		newKeywords = append(newKeywords, kw)
	}
	if len(removed) == 0 {
		return nil, nil
	}

	keywordSet := make(map[string]struct{}, len(newKeywords))
	prefixSet := make(map[string]struct{}, len(snap.Prefixes))
	for _, kw := range newKeywords {
		keywordSet[kw] = struct{}{}
		eachPrefix(kw, func(prefix string) { prefixSet[prefix] = struct{}{} })
	}

	// Keep only the prefixes still reachable from a surviving keyword.
	newPrefixes := []string{""}
	for _, prefix := range snap.Prefixes {
		if _, live := prefixSet[prefix]; live {
			newPrefixes = append(newPrefixes, prefix)
		}
	}

	index := newKeywordIndex(keywordSet)
	outputs = make(map[string][]string)
	for _, prefix := range newPrefixes {
		if prefix == "" {
			continue
		}
		if outs := computeOutputs(prefix, prefixSet, index); len(outs) > 0 {
			outputs[prefix] = outs
		}
	}

	snap.Keywords = newKeywords
	snap.Prefixes = newPrefixes
	return outputs, removed
}

// eachPrefix calls fn with every nonempty prefix of keyword, shortest first.
//
// Ranging a string yields exactly the rune start offsets, so slicing at each of
// them (past 0) plus the whole keyword enumerates every prefix. Not
// byteOff+utf8.RuneLen(r): invalid UTF-8 decodes to RuneError, whose RuneLen is 3,
// which slices past the end of the string and panics.
func eachPrefix(keyword string, fn func(prefix string)) {
	for byteOff := range keyword {
		if byteOff > 0 {
			fn(keyword[:byteOff])
		}
	}
	if keyword != "" {
		fn(keyword)
	}
}

// keywordIndex looks up suffixes. A map lookup hashes the whole string, so trying
// every suffix of a long state is quadratic in its length. Only a suffix as long as
// some keyword can be one, and lengths rules out the rest without hashing.
type keywordIndex struct {
	set     map[string]struct{}
	lengths []bool
}

func newKeywordIndex(set map[string]struct{}) keywordIndex {
	longest := 0
	for kw := range set {
		longest = max(longest, len(kw))
	}
	lengths := make([]bool, longest+1)
	for kw := range set {
		lengths[len(kw)] = true
	}
	return keywordIndex{set: set, lengths: lengths}
}

func (k keywordIndex) has(s string) bool {
	if len(s) >= len(k.lengths) || !k.lengths[len(s)] {
		return false
	}
	_, ok := k.set[s]
	return ok
}

// hasSuffixIn reports whether state or one of its proper suffixes is in keywords.
func hasSuffixIn(state string, keywords keywordIndex) bool {
	for byteOff := range state {
		if keywords.has(state[byteOff:]) {
			return true
		}
	}
	return false
}

// computeOutputs returns every keyword that ends at state: state itself when it
// is a keyword, plus each proper suffix of state that is both a live prefix and
// a keyword (the outputs reachable by following failure links).
func computeOutputs(state string, prefixSet map[string]struct{}, keywords keywordIndex) []string {
	var outputs []string

	if keywords.has(state) {
		outputs = append(outputs, state)
	}

	// Proper suffixes, sliced out of state rather than rebuilt from its runes. A Go
	// substring shares the original backing array, so this allocates nothing, where
	// string([]rune(state)[i:]) allocated a fresh string per suffix — and this
	// function runs once per prefix on every write.
	for byteOff := range state {
		if byteOff == 0 {
			continue
		}
		failState := state[byteOff:]
		if !keywords.has(failState) {
			continue
		}
		if _, isPrefix := prefixSet[failState]; isPrefix {
			outputs = append(outputs, failState)
		}
	}

	return outputs
}
