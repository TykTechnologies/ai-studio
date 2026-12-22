// Package warnlimit limits how often a warning is logged, so a failure that
// hits every request does not flood the log.
package warnlimit

import (
	"sync"
	"time"
)

// Interval is the least time between two warnings with the same key.
const Interval = 10 * time.Second

// Limiter lets a warning through at most once per Interval per key. Its
// zero value is ready to use. Keys are never dropped: take them from a
// bounded set, never from a request.
type Limiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// Allow reports whether the warning named key may be logged now.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	if now.Sub(l.last[key]) < Interval {
		return false
	}
	l.last[key] = now
	return true
}
