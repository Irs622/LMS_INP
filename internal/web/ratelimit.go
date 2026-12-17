package web

import (
	"sync"
	"time"
)

// LoginRateLimiter bounds repeated failed login attempts using an in-memory sliding window.
type LoginRateLimiter struct {
	mu          sync.Mutex
	maxAttempts int
	window      time.Duration
	attempts    map[string][]time.Time
}

// NewLoginRateLimiter constructs a LoginRateLimiter allowing maxAttempts failures per window.
func NewLoginRateLimiter(maxAttempts int, window time.Duration) *LoginRateLimiter {
	return &LoginRateLimiter{
		maxAttempts: maxAttempts,
		window:      window,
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

// RecordFailure records a failed attempt timestamp for key.
func (l *LoginRateLimiter) RecordFailure(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	recent := l.pruneLocked(key, now)
	l.attempts[key] = append(recent, now)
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
