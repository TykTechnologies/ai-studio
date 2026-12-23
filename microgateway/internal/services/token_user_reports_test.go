package services

import (
	"bytes"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// answers takes the next report, answers err and returns the sender's pause,
// which lasts until goOn.
func (f *reportsFixture) answers(t *testing.T, want string, err error) time.Duration {
	t.Helper()
	assert.Equal(t, want, <-f.sent)
	f.results <- err
	return <-f.waits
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

// znqr.453: the edge reports the newest token of a user that it served
// without a question, once, and no other.
func TestReportToken(t *testing.T) {
	f := newReportsFixture(t)
	for _, token := range []string{f.token(300, "eng"), f.token(400, "eng"), f.token(350, "ops"), f.token(-60, "eng"), f.token(0, "act:helper"), "alice|cli|0|eng"} {
		require.NoError(t, f.auth(token))
	}
	f.idle(t)
	f.a.userSyncs.seen = nil // of the token from the future

	require.NoError(t, f.auth(f.token(200, "eng")))
	assert.Equal(t, f.token(200, "eng"), <-f.sent)
	// The control plane does not answer: requests are served all the same.
	for _, age := range []int64{200, 100, 150, 50, 100} {
		require.NoError(t, f.auth(f.token(age, "eng")))
	}
	f.results <- nil
	assert.Equal(t, userReportInterval, <-f.waits)
	f.goOn <- struct{}{}
	f.answers(t, f.token(50, "eng"), nil) // the newest of those that waited
	require.NoError(t, f.auth(f.token(50, "eng")))
	require.NoError(t, f.auth(f.token(200, "eng")))
	f.goOn <- struct{}{}
	f.idle(t)
	assert.Zero(t, f.hub.asked())

	// A list with the groups the user had does not start it again.
	f.hold(t, linkWithGroups(f.now-300, groupEng))
	require.NoError(t, f.auth(f.token(50, "eng")))
	f.idle(t)
}

// A report that is queued goes out also when the user's groups have changed
// meanwhile: that is what it is for.
func TestReportToken_AfterTheGroupsChanged(t *testing.T) {
	f := newReportsFixture(t)
	require.NoError(t, f.auth(f.token(100, "eng")))
	f.answers(t, f.token(100, "eng"), status.Error(codes.Unavailable, "restarting"))
	f.hold(t, linkWithGroups(f.now-200, groupEng, groupOps))
	f.goOn <- struct{}{}
	f.answers(t, f.token(100, "eng"), nil)
	f.goOn <- struct{}{}
	f.idle(t)
}

// While the control plane fails, the report is kept, with longer and longer
// pauses, until the token expires or is an hour old. Neither the token nor a
// part of it is logged.
func TestReportToken_ControlPlaneAway(t *testing.T) {
	var logs bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(zerolog.SyncWriter(&logs)).Level(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = old })
	f := newReportsFixture(t)
	away := status.Error(codes.Unavailable, "no connection")

	token := f.token(100, "eng") + "|" + strconv.FormatInt(f.now+600, 10)
	require.NoError(t, f.auth(token))
	var pauses []time.Duration
	for range 7 {
		pauses = append(pauses, f.answers(t, token, away))
		require.NoError(t, f.auth(token), "requests are served")
		f.goOn <- struct{}{}
	}
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}, pauses)
	f.answers(t, token, away)
	f.clock.Store(600)
	f.goOn <- struct{}{}
	f.idle(t) // expired
	require.NoError(t, f.auth(token))
	f.idle(t) // and not queued again

	f.clock.Store(0)
	long := f.token(50, "eng")
	require.NoError(t, f.auth(long))
	assert.Equal(t, time.Second, f.answers(t, long, away), "a new sender starts over")
	f.clock.Store(3600)
	f.goOn <- struct{}{}
	f.idle(t) // too old
	require.NoError(t, f.auth(long))
	f.answers(t, long, nil) // still in use: reported again
	f.goOn <- struct{}{}
	f.idle(t)

	assert.Contains(t, logs.String(), "could not be reported")
	assert.NotContains(t, logs.String(), "alice|cli")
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
	sent, ok := q.next()
	require.True(t, ok)
	assert.Equal(t, r(7), sent)
	assert.Empty(t, q.byUser)
	_, _ = q.add(r(9)) // while 7 is being sent
	_, _ = q.add(sent)
	assert.Equal(t, 9, q.bytes)
	next, ok := q.next()
	require.True(t, ok)
	assert.Equal(t, r(9), next)
	_, ok = q.next()
	assert.False(t, ok)
	assert.Zero(t, q.bytes)
}

// The queue holds a bounded number of users and bytes. A request whose token
// finds no room is served, and the user's next one tries again.
func TestReportToken_QueueFull(t *testing.T) {
	f := newReportsFixture(t)
	require.NoError(t, f.auth(f.token(200, "eng")))
	require.Equal(t, f.token(200, "eng"), <-f.sent) // the sender is busy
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
	_, _ = q.next()
	require.NoError(t, f.auth(f.token(100, "eng")))
	assert.Contains(t, q.byUser, uint(edgeUser))

	q = &userReports{}
	token := strings.Repeat("x", userReportTokenMax)
	n := 0
	for ok := true; ok; n++ {
		ok, _ = q.add(userReport{user: uint(n + 1), token: token, issuedAt: 1, expires: far})
	}
	assert.Equal(t, userReportBytesMax/userReportTokenMax, n-1)
	assert.Equal(t, userReportBytesMax, q.bytes)
	assert.Equal(t, 1, q.takeRefused())
	ok, _ = q.add(userReport{user: 1, token: token[1:], issuedAt: 2, expires: far})
	assert.True(t, ok)
	for range n - 1 {
		_, ok = q.next()
		assert.True(t, ok)
	}
	_, ok = q.next()
	assert.False(t, ok)
	assert.Zero(t, q.bytes)

	// Let the first sender end.
	f.a.userSyncs.reports.mu.Lock()
	f.a.userSyncs.reports.order.Init()
	f.a.userSyncs.reports.byUser, f.a.userSyncs.reports.bytes = nil, 0
	f.a.userSyncs.reports.mu.Unlock()
	f.results <- nil
	<-f.waits
	f.goOn <- struct{}{}
	f.idle(t)
}
