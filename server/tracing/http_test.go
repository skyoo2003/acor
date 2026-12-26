// SPDX-License-Identifier: Apache-2.0

package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"unicode/utf8"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHTTPMiddleware(t *testing.T) {
	cfg := &Config{Enabled: false, ServiceName: "acor"}
	tracer, _ := NewTracer(cfg)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	middleware := HTTPMiddleware(tracer)(handler)

	req := httptest.NewRequestWithContext(context.Background(), "GET", "/test", http.NoBody)
	rec := httptest.NewRecorder()

	middleware.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, rec.Code)
	}
}

func TestHTTPMiddlewareErrorStatus(t *testing.T) {
	cfg := &Config{Enabled: false, ServiceName: "acor"}
	tracer, _ := NewTracer(cfg)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	middleware := HTTPMiddleware(tracer)(handler)

	req := httptest.NewRequestWithContext(context.Background(), "GET", "/fail", http.NoBody)
	rec := httptest.NewRecorder()

	middleware.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, rec.Code)
	}
}

// OTLP strings must be UTF-8. One invalid span makes the exporter drop its whole batch.
func TestHTTPMiddlewareInvalidUTF8Path(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	tracer := &Tracer{provider: provider, Tracer: provider.Tracer("acor")}
	middleware := HTTPMiddleware(tracer)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	req := httptest.NewRequestWithContext(context.Background(), "GET", "/%ff", http.NoBody)
	middleware.ServeHTTP(httptest.NewRecorder(), req)

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	if !utf8.ValidString(spans[0].Name) {
		t.Errorf("span name %q is not valid UTF-8", spans[0].Name)
	}
	for _, attr := range spans[0].Attributes {
		if !utf8.ValidString(attr.Value.String()) {
			t.Errorf("attribute %s = %q is not valid UTF-8", attr.Key, attr.Value.String())
		}
	}
}
