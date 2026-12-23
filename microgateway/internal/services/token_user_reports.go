package services

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog/log"
)

// Reports of served tokens (TAS-84 znqr.453). A token with the groups its
// user has is served without a question. The control plane would not learn of
// it, and could take an older token with other groups for the newest: a group
// that was given and removed again would come back. So the edge sends it the
// newest such token of each user afterwards (SyncTokenUserRequest.report).
//
// No request waits for a report or fails because of one. The answer changes
// nothing here: when the control plane does change the groups, its list of the
// links says so.

const (
	// userReportInterval is the time between two reports of this edge.
	userReportInterval = 100 * time.Millisecond
	// userReportRetryMin and userReportRetryMax are how long it waits after
	// a report that failed, doubled each time.
	userReportRetryMin = time.Second
	userReportRetryMax = 30 * time.Second
	// userReportMaxAge is how long a token is held at most.
	userReportMaxAge = time.Hour
	// userReportsMax and userReportBytesMax bound the tokens held.
	userReportsMax     = 20000
	userReportBytesMax = 32 << 20
	// userReportTokenMax is the longest token the control plane reads.
	userReportTokenMax = 64 << 10
)

// userReport is a token to report. The token is a live credential: it is
// held in memory only, never logged, and dropped when it expires.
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
	refused int // for want of room, since the last warning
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
		q.refused++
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

// next takes the first report out; false, and the sender ends, when there is
// none.
func (q *userReports) next() (userReport, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.order.Front()
	if e == nil {
		q.sending = false
		return userReport{}, false
	}
	r := q.order.Remove(e).(userReport)
	delete(q.byUser, r.user)
	q.bytes -= len(r.token)
	return r, true
}

// takeRefused is how many reports had no room since the last call.
func (q *userReports) takeRefused() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := q.refused
	q.refused = 0
	return n
}

// reportDue reports whether a token with the groups held is the newest that
// this edge has served, newer than the control plane's record, and not
// reported yet.
func (u *userSyncs) reportDue(user uint, held *UserGroups, issuedAt int64) bool {
	if issuedAt <= held.IssuedAt {
		return false
	}
	u.seenMu.RLock()
	defer u.seenMu.RUnlock()
	s := u.seen[user]
	return s.of(held) && s.issuedAt == issuedAt && s.reported < issuedAt
}

// setReported notes the last token of a user taken for a report. A token that
// was dropped unsent is given back: from is its issuedAt and to 0.
func (u *userSyncs) setReported(user uint, from, to int64) {
	u.seenMu.Lock()
	defer u.seenMu.Unlock()
	if s, ok := u.seen[user]; ok && (s.reported == from || to > s.reported) {
		s.reported = to
		u.seen[user] = s
	}
}

// reportToken queues a token that link's groups are the ones of, when the
// control plane has to hear of it. One without an iat, or from the future,
// says nothing about its age.
func (a *TokenAuthenticator) reportToken(link UserLink, token tokenauth.TokenGroups, issuerID uint32, credential string) {
	u, now := &a.userSyncs, a.now()
	if u.syncer == nil || token.IssuedAt == 0 || token.IssuedAt > now.Unix() || !u.reportDue(link.UserID, link.Groups, token.IssuedAt) {
		return
	}
	r := userReport{user: link.UserID, issuerID: issuerID, token: tokenauth.BearerToken(credential), issuedAt: token.IssuedAt, expires: now.Add(userReportMaxAge)}
	if exp := time.Unix(token.ExpiresAt, 0); token.ExpiresAt != 0 && exp.Before(r.expires) {
		r.expires = exp
	}
	if len(r.token) > userReportTokenMax || !now.Before(r.expires) {
		return
	}
	ok, start := u.reports.add(r)
	if !ok { // the user's next request tries again
		if a.warnings.Allow("token-user-reports full") {
			log.Warn().Int("reports", u.reports.takeRefused()).Msg("Token auth: too many tokens wait to be reported to the control plane; until they are, an older token can give their users groups that were removed since")
		}
		return
	}
	u.setReported(link.UserID, 0, r.issuedAt)
	if start {
		go a.sendReports()
	}
}

// sendReports sends the queued reports until there are none.
func (a *TokenAuthenticator) sendReports() {
	q := &a.userSyncs.reports
	wait := q.wait
	if wait == nil {
		wait = time.Sleep
	}
	retry := userReportRetryMin
	for {
		r, ok := q.next()
		if !ok {
			return
		}
		if !a.now().Before(r.expires) {
			a.userSyncs.setReported(r.user, r.issuedAt, 0) // one that has not expired yet is queued again when it is used
			continue
		}
		if a.sendReport(r) {
			retry = userReportRetryMin
			wait(userReportInterval)
			continue
		}
		if ok, _ := q.add(r); !ok { // behind the others
			a.userSyncs.setReported(r.user, r.issuedAt, 0)
		}
		wait(retry)
		if retry *= 2; retry > userReportRetryMax {
			retry = userReportRetryMax
		}
	}
}

// sendReport sends one; false when it has to be sent again.
func (a *TokenAuthenticator) sendReport(r userReport) bool {
	ctx, cancel := context.WithTimeout(context.Background(), userSyncTimeout)
	defer cancel()
	resp, err := a.userSyncs.syncer.SyncTokenUser(ctx, &pb.SyncTokenUserRequest{IssuerId: r.issuerID, Token: r.token, Report: true})
	if err != nil {
		event := log.Debug()
		if a.warnings.Allow("token-user-reports failed") {
			event = log.Warn()
		}
		event.Err(err).Uint32("issuer_id", r.issuerID).Uint("user_id", r.user).
			Msg("Token auth: a served token could not be reported to the control plane; it is sent again until it expires")
		return false
	}
	if resp.Status != pb.SyncTokenUserResponse_SYNCED {
		log.Info().Uint32("issuer_id", r.issuerID).Uint("user_id", r.user).Str("reason", resp.Reason).
			Msg("Token auth: the control plane refused a token this gateway has served")
	}
	return true
}
