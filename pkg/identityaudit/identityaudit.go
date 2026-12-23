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
	// maxKeys bounds the agent, resource and code combinations a Reporter
	// follows at once.
	maxKeys = 1024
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
	// for, each with how it was established.
	ActorID             string                    `json:"actor_id,omitempty"`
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
}

// Audited reports whether refusals with code are recorded: assurance and
// delegation depth only.
func Audited(code string) bool {
	return code == authidentity.ErrInsufficientIdentityAssurance || code == authidentity.ErrDelegationDepthExceeded
}

// New is the denial for refusal e of the request of ctx, whose caller is c
// (nil when it has none).
func New(ctx context.Context, e *authidentity.Error, c *authidentity.IdentityContext) Denial {
	d := Denial{Code: e.Code, Detail: e.Detail, RequestID: requestid.FromContext(ctx)}
	if c != nil {
		d.SetIdentity(c)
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
		d.ActorID, d.ActorVerification = c.Actor.ID, c.Actor.Verification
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
}

// key is what the rate limit counts by: the agent (or the App, when it is
// no agent's), the resource and the code.
func (d *Denial) key() denialKey {
	caller := d.AgentID
	if caller == 0 {
		caller = d.AppID
	}
	return denialKey{caller: caller, code: d.Code, resourceType: d.ResourceType, resourceID: d.ResourceID}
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

	mu   sync.Mutex
	seen map[denialKey]*window
	// closed: Close has run, and what comes after is dropped.
	closed bool

	dropped atomic.Int64
}

// NewReporter reports to send at most once per agent, resource and code in
// every. send runs on its own goroutine; a denial it fails on is not sent
// again, but counts in the next like report, which may follow after
// retryAfter.
func NewReporter(every time.Duration, send func(Denial) error) *Reporter {
	return &Reporter{every: every, send: send, now: time.Now, slots: make(chan struct{}, maxSends), seen: map[denialKey]*window{}}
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
		if len(r.seen) >= maxKeys && !r.evict(now) {
			r.drop(*d, "too many different denials")
			return now, false
		}
		r.seen[key] = &window{reported: now}
		return now, true
	}
	if now.Sub(w.reported) < r.every {
		// A denial from an edge stands for those the edge held back.
		w.suppressed = addCounts(w.suppressed, addCounts(d.Suppressed, 1))
		return now, false
	}
	d.Suppressed = addCounts(d.Suppressed, w.suppressed)
	*w = window{reported: now}
	return now, true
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
