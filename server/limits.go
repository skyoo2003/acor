// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"

	"github.com/skyoo2003/acor/pkg/acor"
)

const (
	// maxKeywordBytes bounds a legacy keyword. V2 stores every prefix of a keyword, so
	// both the stored size and the work of a write grow with the square of its length.
	maxKeywordBytes = 1 << 10
	// maxMatches bounds the matches one search may produce. Nested keywords can match
	// many times at every position, so the size of the input does not bound them.
	maxMatches = 100_000
	// maxMatchBytes bounds the matched text in one response, for keywords so long that
	// few matches are already too much.
	maxMatchBytes = 16 << 20
)

var errKeywordTooLong = fmt.Errorf("keyword must not be longer than %d bytes", maxKeywordBytes)

// scanner is implemented by both ACOR collection types. Scan stops at its limits,
// where Find collects every match first.
type scanner interface {
	Scan(context.Context, string, *acor.ScanOptions) (*acor.ScanResult, error)
}

// scanAll returns every match in input, or an error if there are too many. It never
// truncates, because a caller could not tell a partial answer from a complete one.
func scanAll(ctx context.Context, s scanner, input string) ([]acor.SourceMatch, error) {
	result, err := s.Scan(ctx, input, &acor.ScanOptions{
		MaxInputBytes: len(input), MaxMatches: maxMatches, MaxCandidates: maxMatches,
	})
	if err != nil {
		return nil, err
	}
	return result.Matches, nil
}

func findKeywords(ctx context.Context, s scanner, input string) ([]string, error) {
	matches, err := scanAll(ctx, s, input)
	if err != nil {
		return nil, err
	}
	keywords := make([]string, len(matches))
	size := 0
	for i := range matches {
		keywords[i] = matches[i].Keyword
		size += len(keywords[i])
	}
	if size > maxMatchBytes {
		return nil, acor.ErrOutputLimit
	}
	return keywords, nil
}

// findService bounds a legacy search. A Service without Scan is a caller's own type
// and keeps its own limits.
func findService(ctx context.Context, service Service, input string) ([]string, error) {
	if s, ok := service.(scanner); ok {
		return findKeywords(ctx, s, input)
	}
	return service.Find(input)
}

func findIndexService(ctx context.Context, service Service, input string) (map[string][]int, error) {
	s, ok := service.(scanner)
	if !ok {
		return service.FindIndex(input)
	}
	matches, err := scanAll(ctx, s, input)
	if err != nil {
		return nil, err
	}
	indexes := make(map[string][]int)
	for i := range matches {
		indexes[matches[i].Keyword] = append(indexes[matches[i].Keyword], matches[i].Start)
	}
	return indexes, nil
}

func addService(service Service, keyword string) (int, error) {
	if len(keyword) > maxKeywordBytes {
		return 0, errKeywordTooLong
	}
	return service.Add(keyword)
}

// invalidRequest reports whether err is the caller's to fix rather than the server's.
func invalidRequest(err error) bool {
	for _, target := range []error{
		errInvalidVersionedRequest, errInvalidRewriteRequest, errKeywordTooLong,
		acor.ErrEmptyKeyword, acor.ErrInvalidVersion, acor.ErrInputLimit,
		acor.ErrScanWorkLimit, acor.ErrMatchLimit, acor.ErrOutputLimit,
	} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
