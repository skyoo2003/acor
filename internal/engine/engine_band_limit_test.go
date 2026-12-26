// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// Hangul keywords have thousands of distinct characters, and every row of the band
// has an entry for each. The band must stay small and must not change the matches.
func TestBalancedLargeAlphabetStaysSmall(t *testing.T) {
	const syllables, count = 2350, 5000
	r := rand.New(rand.NewSource(1)) //nolint:gosec // Reproducible test data.
	keywords := make(map[string]struct{}, count)
	var text strings.Builder
	for len(keywords) < count {
		word := make([]rune, 2+r.Intn(4))
		for i := range word {
			word[i] = '가' + rune(r.Intn(syllables)) //nolint:gosec // Below 2350.
		}
		keywords[string(word)] = struct{}{}
		text.WriteString(string(word[:1+r.Intn(len(word))]))
	}

	balanced, reference := New(PresetBalanced), New(PresetMemoryEfficient)
	balanced.Build(keywords)
	reference.Build(keywords)
	if got := balanced.Info().MemoryBytes; got > 32<<20 {
		t.Errorf("Balanced uses %d MiB for %d keywords, want at most 32", got>>20, count)
	}
	want := reference.FindIndex(text.String())
	if len(want) == 0 {
		t.Fatal("the text matches nothing")
	}
	if got := balanced.FindIndex(text.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("Balanced found %d keywords, MemoryEfficient %d, or their offsets differ", len(got), len(want))
	}
}
