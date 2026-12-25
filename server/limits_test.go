// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/skyoo2003/acor/pkg/acor"
	acorv1 "github.com/skyoo2003/acor/server/proto/acor/v1"
)

func post(t *testing.T, handler http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(string(data))))
	return rec
}

func wantReply(t *testing.T, rec *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != code || (body != "" && got != body) {
		t.Fatalf("reply = %d %.200s, want %d %s", rec.Code, got, code, body)
	}
}

func nestedKeywords(n int) []string {
	words := make([]string, n)
	for i := range words {
		words[i] = strings.Repeat("a", i+1)
	}
	return words
}

func TestLegacySearchAndKeywordLimits(t *testing.T) {
	ac, err := acor.Create(&acor.AhoCorasickArgs{Addr: miniredis.RunT(t).Addr(), Name: "limits"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ac.Close() }()
	if _, err := ac.AddMany(nestedKeywords(20), nil); err != nil {
		t.Fatal(err)
	}
	handler, client := NewHTTPHandler(ac), newGRPCTestClient(t, ac)

	small, huge := map[string]string{"input": "xAa"}, map[string]string{"input": strings.Repeat("a", 10_000)}
	wantReply(t, post(t, handler, "/v1/find", small), http.StatusOK, `{"matches":["a","aa","a"]}`)
	wantReply(t, post(t, handler, "/v1/find-index", small), http.StatusOK, `{"matches":{"a":[1,2],"aa":[1]}}`)
	wantReply(t, post(t, handler, "/v1/find", map[string]string{"input": "x"}), http.StatusOK, `{"matches":[]}`)
	wantReply(t, post(t, handler, "/v1/find", huge), http.StatusBadRequest, "")
	wantReply(t, post(t, handler, "/v1/find-index", huge), http.StatusBadRequest, "")
	if _, err := client.Find(t.Context(), &acorv1.InputRequest{Input: huge["input"]}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("gRPC find error = %v, want InvalidArgument", err)
	}

	longest := strings.Repeat("b", maxKeywordBytes)
	wantReply(t, post(t, handler, "/v1/add", map[string]string{"keyword": longest}), http.StatusOK, `{"count":1}`)
	wantReply(t, post(t, handler, "/v1/add", map[string]string{"keyword": longest + "b"}), http.StatusBadRequest, "")
	if _, err := client.Add(t.Context(), &acorv1.KeywordRequest{Keyword: longest + "b"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("gRPC add error = %v, want InvalidArgument", err)
	}
}

func TestVersionedSearchLimits(t *testing.T) {
	v, err := acor.OpenVersioned(t.Context(), &acor.VersionedOptions{
		Redis: acor.AhoCorasickArgs{Addr: miniredis.RunT(t).Addr(), Name: "limits"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v.Close() }()
	replace := func(words ...string) {
		t.Helper()
		result, err := v.Replace(context.Background(), v.Status().ServingVersion, words)
		if err != nil {
			t.Fatal(err)
		}
		if err := v.WaitForVersion(t.Context(), result.Version); err != nil {
			t.Fatal(err)
		}
	}
	handler := NewVersionedHTTPHandler(v)

	replace(nestedKeywords(20)...)
	huge := map[string]any{"input": strings.Repeat("a", 10_000), "max_matches": 1 << 30, "max_candidates": 1 << 30}
	wantReply(t, post(t, handler, "/v1/versioned/find", map[string]string{"input": "xAa"}), http.StatusOK, `{"matches":["a","aa","a"]}`)
	wantReply(t, post(t, handler, "/v1/versioned/find", huge), http.StatusBadRequest, "")
	wantReply(t, post(t, handler, "/v1/versioned/scan", huge), http.StatusBadRequest, "")

	// One long keyword passes the match limit but not the byte limit.
	replace(strings.Repeat("a", 100_000))
	long := map[string]string{"input": strings.Repeat("a", 100_500)}
	wantReply(t, post(t, handler, "/v1/versioned/find", long), http.StatusBadRequest, "")
	wantReply(t, post(t, handler, "/v1/versioned/scan", long), http.StatusBadRequest, "")

	blank := map[string]any{"expected_version": v.Status().ServingVersion, "keyword": " "}
	wantReply(t, post(t, handler, "/v1/versioned/add", blank), http.StatusBadRequest, "")
}
