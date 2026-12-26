// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"net/http"
	pathpkg "path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/skyoo2003/acor/server/internal/httpx"
)

var (
	uuidPattern   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	numberPattern = regexp.MustCompile(`^\d+$`)
)

// normalizePath collapses identifier-shaped path segments into placeholders so
// metric labels stay bounded: /v1/users/42 and /v1/users/43 share one series.
// Prometheus panics on a label that is not valid UTF-8, so such bytes are replaced.
func normalizePath(path string) string {
	if path == "" || path[0] != '/' {
		return "/"
	}

	path = pathpkg.Clean(strings.ToValidUTF8(path, "\uFFFD"))
	segments := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	for i, seg := range segments {
		switch {
		case uuidPattern.MatchString(seg):
			segments[i] = "{uuid}"
		case numberPattern.MatchString(seg):
			segments[i] = "{id}"
		}
	}
	return "/" + strings.Join(segments, "/")
}

// pathLabel gives one label to all requests that http.ServeMux sent to no handler.
// It answers those with 404, or redirects them to the cleaned path. With another
// router, or a middleware that copies the request in between, Pattern is always
// empty, so every 404 and redirect gets that label.
func pathLabel(r *http.Request, path string, status int) string {
	redirect := status >= http.StatusMultipleChoices && status < http.StatusBadRequest
	if r.Pattern == "" && (status == http.StatusNotFound || redirect) {
		return "{unmatched}"
	}
	return path
}

// methodLabel names methods outside the HTTP standard _OTHER, as OpenTelemetry
// does, because a client can send any token as a method.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}
	return "_OTHER"
}

func HTTPMiddleware(reg *Registry) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			path := normalizePath(r.URL.Path)
			method := methodLabel(r.Method)

			wrapped := httpx.WrapResponseWriter(w)
			next.ServeHTTP(wrapped, r)

			duration := time.Since(start).Seconds()
			status := strconv.Itoa(wrapped.Status())
			path = pathLabel(r, path, wrapped.Status())

			reg.HTTPRequestsTotal.WithLabelValues(method, path, status).Inc()
			reg.HTTPRequestDuration.WithLabelValues(method, path).Observe(duration)
		})
	}
}
