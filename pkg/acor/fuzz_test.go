// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	miniredis "github.com/alicebob/miniredis/v2"
)

func FuzzFind(f *testing.F) {
	seeds := []string{
		"hello world",
		"한글 테스트",
		"日本語テスト",
		"",
		strings.Repeat("a", 1000),
		"foo bar baz\n\t\r",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	mr, err := miniredis.Run()
	if err != nil {
		f.Fatal(err)
	}
	defer mr.Close()

	ac, err := Create(&AhoCorasickArgs{
		Addr:     mr.Addr(),
		Password: "",
		DB:       0,
		Name:     "test",
		Debug:    false,
	})
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = ac.Close() }()

	_, _ = ac.Add("foo")
	_, _ = ac.Add("bar")

	f.Fuzz(func(t *testing.T, text string) {
		_, err := ac.Find(text)
		if err != nil {
			t.Errorf("Find(%q) error: %v", text, err)
		}
	})
}

func FuzzAdd(f *testing.F) {
	seeds := []string{
		"keyword",
		"한글",
		"",
		strings.Repeat("x", 1000),
		"spécial çhars",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	mr, err := miniredis.Run()
	if err != nil {
		f.Fatal(err)
	}
	defer mr.Close()

	ac, err := Create(&AhoCorasickArgs{
		Addr:     mr.Addr(),
		Password: "",
		DB:       0,
		Name:     "test",
		Debug:    false,
	})
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = ac.Close() }()

	f.Fuzz(func(t *testing.T, keyword string) {
		_, err := ac.Add(keyword)
		if err != nil && !errors.Is(err, ErrEmptyKeyword) {
			t.Logf("Add(%q) error: %v", keyword, err)
		}
	})
}

// FuzzKeywordRoundTrip checks that a stored keyword is found and removed as itself,
// for any bytes a caller may pass.
func FuzzKeywordRoundTrip(f *testing.F) {
	for _, seed := range []string{"keyword", "한글", " padded ", "ab\xff", "\ufffd", "\x00"} {
		f.Add(seed)
	}
	mr := miniredis.NewMiniRedis()
	if err := mr.Start(); err != nil {
		f.Fatal(err)
	}
	defer mr.Close()
	ac, err := Create(&AhoCorasickArgs{Addr: mr.Addr(), Name: "round-trip", CaseSensitive: true})
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = ac.Close() }()

	f.Fuzz(func(t *testing.T, keyword string) {
		stored := strings.TrimSpace(keyword)
		want := 1
		if stored == "" {
			want = 0
		}
		n, err := ac.Add(keyword)
		if !utf8.ValidString(stored) {
			if !errors.Is(err, ErrInvalidKeyword) {
				t.Fatalf("Add(%q) error = %v, want ErrInvalidKeyword", keyword, err)
			}
			return
		}
		if err != nil || n != want {
			t.Fatalf("Add(%q) = %d, %v, want %d", keyword, n, err, want)
		}
		if n, err = ac.Add(keyword); err != nil || n != 0 {
			t.Fatalf("second Add(%q) = %d, %v, want 0", keyword, n, err)
		}
		if found, findErr := ac.Contains(stored); findErr != nil || found != (want == 1) {
			t.Fatalf("Contains(%q) = %v, %v", stored, found, findErr)
		}
		if n, err = ac.Remove(keyword); err != nil || n != want {
			t.Fatalf("Remove(%q) = %d, %v, want %d", keyword, n, err, want)
		}
	})
}
