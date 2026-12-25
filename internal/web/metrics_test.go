package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPMetricsObservePercentilesAndReset(t *testing.T) {
	m := NewHTTPMetrics()
	for i := 1; i <= 100; i++ {
		status := http.StatusOK
		if i == 98 {
			status = http.StatusNotFound
		} else if i == 99 {
			status = http.StatusTooManyRequests
		} else if i == 100 {
			status = http.StatusInternalServerError
		}
		m.Observe(status, time.Duration(i)*time.Millisecond)
	}

	snap := m.SnapshotAndReset()
	if snap.Total != 100 || snap.Status4xx != 2 || snap.Status429 != 1 || snap.Status5xx != 1 {
		t.Fatalf("unexpected counts: %+v", snap)
	}
	if snap.P50Ms != 50 || snap.P95Ms != 95 || snap.P99Ms != 99 || snap.MaxMs != 100 {
		t.Fatalf("unexpected percentiles: %+v", snap)
	}

	// Second snapshot after reset must be zeroed.
	empty := m.SnapshotAndReset()
	if empty != (HTTPMetricsSnapshot{}) {
		t.Fatalf("expected zeroed snapshot after reset, got %+v", empty)
	}
}

func TestHTTPMetricsMiddlewareExcludesHealthz(t *testing.T) {
	m := NewHTTPMetrics()
	h := m.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/courses", nil))

	snap := m.SnapshotAndReset()
	if snap.Total != 1 {
		t.Fatalf("total = %d, want 1 (/healthz must be excluded)", snap.Total)
	}
}

func TestHTTPMetricsCapsSampleMemory(t *testing.T) {
	m := NewHTTPMetrics()
	for i := 0; i < maxMetricSamples+500; i++ {
		m.Observe(http.StatusOK, time.Millisecond)
	}
	if len(m.samples) != maxMetricSamples {
		t.Fatalf("sample buffer len = %d, want cap %d", len(m.samples), maxMetricSamples)
	}
	snap := m.SnapshotAndReset()
	if snap.Total != maxMetricSamples+500 {
		t.Fatalf("total = %d, want %d", snap.Total, maxMetricSamples+500)
	}
}
