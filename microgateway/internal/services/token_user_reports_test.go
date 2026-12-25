package services

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// reportsFixture is an edge whose user got eng from a token of 300 s ago. The
// test decides each report's outcome, and when the sender goes on: sent has
// each token as it arrives, results its answer, waits each pause the sender
// asks for, and goOn ends that.
type reportsFixture struct {
	*groupsFixture
	now     int64
	sent    chan string
	results chan error
	waits   chan time.Duration
	goOn    chan struct{}
	clock   atomic.Int64 // seconds the edge's clock is ahead
}

func newReportsFixture(t *testing.T) *reportsFixture {
	t.Helper()
	f := &reportsFixture{groupsFixture: newGroupsFixture(t), now: time.Now().Unix(), sent: make(chan string), results: make(chan error), waits: make(chan time.Duration), goOn: make(chan struct{})}
	f.hold(t, linkWithGroups(f.now-300, groupEng))
	f.a.now = func() time.Time { return time.Unix(f.now+f.clock.Load(), 0) }
	f.hub.report = func(token string) (*pb.SyncTokenUserResponse, error) {
		f.sent <- token
		if err := <-f.results; err != nil {
			return nil, err
		}
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}, nil
	}
	f.a.userSyncs.reports.wait = func(d time.Duration) { f.waits <- d; <-f.goOn }
	return f
}

func (f *reportsFixture) token(age int64, groups string) string {
	return "alice|cli|" + strconv.FormatInt(f.now-age, 10) + "|" + groups
}

// within and give are a receive and a send that fail the test after 10 s, and
// say what did not come.
func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		require.FailNow(t, "still missing after 10 s: "+what)
		panic("unreachable")
	}
}

func give[T any](t *testing.T, ch chan<- T, v T, what string) {
	t.Helper()
	select {
	case ch <- v:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "still missing after 10 s: "+what)
	}
}

// report, answer, pause and resume are the steps of one report.
func (f *reportsFixture) report(t *testing.T, want string) {
	t.Helper()
	assert.Equal(t, want, within(t, f.sent, "the report of "+want))
}

func (f *reportsFixture) answer(t *testing.T, err error) {
	t.Helper()
	give(t, f.results, err, "a report that waits for its answer")
}

func (f *reportsFixture) pause(t *testing.T) time.Duration {
	t.Helper()
	return within(t, f.waits, "the sender's pause")
}

func (f *reportsFixture) resume(t *testing.T) {
	t.Helper()
	give(t, f.goOn, struct{}{}, "a sender that pauses")
}

// answers takes the next report, answers err and returns the sender's pause,
// which lasts until goOn.
func (f *reportsFixture) answers(t *testing.T, want string, err error) time.Duration {
	t.Helper()
	f.report(t, want)
	f.answer(t, err)
	return f.pause(t)
}

// idle waits until the sender has ended: nothing is queued.
func (f *reportsFixture) idle(t *testing.T) {
	t.Helper()
	q := &f.a.userSyncs.reports
	require.Eventually(t, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return !q.sending
	}, 10*time.Second, time.Millisecond)
	assert.Zero(t, q.bytes)
	assert.Empty(t, q.byUser)
}

// droppedUnsent waits until the queue is empty and its last report was given
// back, which the sender does just after it took it out: from then on a token
// of the user is queued again.
func (f *reportsFixture) droppedUnsent(t *testing.T) {
	t.Helper()
	f.idle(t)
	u := &f.a.userSyncs
	require.Eventually(t, func() bool {
		u.seenMu.RLock()
		defer u.seenMu.RUnlock()
		return u.seen[edgeUser].reported == 0
	}, 10*time.Second, time.Millisecond, "the dropped report was not given back")
}

// znqr.453: the edge reports the newest token of a user that it served
// without a question, once, and no other.
func TestReportToken(t *testing.T) {
	f := newReportsFixture(t)
	for _, token := range []string{f.token(300, "eng"), f.token(400, "eng"), f.token(350, "ops"), f.token(-600, "eng"), f.token(0, "act:helper"), "alice|cli|0|eng"} {
		require.NoError(t, f.auth(token))
	}
	f.idle(t)
	f.a.userSyncs.seen = nil // of the token from the far future

	require.NoError(t, f.auth(f.token(200, "eng")))
	f.report(t, f.token(200, "eng"))
	// The control plane does not answer: requests are served all the same.
	for _, age := range []int64{200, 100, 150, 50, 100} {
		require.NoError(t, f.auth(f.token(age, "eng")))
	}
	f.answer(t, nil)
	assert.Equal(t, userReportInterval, f.pause(t))
	f.resume(t)
	f.answers(t, f.token(50, "eng"), nil) // the newest of those that waited
	require.NoError(t, f.auth(f.token(50, "eng")))
	require.NoError(t, f.auth(f.token(200, "eng")))
	f.resume(t)
	f.idle(t)
	assert.Zero(t, f.hub.asked())

	// One that is not reported, from the far future, does not have the ones
	// before it reported again.
	require.NoError(t, f.auth(f.token(-600, "eng")))
	require.NoError(t, f.auth(f.token(50, "eng")))
	f.idle(t)

	// The issuer's clock is a little ahead.
	require.NoError(t, f.auth(f.token(-2, "eng")))
	f.answers(t, f.token(-2, "eng"), nil)
	require.NoError(t, f.auth(f.token(-2, "eng")))
	f.resume(t)
	f.idle(t)

	// The control plane counts it as issued now, and has said so.
	f.a.userSyncs.seen = nil // a restart
	f.hold(t, linkWithGroups(f.now, groupEng))
	require.NoError(t, f.auth(f.token(-2, "eng")))
	f.idle(t)

	// A list with the groups the user had does not start it again.
	f.hold(t, linkWithGroups(f.now-300, groupEng))
	require.NoError(t, f.auth(f.token(50, "eng")))
	f.answers(t, f.token(50, "eng"), nil)
	f.hold(t, linkWithGroups(f.now-300, groupEng))
	require.NoError(t, f.auth(f.token(50, "eng")))
	f.resume(t)
	f.idle(t)
}

// The issuer of one token cannot be checked by the control plane. Its reports
// wait a minute after each try; those of other issuers go on.
func TestReportToken_OneIssuerFails(t *testing.T) {
	f := newReportsFixture(t)
	q := &f.a.userSyncs.reports
	far := time.Unix(f.now, 0).Add(time.Hour)
	for i := range 60 {
		_, _ = q.add(userReport{user: uint(1000 + i), issuerID: 8, token: "broken", issuedAt: 1, expires: far})
	}
	_, _ = q.add(userReport{user: 1, issuerID: 7, token: "healthy", issuedAt: 1, expires: far})
	go f.a.sendReports()
	away := status.Error(codes.Unavailable, "the token could not be checked")
	assert.Equal(t, userReportInterval, f.answers(t, "broken", away))
	f.resume(t)
	assert.Equal(t, userReportInterval, f.answers(t, "healthy", nil), "the next report")
	for range 3 {
		f.resume(t)
		assert.Equal(t, userReportWait, f.pause(t), "nothing is due")
	}
	_, _ = q.add(userReport{user: 1, issuerID: 7, token: "healthy again", issuedAt: 2, expires: far})
	f.resume(t)
	f.answers(t, "healthy again", nil)
	f.clock.Store(60)
	f.resume(t)
	f.answers(t, "broken", away)
	f.clock.Store(3600)
	f.resume(t)
	f.idle(t)
}

// A control plane with too many reports gets the next one after a second,
// and another token than the one it did not take.
func TestReportToken_TooManyReports(t *testing.T) {
	f := newReportsFixture(t)
	q := &f.a.userSyncs.reports
	far := time.Unix(f.now, 0).Add(time.Hour)
	_, _ = q.add(userReport{user: 1, issuerID: 7, token: "one", issuedAt: 1, expires: far})
	_, _ = q.add(userReport{user: 2, issuerID: 7, token: "two", issuedAt: 1, expires: far})
	go f.a.sendReports()
	assert.Equal(t, userReportWait, f.answers(t, "one", status.Error(codes.ResourceExhausted, "too many reports")))
	f.resume(t)
	f.answers(t, "two", nil)
	f.resume(t)
	f.answers(t, "one", nil)
	f.resume(t)
	f.idle(t)
}

// A report that is queued goes out also when the user's groups have changed
// meanwhile: that is what it is for.
func TestReportToken_AfterTheGroupsChanged(t *testing.T) {
	f := newReportsFixture(t)
	require.NoError(t, f.auth(f.token(100, "eng")))
	f.answers(t, f.token(100, "eng"), status.Error(codes.Unavailable, "restarting"))
	f.hold(t, linkWithGroups(f.now-200, groupEng, groupOps))
	f.clock.Store(60)
	f.resume(t)
	f.answers(t, f.token(100, "eng"), nil)
	f.resume(t)
	f.idle(t)
}

// While the control plane fails, the report is kept and sent once a minute,
// until the token expires or is an hour old. Neither the token nor a part of
// it is logged.
func TestReportToken_ControlPlaneAway(t *testing.T) {
	var logs lockedBuffer
	old := log.Logger
	log.Logger = zerolog.New(&logs).Level(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = old })
	f := newReportsFixture(t)
	away := status.Error(codes.Unavailable, "no connection")

	token := f.token(100, "eng") + "|" + strconv.FormatInt(f.now+600, 10)
	require.NoError(t, f.auth(token))
	for minute := int64(1); minute <= 7; minute++ {
		f.answers(t, token, away)
		require.NoError(t, f.auth(token), "requests are served")
		f.resume(t)
		assert.Equal(t, userReportWait, f.pause(t))
		f.clock.Store(60 * minute)
		f.resume(t)
	}
	f.answers(t, token, away)
	f.clock.Store(600)
	require.NoError(t, f.auth(f.token(90, "eng")+"|"+strconv.FormatInt(f.now+500, 10)))
	assert.Equal(t, token, f.a.userSyncs.reports.order.Front().Value.(userReport).token, "an expired one is not queued")
	f.resume(t)
	f.idle(t) // expired
	assert.Eventually(t, func() bool { return logs.count(`"reports":1`) == 1 }, 10*time.Second, time.Millisecond)
	require.NoError(t, f.auth(token))
	f.idle(t) // and not queued again

	f.clock.Store(0)
	long := f.token(50, "eng")
	require.NoError(t, f.auth(long))
	f.answers(t, long, away)
	f.clock.Store(3600)
	f.resume(t)
	f.droppedUnsent(t) // too old
	require.NoError(t, f.auth(long))
	f.answers(t, long, nil) // still in use: reported again
	f.resume(t)
	f.idle(t)

	assert.NotZero(t, logs.count("could not be reported"))
	assert.Equal(t, 1, logs.count(`{"level":"warn","issuer_id":`), "each further failure at debug")
	assert.Zero(t, logs.count("alice|cli"))
}

// A token that the control plane refuses is not sent again.
func TestReportToken_Refused(t *testing.T) {
	f := newReportsFixture(t)
	var n atomic.Int32
	f.hub.report = func(string) (*pb.SyncTokenUserResponse, error) {
		n.Add(1)
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_REFUSED}, nil
	}
	f.a.userSyncs.reports.wait = func(time.Duration) {}
	for range 2 {
		require.NoError(t, f.auth(f.token(100, "eng")))
		f.idle(t)
	}
	assert.EqualValues(t, 1, n.Load())
}

// The queue has one token per user, the newest: also when an older one comes
// later, or failed and is put back.
func TestReportToken_OnePerUser(t *testing.T) {
	q := &userReports{}
	far := time.Now().Add(time.Hour)
	r := func(iat int64) userReport {
		return userReport{user: 1, token: strings.Repeat("x", int(iat)), issuedAt: iat, expires: far}
	}
	for _, iat := range []int64{5, 7, 6, 7, 5} {
		ok, _ := q.add(r(iat))
		assert.True(t, ok)
	}
	sent, _, ok, _ := q.next(time.Now())
	require.True(t, ok)
	assert.Equal(t, r(7), sent)
	assert.Empty(t, q.byUser)
	_, _ = q.add(r(9)) // while 7 is being sent
	_, _ = q.add(sent)
	assert.Equal(t, 9, q.bytes)
	next, _, ok, _ := q.next(time.Now())
	require.True(t, ok)
	assert.Equal(t, r(9), next)
	_, _, ok, _ = q.next(time.Now())
	assert.False(t, ok)
	assert.Zero(t, q.bytes)
}

// The queue holds a bounded number of users and bytes. A request whose token
// finds no room is served, and the user's next one tries again.
func TestReportToken_QueueFull(t *testing.T) {
	f := newReportsFixture(t)
	require.NoError(t, f.auth(f.token(200, "eng")))
	f.report(t, f.token(200, "eng")) // the sender is busy
	q := &f.a.userSyncs.reports
	far := time.Now().Add(time.Hour)
	for i := range userReportsMax {
		ok, _ := q.add(userReport{user: uint(1000 + i), token: "x", issuedAt: 1, expires: far})
		require.True(t, ok)
	}
	require.NoError(t, f.auth(f.token(100, "eng")))
	assert.NotContains(t, q.byUser, uint(edgeUser))
	ok, _ := q.add(userReport{user: 1000, token: "newer", issuedAt: 2, expires: far})
	assert.True(t, ok, "a user in the queue keeps the place")
	assert.Equal(t, "newer", q.order.Front().Value.(userReport).token)
	_, _, _, _ = q.next(time.Now())
	// The control plane has heard of a newer one meanwhile.
	f.hold(t, linkWithGroups(f.now-50, groupEng))
	require.NoError(t, f.auth(f.token(100, "eng")))
	assert.NotContains(t, q.byUser, uint(edgeUser))
	f.hold(t, linkWithGroups(f.now-300, groupEng))
	require.NoError(t, f.auth(f.token(100, "eng")))
	assert.Contains(t, q.byUser, uint(edgeUser))

	link := UserLink{UserID: edgeUser + 1, Groups: &UserGroups{IssuerID: 7, GroupIDs: []uint32{groupEng}, IssuedAt: f.now - 300}}
	for _, size := range []int{userReportTokenMax + 1, userReportTokenMax} {
		_, _, _, _ = q.next(time.Now()) // makes room
		f.a.userSyncs.see(link.UserID, link.Groups, f.now-100, f.a.now())
		f.a.reportToken(link.UserID, tokenauth.TokenGroups{IssuedAt: f.now - 100}, 7, "Bearer "+strings.Repeat("x", size))
		_, queued := q.byUser[link.UserID]
		assert.Equal(t, size == userReportTokenMax, queued, "the control plane reads no longer one")
	}

	q = &userReports{}
	token := strings.Repeat("x", userReportTokenMax)
	n := 0
	for ok := true; ok; n++ {
		ok, _ = q.add(userReport{user: uint(n + 1), token: token, issuedAt: 1, expires: far})
	}
	assert.Equal(t, userReportBytesMax/userReportTokenMax, n-1)
	assert.Equal(t, userReportBytesMax, q.bytes)
	assert.Equal(t, 1, q.takeDropped())
	ok, _ = q.add(userReport{user: 1, token: token[1:], issuedAt: 2, expires: far})
	assert.True(t, ok)
	for range n - 1 {
		_, _, ok, _ = q.next(time.Now())
		assert.True(t, ok)
	}
	_, _, ok, _ = q.next(time.Now())
	assert.False(t, ok)
	assert.Zero(t, q.bytes)

	// Let the first sender end.
	f.a.userSyncs.reports.mu.Lock()
	f.a.userSyncs.reports.order.Init()
	f.a.userSyncs.reports.byUser, f.a.userSyncs.reports.bytes = nil, 0
	f.a.userSyncs.reports.mu.Unlock()
	f.answer(t, nil)
	f.pause(t)
	f.resume(t)
	f.idle(t)
}

// A token of other groups that was answered 503 is reported, as its client may
// not come back with it: it may be the one that takes a group away.
func TestReportToken_AnsweredUnavailable(t *testing.T) {
	f := newReportsFixture(t)
	f.hold(t, linkWithGroups(f.now-300, groupEng, groupOps))
	away := status.Error(codes.Unavailable, "no connection")
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) { return nil, away }
	require.ErrorIs(t, f.auth("alice|cli|0|eng"), ErrTokenUserUnavailable)
	f.idle(t) // one without an iat is refused at the control plane

	require.NoError(t, f.auth(f.token(200, "eng,ops")))
	f.answers(t, f.token(200, "eng,ops"), away)
	soon := f.token(100, "eng") + "|" + strconv.FormatInt(f.now+60, 10)
	for range 2 {
		require.ErrorIs(t, f.auth(soon), ErrTokenUserUnavailable)
	}
	require.NoError(t, f.auth(f.token(200, "eng,ops")), "served, and older than the one that waits")
	assert.Equal(t, soon, f.a.userSyncs.reports.order.Front().Value.(userReport).token)
	f.clock.Store(60)
	f.resume(t)
	f.droppedUnsent(t) // expired before the control plane was back

	// The older one, whose place it took, is reported after all.
	require.NoError(t, f.auth(f.token(200, "eng,ops")))
	f.answers(t, f.token(200, "eng,ops"), away)
	require.ErrorIs(t, f.auth(f.token(100, "eng")), ErrTokenUserUnavailable)
	f.clock.Store(120)
	f.resume(t)
	f.answers(t, f.token(100, "eng"), nil)
	f.resume(t)
	f.idle(t)

	// Likewise when the edge had not served the user since it started.
	f.a.userSyncs.seen = nil
	soon = f.token(100, "eng") + "|" + strconv.FormatInt(f.now+180, 10)
	require.ErrorIs(t, f.auth(soon), ErrTokenUserUnavailable)
	f.answers(t, soon, away)
	require.NoError(t, f.auth(f.token(200, "eng,ops")))
	f.clock.Store(180)
	f.resume(t)
	f.droppedUnsent(t)
	require.NoError(t, f.auth(f.token(200, "eng,ops")))
	f.answers(t, f.token(200, "eng,ops"), nil)
	f.resume(t)
	f.idle(t)

	// A refusal is an answer: nothing is reported.
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_REFUSED}, nil
	}
	require.Error(t, f.auth(f.token(50, "eng")))
	f.idle(t)
}

// The request that brought the token has ended before the control plane failed.
func TestReportToken_ClientGone(t *testing.T) {
	f := newReportsFixture(t)
	asked, fail := make(chan struct{}), make(chan struct{})
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		close(asked)
		<-fail
		return nil, status.Error(codes.Unavailable, "restarting")
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-asked; cancel() }()
	_, err := f.a.AuthenticateRequest(ctx, "Bearer "+f.token(100, "ops"), EndpointTokenAuthSetting{}, "")
	require.ErrorIs(t, err, ErrTokenUserUnavailable)
	close(fail)
	f.answers(t, f.token(100, "ops"), nil)
	f.resume(t)
	f.idle(t)
}

// reportHub fails the requests that wait, and holds each report until taken.
type reportHub struct{ reports chan *pb.SyncTokenUserRequest }

func (h reportHub) SyncTokenUser(_ context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error) {
	if !req.Report {
		return nil, status.Error(codes.Unavailable, "no connection")
	}
	h.reports <- req
	return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}, nil
}

// With a workload's certificate beside it, a token is reported for its own
// user and issuer: the workload is the request's actor, and an agent of its
// own. So is one that was answered 503.
func TestReportToken_WithACertificate(t *testing.T) {
	const bot, agent = "spiffe://example.org/bot", 5
	f := newGroupsFixture(t)
	tokenauth.Register(func() tokenauth.Validator { return certGroupsValidator{} })
	f.a = NewTokenAuthenticator(f.a.db, tokenFakeDecrypt, f.store)
	hub := reportHub{reports: make(chan *pb.SyncTokenUserRequest)}
	f.a.SetTokenUserSyncer(hub)
	q := &f.a.userSyncs.reports
	q.wait = func(time.Duration) {}
	t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
	installAgentApps([]*pb.AgentAppConfig{{AppId: agent, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
		{Kind: models.AppBindingSPIFFE, Value: bot},
	}}}, time.Time{}, time.Time{})
	holdSPIFFE(t, f.store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: agent})
	f.hold(t, linkWithGroups(100, groupEng))
	auth := func(token string) error {
		_, err := f.a.AuthenticateCertificateAndToken(context.Background(), certFor(t, bot), "Bearer "+token, EndpointTokenAuthSetting{})
		return err
	}
	check := func(want string) {
		t.Helper()
		req := within(t, hub.reports, "the report of "+want)
		assert.Equal(t, want, req.Token)
		assert.EqualValues(t, 7, req.IssuerId, "the token's issuer")
	}

	require.NoError(t, auth("alice|web|200|eng"))
	f.a.userSyncs.seenMu.RLock()
	assert.EqualValues(t, 200, f.a.userSyncs.seen[edgeUser].reported)
	assert.Len(t, f.a.userSyncs.seen, 1)
	f.a.userSyncs.seenMu.RUnlock()
	require.Eventually(t, func() bool { // the first is being sent
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.byUser) == 0
	}, 10*time.Second, time.Millisecond)
	require.ErrorIs(t, auth("alice|web|300|ops"), ErrTokenUserUnavailable)
	q.mu.Lock()
	assert.Len(t, q.byUser, 1)
	assert.Contains(t, q.byUser, uint(edgeUser))
	q.mu.Unlock()
	check("alice|web|200|eng")
	check("alice|web|300|ops")
}
