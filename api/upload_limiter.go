package api

import (
	"math"
	"sync"
	"time"
)

// uploadRate is one limit on a user: max at once, and as many again in each
// window, evenly.
type uploadRate struct {
	max    int
	window time.Duration
}

var (
	// uploadRequests is for uploads of tool decisions, each of up to
	// toolrules.MaxBatch.
	uploadRequests = uploadRate{60, time.Minute}
	// uploadDecisions is for the decisions in them: as many as 50 agents with a
	// call each second. The 86,400 that one such agent makes in a day offline
	// take half an hour.
	uploadDecisions = uploadRate{3000, time.Minute}
	// uploadReports is for reports of working copies, one for each start of a
	// session.
	uploadReports = uploadRate{120, time.Minute}
)

// uploadLimiter limits the uploads of each user, in memory and so per replica.
// What it refuses does not count, and the time that it returns is when the same
// upload fits, if nothing else is sent. A nil one refuses nothing.
type uploadLimiter struct {
	now   func() time.Time
	mu    sync.Mutex
	used  map[uploadKey]uploadUse
	swept time.Time
}

type uploadKey struct {
	user uint
	rate uploadRate
}

// uploadUse is how much of a rate was in use at a time. It gets less evenly.
type uploadUse struct {
	n  float64
	at time.Time
}

func newUploadLimiter() *uploadLimiter {
	return &uploadLimiter{now: time.Now, used: map[uploadKey]uploadUse{}}
}

func (u uploadUse) left(r uploadRate, now time.Time) float64 {
	return max(0, u.n-float64(r.max)*max(0, now.Sub(u.at).Seconds())/r.window.Seconds())
}

// take counts n for the user, all or none. If they do not fit, it returns how
// long to wait, in whole seconds.
func (l *uploadLimiter) take(user uint, r uploadRate, n int) (wait time.Duration, ok bool) {
	if l == nil || n == 0 {
		return 0, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	key := uploadKey{user, r}
	used := l.used[key].left(r, now) + float64(n)
	if over := used - float64(r.max); over > 1e-6 {
		seconds := math.Ceil(over*r.window.Seconds()/float64(r.max) - 1e-6)
		return time.Duration(max(1, seconds)) * time.Second, false
	}
	l.used[key] = uploadUse{used, now}
	return 0, true
}

// giveBack uncounts n that take counted.
func (l *uploadLimiter) giveBack(user uint, r uploadRate, n int) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now, key := l.now(), uploadKey{user, r}
	l.used[key] = uploadUse{max(0, l.used[key].left(r, now)-float64(n)), now}
}

// sweep forgets users with nothing in use, once a minute.
func (l *uploadLimiter) sweep(now time.Time) {
	if now.Sub(l.swept) < time.Minute {
		return
	}
	l.swept = now
	for key, u := range l.used {
		if u.left(key.rate, now) == 0 {
			delete(l.used, key)
		}
	}
}
