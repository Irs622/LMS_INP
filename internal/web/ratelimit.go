package web

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RateLimitIP normalizes a client IP for rate-limit bucketing. IPv6 addresses
// (excluding IPv4-mapped IPv6) are aggregated to their /64 prefix so a single
// subscriber cannot bypass limits by rotating interface identifiers.
func RateLimitIP(raw string) string {
	s := strings.TrimSpace(raw)
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return s
	}
	if addr.Is4In6() {
		return addr.Unmap().String()
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

const maxTrackedKeys = 10000

// RateLimiter is the generic name for the sliding-window limiter below; it is
// also used to bound public registration attempts, not only failed logins.
type RateLimiter = LoginRateLimiter

// NewRateLimiter constructs a RateLimiter allowing maxAttempts recorded
// attempts per key inside the sliding window.
func NewRateLimiter(maxAttempts int, window time.Duration) *RateLimiter {
	return NewLoginRateLimiter(maxAttempts, window)
}

// LoginRateLimiter bounds repeated failed login attempts using an in-memory sliding window.
type LoginRateLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	maxKeys     int
	attempts    map[string][]time.Time
}

// NewLoginRateLimiter constructs a LoginRateLimiter allowing maxAttempts failures per window.
func NewLoginRateLimiter(maxAttempts int, window time.Duration) *LoginRateLimiter {
	return newLoginRateLimiterWithCap(maxAttempts, window, maxTrackedKeys)
}

func newLoginRateLimiterWithCap(maxAttempts int, window time.Duration, maxKeys int) *LoginRateLimiter {
	if maxKeys <= 0 {
		maxKeys = maxTrackedKeys
	}
	return &LoginRateLimiter{
		maxAttempts: maxAttempts,
		window:      window,
		maxKeys:     maxKeys,
		attempts:    make(map[string][]time.Time),
	}
}

// Allow reports whether key has remaining quota inside the current time window.
func (l *LoginRateLimiter) Allow(key string) bool {
	if l == nil || key == "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	recent := l.pruneLocked(key, now)
	return len(recent) < l.maxAttempts
}

// TryAcquire atomically checks quota and records the attempt in one lock
// hold, so a concurrent burst cannot all pass Allow before any of them
// records. Returns false (and records nothing) when quota is exhausted.
func (l *LoginRateLimiter) TryAcquire(key string) bool {
	if l == nil || key == "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	recent := l.pruneLocked(key, now)
	if len(recent) >= l.maxAttempts {
		return false
	}
	l.recordLocked(key, now)
	return true
}

// RetryAfter returns how long until the oldest in-window attempt for key
// expires (0 when quota is available), for Retry-After headers.
func (l *LoginRateLimiter) RetryAfter(key string) time.Duration {
	if l == nil || key == "" {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	recent := l.pruneLocked(key, now)
	if len(recent) < l.maxAttempts || len(recent) == 0 {
		return 0
	}
	d := recent[0].Add(l.window).Sub(now)
	if d < 0 {
		return 0
	}
	return d
}

// RecordFailure records a failed attempt timestamp for key.
func (l *LoginRateLimiter) RecordFailure(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	l.recordLocked(key, time.Now())
}

func (l *LoginRateLimiter) recordLocked(key string, now time.Time) {
	if _, exists := l.attempts[key]; !exists && l.maxKeys > 0 && len(l.attempts) >= l.maxKeys {
		// Bounded sampling keeps eviction latency steady under the global mutex
		// instead of scanning all tracked keys on every new insertion.
		const sampleLimit = 64
		checked := 0
		for k := range l.attempts {
			l.pruneLocked(k, now)
			checked++
			if checked >= sampleLimit {
				break
			}
		}
		for len(l.attempts) >= l.maxKeys {
			l.evictSampledOldestLocked(sampleLimit)
		}
	}
	recent := l.pruneLocked(key, now)
	recent = append(recent, now)
	if l.maxAttempts > 0 && len(recent) > l.maxAttempts {
		recent = recent[len(recent)-l.maxAttempts:]
	}
	l.attempts[key] = recent
}

func (l *LoginRateLimiter) evictSampledOldestLocked(sampleLimit int) {
	var oldestKey string
	var oldestTime time.Time
	first := true
	checked := 0
	for k, ts := range l.attempts {
		var latest time.Time
		if len(ts) > 0 {
			latest = ts[len(ts)-1]
		}
		if first || latest.Before(oldestTime) {
			oldestKey = k
			oldestTime = latest
			first = false
		}
		checked++
		if checked >= sampleLimit {
			break
		}
	}
	if !first {
		delete(l.attempts, oldestKey)
	}
}

// Cleanup removes expired attempt entries across all tracked keys and returns the number of removed keys.
func (l *LoginRateLimiter) Cleanup() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	removed := 0
	for k := range l.attempts {
		if len(l.pruneLocked(k, now)) == 0 {
			removed++
		}
	}
	return removed
}

// Reset clears failure history for key after a successful login.
func (l *LoginRateLimiter) Reset(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

// Release gives back one attempt previously taken with TryAcquire. Unlike
// Reset it leaves the other recorded attempts in place, so one success does
// not wipe the failure history of everyone sharing the key.
func (l *LoginRateLimiter) Release(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	recent := l.pruneLocked(key, time.Now())
	if len(recent) <= 1 {
		delete(l.attempts, key)
		return
	}
	l.attempts[key] = recent[:len(recent)-1]
}

func (l *LoginRateLimiter) pruneLocked(key string, now time.Time) []time.Time {
	cutoff := now.Add(-l.window)
	existing := l.attempts[key]
	if len(existing) == 0 {
		return nil
	}
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
		return nil
	}
	l.attempts[key] = kept
	return kept
}

// PublicRateLimitMiddleware bounds general web traffic per IP so public
// pages, the catalog, and session-backed views cannot be hammered without
// limit. Authenticated traffic (validated session principal from LoadSession)
// is counted per user+IP with a higher ceiling (HTMX partials); anonymous
// traffic — landing, catalog,
// login, verify — a lower one. Mutating requests (POST/PUT/PATCH/DELETE) are
// bounded per user+IP (authenticated) or per IP (anonymous) so expensive
// mutations cannot be abused without limit. Static assets and /healthz are
// mounted outside this middleware.
// Optional anon/authed limiters may be supplied so the caller can run periodic
// cleanup; defaults are allocated when omitted.
func PublicRateLimitMiddleware(limiters ...*RateLimiter) func(http.Handler) http.Handler {
	var anon, authed *RateLimiter
	if len(limiters) > 0 {
		anon = limiters[0]
	}
	if len(limiters) > 1 {
		authed = limiters[1]
	}
	if anon == nil {
		anon = NewRateLimiter(240, time.Minute)
	}
	if authed == nil {
		authed = NewRateLimiter(600, time.Minute)
	}
	// Login, registration, and verification have their own tighter limiters;
	// this is only a flood guard, sized for ~100 people logging in from one IP.
	postAnon := NewRateLimiter(240, time.Minute)
	postAuthed := NewRateLimiter(120, time.Minute)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := PrincipalFromContext(r.Context())
			ip := RateLimitIP(ClientIP(r))
			var limiter *RateLimiter
			var key string
			switch r.Method {
			case http.MethodGet, http.MethodHead:
				if p != nil {
					limiter = authed
					// Per user, not per IP: a whole office or training
					// class commonly shares one public address.
					key = "web:u:" + strconv.FormatInt(p.UserID, 10) + ":" + ip
				} else {
					limiter = anon
					key = "pub:" + ip
				}
			default:
				if p != nil {
					limiter = postAuthed
					key = "post:u:" + strconv.FormatInt(p.UserID, 10) + ":" + ip
				} else {
					limiter = postAnon
					key = "post:ip:" + ip
				}
			}
			if !limiter.TryAcquire(key) {
				w.Header().Set("Retry-After", strconv.Itoa(int(limiter.RetryAfter(key).Seconds())+1))
				Render(w, r, http.StatusTooManyRequests, ErrorPage(
					"429: Terlalu Banyak Permintaan",
					"Terlalu banyak permintaan dari alamat Anda. Silakan tunggu sebentar lalu coba lagi.",
					"/"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
