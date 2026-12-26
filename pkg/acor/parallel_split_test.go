// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode"

	matchengine "github.com/skyoo2003/acor/internal/engine"
)

// FuzzSplitChunks compares splitting in place with the reference below, which
// converts the whole text to runes. Invalid UTF-8 is compared rune by rune: the
// reference rewrites each bad byte as U+FFFD, which is also how a scan reads it.
func FuzzSplitChunks(f *testing.F) {
	for _, text := range []string{
		"", "a", "hello world. foo bar\nbaz! qux", strings.Repeat("ab cd\n", 40),
		"빠른 갈색 여우. 게으른 개를\n뛰어넘다! 🦊 끝", "a\xffb \xe2\x82 c\xf0\x9f. \x80\x80d", "\u3000 　x\u0085y",
	} {
		for _, size := range []uint8{1, 3, 10, 40} {
			f.Add(text, size, uint8(2), size%3, uint8(5))
		}
	}
	f.Fuzz(func(t *testing.T, text string, size, overlap, boundary, longest uint8) {
		opts := &ParallelOptions{ChunkSize: int(size) + 1, Overlap: int(overlap), Boundary: ChunkBoundary(boundary % 4)}
		same := func(a, b chunk) bool {
			return a.textOffset == b.textOffset && a.ownedRunes == b.ownedRunes && slices.Equal([]rune(a.text), []rune(b.text))
		}
		if got, want := splitChunks(text, opts), runeSplitChunks(text, opts); !slices.EqualFunc(got, want, same) {
			t.Errorf("splitChunks(%q, %+v)\n got %+v\nwant %+v", text, opts, got, want)
		}
		got, want := splitAutoChunks(text, opts, int(longest)), runeSplitAutoChunks(text, opts, int(longest))
		if !slices.EqualFunc(got, want, same) {
			t.Errorf("splitAutoChunks(%q, %+v, %d)\n got %+v\nwant %+v", text, opts, longest, got, want)
		}
	})
}

func runeSplitChunks(text string, opts *ParallelOptions) []chunk {
	runes := []rune(text)
	if len(runes) <= opts.ChunkSize {
		return []chunk{{text: text, textOffset: 0}}
	}

	chunks := make([]chunk, 0)
	start := 0

	for start < len(runes) {
		end := start + opts.ChunkSize
		if end >= len(runes) {
			chunks = append(chunks, chunk{
				text:       string(runes[start:]),
				textOffset: start,
			})
			break
		}

		boundary := runeFindBoundary(runes, end, opts.Boundary, opts.ChunkSize/defaultMaxBacktrackDivisor)
		if boundary <= start {
			boundary = end
		}

		chunkEnd, nextStart := boundary, boundary-opts.Overlap
		if nextStart <= start {
			chunkEnd, nextStart = min(boundary+opts.Overlap, len(runes)), boundary
		}
		chunks = append(chunks, chunk{
			text:       string(runes[start:chunkEnd]),
			textOffset: start,
		})
		start = nextStart
	}

	return chunks
}

func runeFindBoundary(runes []rune, target int, boundaryType ChunkBoundary, maxBacktrack int) int {
	for i := target; i > target-maxBacktrack && i > 0; i-- {
		if runeIsBoundary(runes, i, boundaryType) {
			return i
		}
	}
	return target
}

func runeIsBoundary(runes []rune, idx int, boundaryType ChunkBoundary) bool {
	if idx <= 0 || idx >= len(runes) {
		return false
	}

	switch boundaryType {
	case ChunkBoundaryWord:
		return unicode.IsSpace(runes[idx]) && !unicode.IsSpace(runes[idx-1])
	case ChunkBoundaryLine:
		return runes[idx-1] == '\n'
	case ChunkBoundarySentence:
		return (runes[idx-1] == '.' || runes[idx-1] == '!' || runes[idx-1] == '?') &&
			unicode.IsSpace(runes[idx])
	}
	return false
}

func runeSplitAutoChunks(text string, opts *ParallelOptions, longest int) []chunk {
	runes := []rune(text)
	extension := max(opts.Overlap, longest-1)
	chunks := make([]chunk, 0)
	for start := 0; start < len(runes); {
		end := start + min(opts.ChunkSize, len(runes)-start)
		if end < len(runes) {
			boundary := runeFindBoundary(runes, end, opts.Boundary, opts.ChunkSize/defaultMaxBacktrackDivisor)
			if boundary > start {
				end = boundary
			}
		}
		searchEnd := end + min(extension, len(runes)-end)
		chunks = append(chunks, chunk{text: string(runes[start:searchEnd]), textOffset: start, ownedRunes: end - start})
		start = end
	}
	return chunks
}

// fixedEngineOps serves one engine without Redis, so only splitting and scanning
// are timed.
type fixedEngineOps struct {
	operations
	engine *matchengine.Engine
}

func (o *fixedEngineOps) loadEngine(context.Context) (*matchengine.Engine, error) {
	return o.engine, nil
}

// BenchmarkParallelVersusSerial decides whether FindParallel earns its place: at
// 1 MiB it has to beat FindSet, which returns the same set.
func BenchmarkParallelVersusSerial(b *testing.B) {
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: reproducible benchmark input.
	letters := map[string][]rune{"ascii": []rune("abcdefghijklmnopqrstuvwxyz")}
	for r := '가'; r < '가'+1000; r++ {
		letters["korean"] = append(letters["korean"], r)
	}
	for _, script := range []string{"ascii", "korean"} {
		word := func() string {
			w := make([]rune, 3+rng.IntN(6))
			for i := range w {
				w[i] = letters[script][rng.IntN(len(letters[script]))]
			}
			return string(w)
		}
		keywords := make([]string, 1000)
		for i := range keywords {
			keywords[i] = word()
		}
		var sb strings.Builder
		for sb.Len() < 1<<20 {
			sb.WriteString(word() + " ")
			if rng.IntN(50) == 0 {
				sb.WriteString(keywords[rng.IntN(len(keywords))] + " ")
			}
		}
		for _, preset := range []Preset{PresetSpeed, PresetBalanced, PresetMemoryEfficient} {
			ac := &AhoCorasick{ops: &fixedEngineOps{engine: buildEngine(preset, stringSet(keywords))}, ctx: b.Context()}
			for _, kib := range []int{10, 100, 1024} {
				text := strings.ToValidUTF8(sb.String()[:kib<<10], "")
				name := fmt.Sprintf("%s/%v/%dKiB", script, preset, kib)
				b.Run(name+"/serial", func(b *testing.B) {
					for b.Loop() {
						if _, err := ac.FindSet(text); err != nil {
							b.Fatal(err)
						}
					}
				})
				b.Run(name+"/parallel", func(b *testing.B) {
					for b.Loop() {
						if _, err := ac.FindParallel(text, nil); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
