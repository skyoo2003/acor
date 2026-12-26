// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// The Hijack and Flush forwarding these tests used to cover now lives in one
// place, and is tested there: server/internal/httpx/responsewriter_test.go.

func TestNormalizePath(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"", "/"},
		{"/", "/"},
		{"/users", "/users"},
		{"/users/123", "/users/{id}"},
		{"/users/123/posts", "/users/{id}/posts"},
		{"/users/550e8400-e29b-41d4-a716-446655440000", "/users/{uuid}"},
		{"/api/v1/users/550e8400-e29b-41d4-a716-446655440000/posts/42", "/api/v1/users/{uuid}/posts/{id}"},
		{"/static/file.txt", "/static/file.txt"},
		{"users/123", "/"},             // relative paths collapse to a single series
		{"/users/123/", "/users/{id}"}, // trailing slash dropped
		{"/users//123", "/users/{id}"}, // empty segments dropped
		{"/x/../users", "/users"},      // the path ServeMux would redirect to
		{"/users/\xff", "/users/\uFFFD"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := normalizePath(tt.input)
			if result != tt.expected {
				t.Errorf("normalizePath(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestHTTPMiddleware(t *testing.T) {
	reg := NewRegistry(prometheus.NewRegistry())
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	middleware := HTTPMiddleware(reg)(handler)

	req := httptest.NewRequestWithContext(context.Background(), "GET", "/test", http.NoBody)
	rec := httptest.NewRecorder()

	middleware.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}
}

func TestHTTPMiddlewareInvalidUTF8Path(t *testing.T) {
	gatherer := prometheus.NewRegistry()
	middleware := HTTPMiddleware(NewRegistry(gatherer))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	req := httptest.NewRequestWithContext(context.Background(), "GET", "/%ff", http.NoBody)
	middleware.ServeHTTP(httptest.NewRecorder(), req)

	want := map[string]float64{"GET /\uFFFD 200": 1}
	if got := httpRequests(t, gatherer); !maps.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

// A client chooses the path and the method, so neither may create a series by itself.
func TestHTTPMiddlewareBoundsClientLabels(t *testing.T) {
	gatherer := prometheus.NewRegistry()
	mux := http.NewServeMux()
	mux.HandleFunc("/found", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/receipt", http.NotFound)
	middleware := HTTPMiddleware(NewRegistry(gatherer))(mux)

	send := func(method, target string) {
		req := httptest.NewRequestWithContext(context.Background(), method, target, http.NoBody)
		middleware.ServeHTTP(httptest.NewRecorder(), req)
	}
	for i := range 50 {
		n := strconv.Itoa(i)
		send("GET", "/missing-"+n)
		send("GET", "/a"+n+"/../b"+n)
		send("METHOD"+n, "/found")
	}
	send("GET", "/found")
	send("GET", "/receipt")

	want := map[string]float64{
		"GET {unmatched} 404": 50,
		"GET {unmatched} 307": 50,
		"_OTHER /found 200":   50,
		"GET /found 200":      1,
		"GET /receipt 404":    1,
	}
	if got := httpRequests(t, gatherer); !maps.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

// httpRequests returns the scraped request counters by "method path status".
func httpRequests(t *testing.T, gatherer prometheus.Gatherer) map[string]float64 {
	t.Helper()
	families, err := gatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "acor_http_requests_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := metric.GetLabel() // Sorted by name: method, path, status.
			key := labels[0].GetValue() + " " + labels[1].GetValue() + " " + labels[2].GetValue()
			counts[key] = metric.GetCounter().GetValue()
		}
	}
	return counts
}
