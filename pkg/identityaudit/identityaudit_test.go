package identityaudit

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

type sink struct {
	mu  sync.Mutex
	got []Denial
	err error
}

func (s *sink) send(d Denial) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, d)
	return s.err
}

func (s *sink) all() []Denial {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Denial(nil), s.got...)
}

func testReporter(s *sink) (*Reporter, *time.Time) {
	r := NewReporter(time.Minute, s.send)
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	return r, &now
}

func denial(app, resource uint, code string) Denial {
	return Denial{Code: code, AppID: app, ResourceType: "llm", ResourceID: resource}
}

func wait(t *testing.T, s *sink, n int) []Denial {
	t.Helper()
	require.Eventually(t, func() bool { return len(s.all()) >= n }, 5*time.Second, time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	got := s.all()
	require.Len(t, got, n)
	return got
}

// A burst of like refusals is one report; the next one, after the interval,
// carries how many were held back. Another agent, resource or code has its
// own limit.
func TestReporter_RateLimitsABurst(t *testing.T) {
	s := &sink{}
	r, now := testReporter(s)
	const assurance, depth = authidentity.ErrInsufficientIdentityAssurance, authidentity.ErrDelegationDepthExceeded

	var wg sync.WaitGroup
	for range 500 {
		wg.Add(1)
		go func() { defer wg.Done(); r.Report(denial(7, 1, assurance)) }()
	}
	wg.Wait()
	assert.Zero(t, wait(t, s, 1)[0].Suppressed)

	r.Report(denial(8, 1, assurance))
	wait(t, s, 2)
	r.Report(denial(7, 2, assurance))
	wait(t, s, 3)
	r.Report(denial(7, 1, depth))
	wait(t, s, 4)

	*now = now.Add(time.Minute)
	r.Report(denial(7, 1, assurance))
	assert.Equal(t, 499, wait(t, s, 5)[4].Suppressed)
	*now = now.Add(time.Minute)
	r.Report(denial(7, 1, assurance))
	assert.Zero(t, wait(t, s, 6)[5].Suppressed, "the count starts over")
	assert.Zero(t, r.Dropped())
}

// The App an agent is resolved to is what counts, and a report that already
// stands for others (an edge's) adds them to the count.
func TestReporter_CountsReportsThatStandForOthers(t *testing.T) {
	s := &sink{}
	r, now := testReporter(s)
	d := denial(7, 1, authidentity.ErrDelegationDepthExceeded)
	d.AgentID = 9
	r.Report(d)
	wait(t, s, 1) // the reports are sent on goroutines of their own
	d.AppID, d.Suppressed = 8, 4
	r.Report(d) // the same agent through another App
	*now = now.Add(time.Minute)
	d.Suppressed = 2
	r.Report(d)
	got := wait(t, s, 2)
	assert.Equal(t, 1+4+2, got[1].Suppressed)
}

// heldBack is how many refusals the next report like d will count.
func (r *Reporter) heldBack(d Denial) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[d.key()].suppressed
}

// A report that is not delivered is not sent again, and never blocks; the
// next one like it counts it, and follows sooner than after the interval.
func TestReporter_CountsWhatIsNotDelivered(t *testing.T) {
	s := &sink{err: errors.New("no stream")}
	r, now := testReporter(s)
	d := denial(7, 1, authidentity.ErrDelegationDepthExceeded)
	first := d
	first.Suppressed = 4 // an edge's, which stands for five
	r.Report(first)
	require.Eventually(t, func() bool { return r.heldBack(d) == 5 }, 5*time.Second, time.Millisecond)

	s.mu.Lock()
	s.err = nil
	s.mu.Unlock()
	*now = now.Add(retryAfter - time.Second)
	r.Report(d)
	wait(t, s, 1)
	*now = now.Add(time.Second)
	r.Report(d)
	assert.Equal(t, 6, wait(t, s, 2)[1].Suppressed)
	assert.Zero(t, r.Dropped(), "all are counted in a report")

	// Sends that are stuck do not queue more.
	release := make(chan struct{})
	r = NewReporter(time.Minute, func(Denial) error { <-release; return nil })
	for i := range uint(maxSends + 3) {
		r.Report(denial(7, i, authidentity.ErrDelegationDepthExceeded))
	}
	for i := range uint(maxSends + 3) {
		want := 0
		if i >= maxSends {
			want = 1
		}
		assert.Equal(t, want, r.heldBack(denial(7, i, authidentity.ErrDelegationDepthExceeded)), i)
	}
	close(release)
	r.Close()
	assert.EqualValues(t, 3, r.Dropped(), "no later report will count them")
}

// Counts from an edge do not overflow.
func TestReporter_CountsAreBounded(t *testing.T) {
	r, now := testReporter(&sink{})
	d := denial(7, 1, authidentity.ErrDelegationDepthExceeded)
	d.Suppressed = math.MaxInt
	for range 3 {
		e := d
		r.admit(&e)
	}
	*now = now.Add(time.Minute)
	_, ok := r.admit(&d)
	require.True(t, ok)
	assert.Equal(t, math.MaxInt32, d.Suppressed)
}

// The combinations followed are bounded; those whose interval is over make
// room.
func TestReporter_BoundsWhatItFollows(t *testing.T) {
	s := &sink{}
	r, now := testReporter(s)
	for i := range uint(MaxKeys) {
		d := denial(7, i, authidentity.ErrDelegationDepthExceeded)
		_, ok := r.admit(&d)
		require.True(t, ok)
	}
	d := denial(7, MaxKeys, authidentity.ErrDelegationDepthExceeded)
	_, ok := r.admit(&d)
	assert.False(t, ok)
	assert.EqualValues(t, 1, r.Dropped())
	assert.Len(t, r.seen, MaxKeys)
	*now = now.Add(time.Minute)
	_, ok = r.admit(&d)
	assert.True(t, ok)
	assert.Len(t, r.seen, 1)
}

func TestAudited(t *testing.T) {
	for code, want := range map[string]bool{
		authidentity.ErrInsufficientIdentityAssurance: true,
		authidentity.ErrDelegationDepthExceeded:       true,
		authidentity.ErrOnBehalfOfNotPermitted:        true,
		authidentity.ErrSubjectRequired:               false,
		authidentity.ErrInsufficientUserAuthn:         false,
		authidentity.ErrInvalidToken:                  false,
		"":                                            false,
	} {
		assert.Equal(t, want, Audited(code), code)
	}
}

// An agent's refused token is recorded when the refusal asks for it, for that
// agent; no other invalid token is.
func TestRecords(t *testing.T) {
	refusal := func(code string, app uint, audit bool) *authidentity.Error {
		e := authidentity.NewError(code, "why").ForApp(app)
		e.Audit = audit
		return e
	}
	for name, tc := range map[string]struct {
		e    *authidentity.Error
		want bool
	}{
		"an agent's token":        {refusal(authidentity.ErrInvalidToken, 20, true), true},
		"one that does not ask":   {refusal(authidentity.ErrInvalidToken, 20, false), false},
		"nobody's token":          {refusal(authidentity.ErrInvalidToken, 0, true), false},
		"another code that asks":  {refusal(authidentity.ErrSubjectRequired, 20, true), false},
		"a code that always goes": {refusal(authidentity.ErrDelegationDepthExceeded, 0, false), true},
	} {
		assert.Equal(t, tc.want, Records(tc.e), name)
	}

	d := New(context.Background(), refusal(authidentity.ErrInvalidToken, 20, true), nil)
	assert.Equal(t, []uint{20, 20}, []uint{d.AppID, d.AgentID})
	assert.Equal(t, "why", d.Detail)
	assert.True(t, d.Recordable())
	d.AgentID = 0
	assert.False(t, d.Recordable())
	d.AgentID, d.AppID = 20, 0
	assert.False(t, d.Recordable())
}

// Close waits for the reports being delivered, and what the rate limit held
// back, or comes later, is counted as lost.
func TestReporter_Close(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var delivered atomic.Bool
	r := NewReporter(time.Minute, func(Denial) error {
		close(started)
		<-release
		delivered.Store(true)
		return nil
	})
	d := denial(7, 1, authidentity.ErrDelegationDepthExceeded)
	r.Report(d)
	r.Report(d)
	r.Report(d)
	<-started

	done := make(chan struct{})
	go func() { r.Close(); close(done) }()
	require.Eventually(t, func() bool { return r.Dropped() == 2 }, 5*time.Second, time.Millisecond, "two were held back")
	select {
	case <-done:
		t.Fatal("Close did not wait for the report being delivered")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-done
	assert.True(t, delivered.Load())

	r.Report(denial(8, 1, authidentity.ErrDelegationDepthExceeded))
	assert.EqualValues(t, 3, r.Dropped(), "nothing is delivered after Close")
	r.Close()
	assert.EqualValues(t, 3, r.Dropped(), "closing twice counts nothing twice")
}

// A full Reporter does not search for room, nor log, on every request.
func TestReporter_FullSearchesOncePerSecond(t *testing.T) {
	r, now := testReporter(&sink{})
	r.max = 1
	first := denial(7, 1, authidentity.ErrDelegationDepthExceeded)
	_, ok := r.admit(&first)
	require.True(t, ok)
	for i := range uint(3) {
		d := denial(7, 2+i, authidentity.ErrDelegationDepthExceeded)
		_, ok := r.admit(&d)
		assert.False(t, ok)
	}
	assert.Equal(t, *now, r.scanned)
	assert.EqualValues(t, 3, r.Dropped())
	*now = now.Add(evictEvery)
	d := denial(7, 9, authidentity.ErrDelegationDepthExceeded)
	_, ok = r.admit(&d)
	assert.False(t, ok)
	assert.Equal(t, *now, r.scanned)
}

// An ignored hint is reported once an hour, a rejected one once a minute,
// each with the count of those held back, and ignored ones never use up the
// room of refusals.
func TestEdgeReporter(t *testing.T) {
	s := &sink{}
	r := NewEdgeReporter(0, s.send)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	r.refused.now = func() time.Time { return now }
	r.ignored.now = r.refused.now
	ignored := denial(7, 1, authidentity.ErrOnBehalfOfNotPermitted)
	ignored.Ignored = true
	rejected := denial(7, 1, authidentity.ErrOnBehalfOfNotPermitted)

	r.Report(ignored)
	r.Report(rejected)
	wait(t, s, 2)
	now = now.Add(59 * time.Minute)
	r.Report(ignored)
	r.Report(rejected)
	got := wait(t, s, 3)
	assert.False(t, got[2].Ignored)
	now = now.Add(time.Minute)
	r.Report(ignored)
	got = wait(t, s, 4)
	assert.True(t, got[3].Ignored)
	assert.Equal(t, 1, got[3].Suppressed)

	r.ignored.max = 1
	other := ignored
	other.AppID = 8
	r.Report(other)
	assert.EqualValues(t, 1, r.ignored.Dropped())
	rejected.AppID = 8
	r.Report(rejected)
	wait(t, s, 5)
	r.Close()
}

// Many Apps with an ignored hint are reported over several minutes, and the
// rest of their reports still come.
func TestEdgeReporter_HintBurst(t *testing.T) {
	r := NewEdgeReporter(0, (&sink{}).send).ignored
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	admitted := func() (n int) {
		for app := range uint(HintsPerInterval + 5) {
			d := denial(app+1, 1, authidentity.ErrOnBehalfOfNotPermitted)
			d.Ignored = true
			if _, ok := r.admit(&d); ok {
				n++
			}
		}
		return n
	}
	assert.Equal(t, HintsPerInterval, admitted())
	assert.Zero(t, admitted())
	now = now.Add(Interval)
	assert.Equal(t, 5, admitted())
}
