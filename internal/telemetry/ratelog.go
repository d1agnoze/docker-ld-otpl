package telemetry

import (
	"log/slog"
	"sync"
	"time"
)

// RateLimited logs a message at most once per interval for the same key.
type RateLimited struct {
	Interval time.Duration

	mu   sync.Mutex
	last map[string]time.Time
}

// NewRateLimited returns a logger that allows one message per key per interval.
func NewRateLimited(interval time.Duration) *RateLimited {
	return &RateLimited{Interval: interval, last: map[string]time.Time{}}
}

// Warn logs msg unless the same key was logged within the interval.
func (r *RateLimited) Warn(key, msg string, args ...any) {
	now := time.Now()
	r.mu.Lock()
	if t, ok := r.last[key]; ok && now.Sub(t) < r.Interval {
		r.mu.Unlock()
		return
	}
	r.last[key] = now
	if len(r.last) > 10000 { // keys carry container names: keep the map bounded
		for k, t := range r.last {
			if now.Sub(t) >= r.Interval {
				delete(r.last, k)
			}
		}
	}
	r.mu.Unlock()
	slog.Warn(msg, args...)
}

// Log is the plugin-wide rate-limited logger: one message per key per minute.
var Log = NewRateLimited(time.Minute)
