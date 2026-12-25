package web

import (
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

const maxMetricSamples = 8192

// HTTPMetricsSnapshot summarizes HTTP request counts and latency percentiles
// observed during one reporting interval.
type HTTPMetricsSnapshot struct {
	Total     int64
	Status4xx int64
	Status429 int64
	Status5xx int64
	P50Ms     int64
	P95Ms     int64
	P99Ms     int64
	MaxMs     int64
}

// HTTPMetrics records bounded-memory request latency and status code counts
// over each metrics interval without exposing an external endpoint.
type HTTPMetrics struct {
	mu        sync.Mutex
	total     int64
	status4xx int64
	status429 int64
	status5xx int64
	maxMs     int64
	samples   []int64
}

// NewHTTPMetrics creates an HTTPMetrics collector.
func NewHTTPMetrics() *HTTPMetrics {
	return &HTTPMetrics{
		samples: make([]int64, 0, 256),
	}
}

// Middleware wraps an HTTP handler to record status codes and latency.
// Internal /healthz probes are excluded so periodic health polling does not
// distort application request percentiles.
func (m *HTTPMetrics) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if m == nil || r.URL.Path == "/healthz" {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			m.Observe(status, time.Since(start))
		})
	}
}

// Observe records a single completed request status and duration.
func (m *HTTPMetrics) Observe(status int, d time.Duration) {
	if m == nil {
		return
	}
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.total++
	switch {
	case status == http.StatusTooManyRequests:
		m.status429++
		m.status4xx++
	case status >= 400 && status < 500:
		m.status4xx++
	case status >= 500:
		m.status5xx++
	}
	if ms > m.maxMs {
		m.maxMs = ms
	}
	if len(m.samples) < maxMetricSamples {
		m.samples = append(m.samples, ms)
	} else {
		// Algorithm R reservoir sampling keeps memory bounded at ~64 KiB
		// while giving every request in the window equal representation.
		if idx := rand.Int64N(m.total); idx < maxMetricSamples {
			m.samples[idx] = ms
		}
	}
}

// SnapshotAndReset computes latency percentiles for the current window and
// resets counters and samples for the next interval.
func (m *HTTPMetrics) SnapshotAndReset() HTTPMetricsSnapshot {
	if m == nil {
		return HTTPMetricsSnapshot{}
	}
	m.mu.Lock()
	snap := HTTPMetricsSnapshot{
		Total:     m.total,
		Status4xx: m.status4xx,
		Status429: m.status429,
		Status5xx: m.status5xx,
		MaxMs:     m.maxMs,
	}
	samples := m.samples
	m.total = 0
	m.status4xx = 0
	m.status429 = 0
	m.status5xx = 0
	m.maxMs = 0
	m.samples = make([]int64, 0, min(len(samples), 256))
	m.mu.Unlock()

	if len(samples) > 0 {
		slices.Sort(samples)
		snap.P50Ms = percentileInt64(samples, 50)
		snap.P95Ms = percentileInt64(samples, 95)
		snap.P99Ms = percentileInt64(samples, 99)
	}
	return snap
}

func percentileInt64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
