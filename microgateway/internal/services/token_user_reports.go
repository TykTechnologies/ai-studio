package services

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Reports of served tokens (TAS-84 znqr.453). A token with the groups its
// user has is served without a question. The control plane would not learn of
// it, and could take an older token with other groups for the newest: a group
// that was given and removed again would come back. So the edge sends it the
// newest such token of each user afterwards (SyncTokenUserRequest.report).
//
// So it does with a token of other groups that was answered 503, as the
// control plane could not decide: that token may be the one that takes a
// group away, and its client may not try again.
//
// No request waits for a report or fails because of one. The answer changes
// nothing here: when the control plane does change the groups, its list of the
// links says so.

const (
	// userReportInterval is the time between two reports of this edge.
	userReportInterval = 100 * time.Millisecond
	// userReportPause is how long an issuer's reports wait after one failed.
	// The control plane may be away, or unable to check this issuer's tokens
	// only: the other issuers' go on.
	userReportPause = time.Minute
	// userReportWait is the wait when the control plane has too many reports,
	// and between two looks at a queue of which every issuer waits.
	userReportWait = time.Second
	// userReportSkew is how far ahead the issuer's clock may be. The control
	// plane counts such a token as issued now.
	userReportSkew = time.Minute
	// userReportMaxAge is how long a token is held at most.
	userReportMaxAge = time.Hour
	// userReportsMax and userReportBytesMax bound the tokens held.
	userReportsMax     = 20000
	userReportBytesMax = 32 << 20
	// userReportTokenMax is the longest token the control plane reads.
	userReportTokenMax = 64 << 10
)

// userReport is a token to report. The token is a live credential: it is
// held in memory only, never logged, and dropped once it has expired.
type userReport struct {
	user     uint
	issuerID uint32
	token    string
	issuedAt int64
	expires  time.Time
}

// userReports is the queue: the newest token of each user, oldest first. One
// goroutine sends them, while there are any.
type userReports struct {
	mu      sync.Mutex
	byUser  map[uint]*list.Element // of order; its values are userReport
	order   list.List
	bytes   int
	sending bool
	paused  map[uint32]time.Time // until when, by issuer
	dropped int                  // unsent, since the last warning
	// wait is time.Sleep, but in tests.
	wait func(time.Duration)
}

// add queues r unless a token at least as new is queued for the user. ok is
// false when there is no room; start is true when the caller has to start the
// sender.
func (q *userReports) add(r userReport) (ok, start bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.byUser[r.user]
	held := 0
	if e != nil {
		old := e.Value.(userReport)
		if old.issuedAt >= r.issuedAt {
			return true, false
		}
		held = len(old.token)
	}
	if (e == nil && len(q.byUser) >= userReportsMax) || q.bytes-held+len(r.token) > userReportBytesMax {
		q.dropped++
		return false, false
	}
	q.bytes += len(r.token) - held
	if e != nil {
		e.Value = r // in its place
	} else {
		if q.byUser == nil {
			q.byUser = map[uint]*list.Element{}
		}
		q.byUser[r.user] = q.order.PushBack(r)
	}
	start = !q.sending
	q.sending = true
	return true, start
}

// next takes out the first report whose issuer is not paused, and the ones
// that are over: expired, or held for too long. ok is false when no report is
// due now; the sender ends when it is told so with done, as none is left.
func (q *userReports) next(now time.Time) (r userReport, over []userReport, ok, done bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for id, until := range q.paused {
		if !now.Before(until) {
			delete(q.paused, id)
		}
	}
	take := func(e *list.Element) userReport {
		r := q.order.Remove(e).(userReport)
		delete(q.byUser, r.user)
		q.bytes -= len(r.token)
		return r
	}
	var first *list.Element
	for e := q.order.Front(); e != nil; {
		cur, held := e, e.Value.(userReport)
		e = e.Next()
		if !now.Before(held.expires) {
			over = append(over, take(cur))
		} else if _, paused := q.paused[held.issuerID]; first == nil && !paused {
			first = cur
		}
	}
	q.dropped += len(over)
	if first != nil {
		return take(first), over, true, false
	}
	done = q.order.Len() == 0
	q.sending = !done
	return userReport{}, over, false, done
}

// pause has an issuer's reports wait until then.
func (q *userReports) pause(issuerID uint32, until time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.paused == nil {
		q.paused = map[uint32]time.Time{}
	}
	q.paused[issuerID] = until
}

// takeDropped is how many reports were dropped unsent since the last call.
func (q *userReports) takeDropped() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.dropped
	q.dropped = 0
	return n
}

// reportDue reports whether a token with the groups held is newer than the
// control plane's record and than the last one reported. One without an iat
// (0) never is.
func (u *userSyncs) reportDue(user uint, held *UserGroups, issuedAt int64) bool {
	if issuedAt <= held.IssuedAt {
		return false
	}
	u.seenMu.RLock()
	defer u.seenMu.RUnlock()
	s := u.seen[user]
	return s.of(held) && s.reported < issuedAt
}

// setReported notes the last token of a user taken for a report. A token that
// was dropped unsent is given back: from is its issuedAt and to 0. So is an
// older one whose place in the queue it took.
func (u *userSyncs) setReported(user uint, from, to int64) {
	u.seenMu.Lock()
	defer u.seenMu.Unlock()
	if s, ok := u.seen[user]; ok && (s.reported <= from || to > s.reported) {
		s.reported = to
		u.seen[user] = s
	}
}

// reportToken queues a token of user that the control plane has to hear of.
// One from the far future says nothing about its age.
func (a *TokenAuthenticator) reportToken(user uint, token tokenauth.TokenGroups, issuerID uint32, credential string) {
	u, now := &a.userSyncs, a.now()
	if u.syncer == nil || token.IssuedAt > now.Add(userReportSkew).Unix() {
		return
	}
	r := userReport{user: user, issuerID: issuerID, token: tokenauth.BearerToken(credential), issuedAt: token.IssuedAt, expires: now.Add(userReportMaxAge)}
	if exp := time.Unix(token.ExpiresAt, 0); token.ExpiresAt != 0 && exp.Before(r.expires) {
		r.expires = exp
	}
	if len(r.token) > userReportTokenMax || !now.Before(r.expires) {
		return
	}
	ok, start := u.reports.add(r)
	if !ok { // the user's next request tries again
		a.warnReportsDropped()
		return
	}
	u.setReported(user, 0, r.issuedAt)
	if start {
		go a.sendReports()
	}
}

// warnReportsDropped says now and then how many reports were dropped.
func (a *TokenAuthenticator) warnReportsDropped() {
	if a.warnings.Allow("token-user-reports dropped") {
		log.Warn().Int("reports", a.userSyncs.reports.takeDropped()).
			Msg("Token auth: served tokens were not reported to the control plane, as too many wait or they expired first; an older token can give their users groups that were removed since")
	}
}

// sendReports sends the queued reports until there are none.
func (a *TokenAuthenticator) sendReports() {
	q := &a.userSyncs.reports
	wait := q.wait
	if wait == nil {
		wait = time.Sleep
	}
	for {
		r, over, ok, done := q.next(a.now())
		for _, o := range over { // one that has not expired yet is queued again when it is used
			a.userSyncs.setReported(o.user, o.issuedAt, 0)
		}
		if len(over) > 0 {
			a.warnReportsDropped()
		}
		if done {
			return
		}
		if !ok {
			wait(userReportWait)
			continue
		}
		err := a.sendReport(r)
		if err == nil {
			wait(userReportInterval)
			continue
		}
		if ok, _ := q.add(r); !ok { // behind the others
			a.userSyncs.setReported(r.user, r.issuedAt, 0)
			a.warnReportsDropped()
		}
		if status.Code(err) == codes.ResourceExhausted {
			wait(userReportWait)
			continue
		}
		q.pause(r.issuerID, a.now().Add(userReportPause))
		wait(userReportInterval)
	}
}

// sendReport sends one. An error means that it has to be sent again.
func (a *TokenAuthenticator) sendReport(r userReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), userSyncTimeout)
	defer cancel()
	// The kinds are few: the warnings are limited by them.
	event := func(kind string, level zerolog.Level) *zerolog.Event {
		if !a.warnings.Allow("token-user-reports " + kind) {
			level = zerolog.DebugLevel
		}
		return log.WithLevel(level).Uint32("issuer_id", r.issuerID).Uint("user_id", r.user)
	}
	resp, err := a.userSyncs.syncer.SyncTokenUser(ctx, &pb.SyncTokenUserRequest{IssuerId: r.issuerID, Token: r.token, Report: true})
	if err != nil {
		event("failed", zerolog.WarnLevel).Err(err).Msg("Token auth: a served token could not be reported to the control plane; it is sent again until it expires")
		return err
	}
	if resp.Status != pb.SyncTokenUserResponse_SYNCED {
		event("refused", zerolog.InfoLevel).Str("reason", resp.Reason).Msg("Token auth: the control plane refused a token this gateway has served")
	}
	return nil
}
