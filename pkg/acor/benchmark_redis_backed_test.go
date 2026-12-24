// SPDX-License-Identifier: Apache-2.0

package acor //nolint:errcheck,gosec

import (
	"fmt"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"

	matchengine "github.com/skyoo2003/acor/internal/engine"
)

const (
	rbBenchInputText   = "ushers hello world benchmark test"
	rbBenchManyKwText  = "keyword500 keyword250 keyword750"
	rbBenchUnicodeText = "안녕하세요 한글입니다 일본어テスト 中文입니다"
)

func benchKeywords(n int) []string {
	kws := make([]string, n)
	for i := range kws {
		kws[i] = fmt.Sprintf("keyword%d", i)
	}
	return kws
}

func newBenchPreset(t testing.TB, preset Preset) *AhoCorasick {
	t.Helper()
	mr := miniredis.RunT(t)
	ac, err := Create(&AhoCorasickArgs{Addr: mr.Addr(), Name: t.Name(), Preset: preset})
	if err != nil {
		t.Fatal(err)
	}
	return ac
}

func BenchmarkEngineFind(b *testing.B) {
	keywords := []string{"he", "she", "his", "hers", "hello", "world", "benchmark"}
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			b.ResetTimer()
			for range b.N {
				ac.Find(rbBenchInputText)
			}
		})
	}
}

func BenchmarkEngineFindIndex(b *testing.B) {
	keywords := []string{"he", "she", "his", "hers", "hello", "world"}
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			b.ResetTimer()
			for range b.N {
				ac.FindIndex(rbBenchInputText)
			}
		})
	}
}

func BenchmarkEngineFindManyKeywords(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		kws := benchKeywords(n)
		for _, preset := range allPresets() {
			b.Run(fmt.Sprintf("%s/%dkw", preset.String(), n/1000), func(b *testing.B) {
				ac := newBenchPreset(b, preset)
				for _, kw := range kws {
					ac.Add(kw)
				}
				b.ResetTimer()
				for range b.N {
					ac.Find(rbBenchManyKwText)
				}
			})
		}
	}
}

func BenchmarkEngineBuild(b *testing.B) {
	for _, n := range []int{100, 1000, 5000, 10000} {
		kws := benchKeywords(n)
		kwSet := make(map[string]struct{}, len(kws))
		for _, kw := range kws {
			kwSet[kw] = struct{}{}
		}
		for _, preset := range allPresets() {
			b.Run(fmt.Sprintf("%s/%dkw", preset.String(), n/1000), func(b *testing.B) {
				b.ResetTimer()
				for range b.N {
					eng := matchengine.New(enginePreset(preset))
					eng.Build(kwSet)
				}
			})
		}
	}
}

func BenchmarkPresetFind(b *testing.B) {
	keywords := []string{"he", "she", "his", "hers", "hello", "world", "benchmark"}
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			b.ResetTimer()
			for range b.N {
				ac.Find(rbBenchInputText)
			}
		})
	}
}

func BenchmarkPresetFindIndex(b *testing.B) {
	keywords := []string{"he", "she", "his", "hers", "hello", "world"}
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			b.ResetTimer()
			for range b.N {
				ac.FindIndex(rbBenchInputText)
			}
		})
	}
}

// BenchmarkPresetFindMatches covers the Match path, the one public read API whose
// result type crosses the engine boundary. The append case reuses a single buffer
// across iterations, which is the whole reason FindMatchesAppend exists, so it is
// where a regression in that boundary would show up first.
func BenchmarkPresetFindMatches(b *testing.B) {
	keywords := []string{"he", "she", "his", "hers", "hello", "world"}
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			b.Run("fresh", func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					_, _ = ac.FindMatches(rbBenchInputText, nil)
				}
			})
			b.Run("append", func(b *testing.B) {
				buf := make([]Match, 0, 64)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					buf, _ = ac.FindMatchesAppend(buf[:0], rbBenchInputText, nil)
				}
			})
		})
	}
}

func BenchmarkPresetCreateAddClose(b *testing.B) {
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			mr := miniredis.RunT(b)
			b.ResetTimer()
			for range b.N {
				ac, err := Create(&AhoCorasickArgs{Addr: mr.Addr(), Name: "bench-add", Preset: preset})
				if err != nil {
					b.Fatal(err)
				}
				for j := range 100 {
					ac.Add(fmt.Sprintf("keyword%d", j))
				}
				ac.Close()
			}
		})
	}
}

func BenchmarkPresetRemove(b *testing.B) {
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			for i := 0; i < 100; i++ {
				ac.Add(fmt.Sprintf("keyword%d", i))
			}
			b.ResetTimer()
			for range b.N {
				ac.Remove("keyword50")
				ac.Add("keyword50")
			}
		})
	}
}

func BenchmarkPresetManyKeywords(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		for _, preset := range allPresets() {
			b.Run(fmt.Sprintf("%s/%dkw", preset.String(), n/1000), func(b *testing.B) {
				ac := newBenchPreset(b, preset)
				kws := benchKeywords(n)
				for _, kw := range kws {
					ac.Add(kw)
				}
				b.ResetTimer()
				for range b.N {
					ac.Find(rbBenchManyKwText)
				}
			})
		}
	}
}

func BenchmarkPresetUnicode(b *testing.B) {
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			ac := newBenchPreset(b, preset)
			ac.Add("한글")
			ac.Add("일본어")
			b.ResetTimer()
			for range b.N {
				ac.Find(rbBenchUnicodeText)
			}
		})
	}
}

func BenchmarkMemoryUsage(b *testing.B) {
	keywords := benchKeywords(1000)
	for _, preset := range allPresets() {
		b.Run(preset.String(), func(b *testing.B) {
			b.ReportAllocs()
			ac := newBenchPreset(b, preset)
			for _, kw := range keywords {
				ac.Add(kw)
			}
			ac.Find(rbBenchInputText)
		})
	}
}

// BenchmarkPresetContainsParallel measures what concurrent readers of a warm engine
// share. The text is short, so time per operation should fall with -cpu.
func BenchmarkPresetContainsParallel(b *testing.B) {
	ac, err := Create(&AhoCorasickArgs{Addr: miniredis.RunT(b).Addr(), Name: "bench-contend", Preset: PresetBalanced})
	if err != nil {
		b.Fatal(err)
	}
	defer ac.Close()
	if _, err := ac.Add("keyword"); err != nil {
		b.Fatal(err)
	}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := ac.Contains("the quick brown fox jumps over the lazy dog"); err != nil {
				b.Error(err)
			}
		}
	})
}
