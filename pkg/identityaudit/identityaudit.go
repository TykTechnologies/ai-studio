// Package identityaudit carries the identity refusals the audit trail
// records (identity contract section 9) from the gateway that refused to the
// control plane that writes them: requests refused for too low an assurance
// or too deep a delegation. Studio's embedded gateway records its own; a
// Microgateway sends its on the control stream
// (eventbridge.IdentityDenialTopic).
package identityaudit

import (
	"context"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// Interval is how often one agent's refusals with one code on one resource
// are reported, at most.
const Interval = time.Minute

// retryAfter is how soon a like refusal is reported after a report that was
// not delivered.
const retryAfter = 10 * time.Second

const (
	// MaxKeys bounds the agent, resource and code combinations a Reporter
	// follows at once.
	MaxKeys = 1024
	// maxHintKeys is MaxKeys for ignored hints, which stay for an hour and
	// come with ordinary traffic.
	maxHintKeys = 8192
	// HintsPerInterval bounds the ignored hints an EdgeReporter passes on in
	// an Interval; the others wait for a later one. Every App that sends a
	// hint has its first one to report after a start.
	HintsPerInterval = 512
	// evictEvery is how often a full Reporter looks for room, at most: it
	// runs on the request's path, and logs when there is none.
	evictEvery = time.Second
	// maxSends bounds the reports a Reporter is delivering at once.
	maxSends = 4
)

// Denial is one refusal. It holds ids only: never a token, a key or a jti.
type Denial struct {
	// Code is the contract's error code, and Detail the reason for the log.
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
	// AppID is the App the request authenticated as, and AgentID the App of
	// the resolved Agent (0 when it is no agent's request).
	AppID   uint `json:"app_id"`
	AgentID uint `json:"agent_id,omitempty"`
	// UserID is the Studio user the subject resolved to.
	UserID uint `json:"user_id,omitempty"`
	// ActorID is the request's actor, and SubjectID who the request was
	// for, each with the issuer that names it and how it was established.
	ActorID             string                    `json:"actor_id,omitempty"`
	ActorIssuer         string                    `json:"actor_issuer,omitempty"`
	ActorVerification   authidentity.Verification `json:"actor_verification,omitempty"`
	SubjectID           string                    `json:"subject_id,omitempty"`
	SubjectIssuer       string                    `json:"subject_issuer,omitempty"`
	SubjectVerification authidentity.Verification `json:"subject_verification,omitempty"`
	// ResourceType (proxy.AuthTarget*) and ResourceID are what the request
	// addressed; empty when it named no resource.
	ResourceType string `json:"resource_type,omitempty"`
	ResourceID   uint   `json:"resource_id,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	// Suppressed counts the like refusals since the last report delivered
	// that were not reported themselves, or whose report was not delivered.
	Suppressed int `json:"suppressed,omitempty"`
	// Ignored: the request went on without the on-behalf-of hint it was not
	// permitted (ErrOnBehalfOfNotPermitted only); a later check may still
	// have refused it.
	Ignored bool `json:"ignored,omitempty"`
}

// Audited reports whether refusals with code are recorded: assurance,
// delegation depth and on-behalf-of hints only.
func Audited(code string) bool {
	switch code {
	case authidentity.ErrInsufficientIdentityAssurance, authidentity.ErrDelegationDepthExceeded, authidentity.ErrOnBehalfOfNotPermitted:
		return true
	}
	return false
}

// Records reports whether the audit trail records refusal e: one with an
// Audited code, or an agent's that asks for it.
func Records(e *authidentity.Error) bool {
	return Audited(e.Code) || e.Audit && e.Code == authidentity.ErrInvalidToken && e.AppID != 0
}

// Recordable is Records for a report: an invalid token only as an agent's,
// which New gives as the App too.
func (d *Denial) Recordable() bool {
	return Audited(d.Code) || d.Code == authidentity.ErrInvalidToken && d.AgentID != 0 && d.AppID != 0
}

// New is the denial for refusal e of the request of ctx, whose caller is c
// (nil when it has none).
func New(ctx context.Context, e *authidentity.Error, c *authidentity.IdentityContext) Denial {
	d := Denial{Code: e.Code, Detail: e.Detail, RequestID: requestid.FromContext(ctx)}
	if c != nil {
		d.SetIdentity(c)
	}
	if e.Audit {
		// Refused before the request had an App or Agent.
		d.AppID, d.AgentID = e.AppID, e.AppID
	}
	return d
}

// SetIdentity fills the caller from the request's identity.
func (d *Denial) SetIdentity(c *authidentity.IdentityContext) {
	d.AppID, d.UserID = c.AppID, c.UserID
	if n, err := strconv.ParseUint(c.AgentID, 10, 32); err == nil {
		d.AgentID = uint(n)
	}
	if c.Actor != nil {
		d.ActorID, d.ActorIssuer, d.ActorVerification = c.Actor.ID, c.Actor.Issuer, c.Actor.Verification
	}
	if c.Subject != nil {
		d.SubjectID, d.SubjectIssuer, d.SubjectVerification = c.Subject.ID, c.Subject.Issuer, c.Subject.Verification
	}
}

type denialKey struct {
	caller       uint
	code         string
	resourceType string
	resourceID   uint
	ignored      bool
}

// key is what the rate limit counts by: the agent (or the App, when it is
// no agent's), the resource and the code.
func (d *Denial) key() denialKey {
	caller := d.AgentID
	if caller == 0 {
		caller = d.AppID
	}
	return denialKey{caller: caller, code: d.Code, resourceType: d.ResourceType, resourceID: d.ResourceID, ignored: d.Ignored}
}

// window is what is known of like denials: when one was last passed on, and
// how many were not since.
type window struct {
	reported   time.Time
	suppressed int
}

// addCounts adds counts of refusals, which may come from an edge, without
// overflow.
func addCounts(a, b int) int {
	if b > math.MaxInt32-a {
		return math.MaxInt32
	}
	return a + b
}

// Reporter passes denials on, rate limited, without blocking the request
// they came from. The zero value is not usable: NewReporter.
type Reporter struct {
	every time.Duration
	send  func(Denial) error
	now   func() time.Time
	slots chan struct{}
	max   int // combinations followed at once
	burst int // passed on in an Interval at most; 0 is no limit

	mu   sync.Mutex
	seen map[denialKey]*window
	// scanned is when evict last ran.
	scanned time.Time
	// burstFrom is when the Interval began in which passed were passed on.
	burstFrom time.Time
	passed    int
	// closed: Close has run, and what comes after is dropped.
	closed bool

	dropped atomic.Int64
}

// NewReporter reports to send at most once per agent, resource and code in
// every. send runs on its own goroutine; a denial it fails on is not sent
// again, but counts in the next like report, which may follow after
// retryAfter.
func NewReporter(every time.Duration, send func(Denial) error) *Reporter {
	return &Reporter{every: every, send: send, now: time.Now, slots: make(chan struct{}, maxSends), max: MaxKeys, seen: map[denialKey]*window{}}
}

// Dropped is how many denials were lost: no report delivered or still to
// come counts them. Rate limited ones, and those whose report was not
// delivered, are not lost while a later report can (Suppressed).
func (r *Reporter) Dropped() int64 { return r.dropped.Load() }

// CloseWait bounds how long Close waits for the reports being delivered.
const CloseWait = 5 * time.Second

// Close waits for the reports being delivered (CloseWait at most) and logs
// how many refusals the rate limit still held back: no later report will
// carry them. Close it before what send writes to.
func (r *Reporter) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	lost := 0
	for _, w := range r.seen {
		lost += w.suppressed
	}
	r.mu.Unlock()
	r.lost(lost)

	timeout := time.NewTimer(CloseWait)
	defer timeout.Stop()
	for i := range maxSends {
		select {
		case r.slots <- struct{}{}:
		case <-timeout.C:
			log.Warn().Int("in_flight", maxSends-i).Msg("Stopped waiting for identity refusals to be recorded in the audit trail")
			return
		}
	}
}

// lost logs n refusals held back that no report will carry.
func (r *Reporter) lost(n int) {
	if n > 0 {
		log.Warn().Int("lost", n).Int64("dropped", r.dropped.Add(int64(n))).
			Msg("Identity refusals held back or not delivered were not counted in the audit trail")
	}
}

// Report passes d on unless its like was reported within the interval; the
// next one that is passed on carries the count.
func (r *Reporter) Report(d Denial) {
	at, ok := r.admit(&d)
	if !ok {
		return
	}
	select {
	case r.slots <- struct{}{}:
	default:
		r.undelivered(d, at, "too many reports in flight")
		return
	}
	go func() {
		defer func() { <-r.slots }()
		if err := r.send(d); err != nil {
			r.undelivered(d, at, err.Error())
		}
	}()
}

// undelivered puts d, passed on at at, back on its window: the next like
// report counts it, and need not wait the whole interval.
func (r *Reporter) undelivered(d Denial, at time.Time, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.seen[d.key()]
	if r.closed || w == nil {
		r.drop(d, why)
		return
	}
	w.suppressed = addCounts(w.suppressed, addCounts(d.Suppressed, 1))
	if w.reported.Equal(at) {
		w.reported = at.Add(min(retryAfter, r.every) - r.every)
	}
	log.Warn().Str("code", d.Code).Uint("app_id", d.AppID).Str("reason", why).
		Msg("Identity refusal not recorded in the audit trail; the next like it will count it")
}

// admit applies the rate limit. When d passes it sets d.Suppressed, and
// returns when that was.
func (r *Reporter) admit(d *Denial) (time.Time, bool) {
	now, key := r.now(), d.key()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		r.drop(*d, "shutting down")
		return now, false
	}
	w := r.seen[key]
	if w == nil {
		if len(r.seen) >= r.max {
			if now.Sub(r.scanned) < evictEvery {
				r.dropped.Add(int64(addCounts(d.Suppressed, 1)))
				return now, false
			}
			r.scanned = now
			if !r.evict(now) {
				r.drop(*d, "too many different denials")
				return now, false
			}
		}
		if !r.inBurst(now) {
			r.dropped.Add(int64(addCounts(d.Suppressed, 1)))
			return now, false
		}
		r.seen[key] = &window{reported: now}
		return now, true
	}
	if now.Sub(w.reported) < r.every || !r.inBurst(now) {
		// A denial from an edge stands for those the edge held back.
		w.suppressed = addCounts(w.suppressed, addCounts(d.Suppressed, 1))
		return now, false
	}
	d.Suppressed = addCounts(d.Suppressed, w.suppressed)
	*w = window{reported: now}
	return now, true
}

// inBurst counts a denial about to be passed on, and reports whether burst
// has room for it.
func (r *Reporter) inBurst(now time.Time) bool {
	if r.burst == 0 {
		return true
	}
	if now.Sub(r.burstFrom) >= Interval {
		r.burstFrom, r.passed = now, 0
	}
	if r.passed >= r.burst {
		return false
	}
	r.passed++
	return true
}

// evict forgets the combinations whose interval is over, and reports
// whether there were any. Refusals held back since are counted as dropped.
func (r *Reporter) evict(now time.Time) bool {
	before, lost := len(r.seen), 0
	for k, w := range r.seen {
		if now.Sub(w.reported) >= r.every {
			lost += w.suppressed
			delete(r.seen, k)
		}
	}
	r.lost(lost)
	return len(r.seen) < before
}

func (r *Reporter) drop(d Denial, why string) {
	n := r.dropped.Add(int64(addCounts(d.Suppressed, 1)))
	log.Warn().Str("code", d.Code).Uint("app_id", d.AppID).Str("reason", why).Int64("dropped", n).
		Msg("Identity refusal not recorded in the audit trail")
}

// HintInterval is how often one caller's ignored on-behalf-of hints on one
// resource are reported, at most.
const HintInterval = time.Hour

// EdgeReporter passes on one Microgateway's denials: a refusal at most every
// Interval, an ignored on-behalf-of hint every HintInterval. Ignored hints
// come with ordinary traffic, so they have a limit, room and deliveries of
// their own: many of them never cost a refusal its record.
type EdgeReporter struct{ refused, ignored *Reporter }

// NewEdgeReporter reports to send (NewReporter). early shortens both
// intervals: the control plane's are a little under the edge's, so that
// reports sent on time are not held back by network jitter.
func NewEdgeReporter(early time.Duration, send func(Denial) error) *EdgeReporter {
	r := &EdgeReporter{refused: NewReporter(Interval-early, send), ignored: NewReporter(HintInterval-early, send)}
	r.ignored.max, r.ignored.burst = maxHintKeys, HintsPerInterval
	return r
}

// Report is Reporter.Report.
func (r *EdgeReporter) Report(d Denial) {
	if d.Ignored {
		r.ignored.Report(d)
		return
	}
	r.refused.Report(d)
}

// Close is Reporter.Close.
func (r *EdgeReporter) Close() {
	var wg sync.WaitGroup
	wg.Go(r.ignored.Close)
	wg.Go(r.refused.Close)
	wg.Wait()
}
