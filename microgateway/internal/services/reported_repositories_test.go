package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// repositoryHub answers each question when the test lets it.
type repositoryHub struct {
	asked  chan *pb.VCSReportsRequest
	answer chan func(*pb.VCSReportsRequest) (*pb.VCSReportsResponse, error)
	ready  []func()
}

func (h *repositoryHub) AddStreamReadyHook(fn func()) { h.ready = append(h.ready, fn) }

func (h *repositoryHub) LookupVCSReports(_ context.Context, req *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) {
	h.asked <- req
	return (<-h.answer)(req)
}

type reportedWorld struct {
	t   *testing.T
	hub *repositoryHub
	s   *ReportedRepositories
	mu  sync.Mutex
	at  time.Time
	got map[models.SessionKey][]string
}

func newReportedWorld(t *testing.T) *reportedWorld {
	w := &reportedWorld{t: t, at: time.Now(), got: map[models.SessionKey][]string{},
		hub: &repositoryHub{asked: make(chan *pb.VCSReportsRequest, 1), answer: make(chan func(*pb.VCSReportsRequest) (*pb.VCSReportsResponse, error))}}
	w.s = NewReportedRepositories(w.hub)
	w.s.every = 0
	w.s.now = func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.at }
	return w
}

func (w *reportedWorld) pass(d time.Duration) { w.mu.Lock(); w.at = w.at.Add(d); w.mu.Unlock() }

// find is a call of a session. It returns what was known at once.
func (w *reportedWorld) find(k models.SessionKey) []string {
	w.t.Helper()
	w.mu.Lock()
	before := len(w.got[k])
	w.mu.Unlock()
	w.s.Find(k, func(ref vcsref.Reference) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.got[k] = append(w.got[k], ref.Repository+" "+ref.Revision)
	})
	return w.seen(k)[before:]
}

func (w *reportedWorld) seen(k models.SessionKey) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string{}, w.got[k]...)
}

// question is the next one the hub gets.
func (w *reportedWorld) question() []models.SessionKey {
	w.t.Helper()
	select {
	case req := <-w.hub.asked:
		var out []models.SessionKey
		for _, s := range req.Sessions {
			out = append(out, reportedKey(uint(s.AppId), uint(s.UserId), s.SessionId))
		}
		return out
	case <-time.After(10 * time.Second):
		require.Fail(w.t, "the hub was not asked")
		return nil
	}
}

func (w *reportedWorld) reply(resp *pb.VCSReportsResponse, err error) {
	w.hub.answer <- func(*pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) { return resp, err }
}

// idle waits until no question is running and nothing is queued.
func (w *reportedWorld) idle() {
	w.t.Helper()
	require.Eventually(w.t, func() bool { w.s.mu.Lock(); defer w.s.mu.Unlock(); return !w.s.asking }, 10*time.Second, time.Millisecond)
	assert.Empty(w.t, w.hub.asked, "asked once more")
	assert.Empty(w.t, w.s.waiting)
	assert.Empty(w.t, w.s.queue)
	assert.Empty(w.t, w.s.perUser)
}

func reportedKey(app, user uint, session string) models.SessionKey {
	return models.SessionKey{AppID: app, UserID: user, SessionID: session}
}

func reported(reports ...*pb.VCSReport) *pb.VCSReportsResponse {
	return &pb.VCSReportsResponse{Reports: reports}
}

func shopReport(at uint32, revision string) *pb.VCSReport {
	return &pb.VCSReport{Session: at, Type: "git", Repository: "https://github.com/acme/shop", Revision: revision}
}

func TestReportedRepositories_AnswersAndHowLongTheyCount(t *testing.T) {
	w := newReportedWorld(t)
	mine, other := reportedKey(1, 2, "s"), reportedKey(1, 3, "s")

	// Calls do not wait, and all calls of a session share one question.
	assert.Empty(t, w.find(mine))
	assert.Equal(t, []models.SessionKey{mine}, w.question())
	assert.Empty(t, w.find(mine))
	assert.Empty(t, w.find(other))
	w.pass(5 * time.Second) // the hub takes its time
	w.reply(reported(shopReport(0, "a1")), nil)
	assert.Equal(t, []models.SessionKey{other}, w.question(), "another user's session of the same name is its own question")
	w.reply(reported(), nil)
	w.idle()
	assert.Equal(t, []string{"https://github.com/acme/shop a1", "https://github.com/acme/shop a1"}, w.seen(mine))
	assert.Empty(t, w.seen(other))

	// A repository counts for 60 seconds from the question, however often it is used.
	w.pass(54 * time.Second)
	assert.Equal(t, []string{"https://github.com/acme/shop a1"}, w.find(mine))
	w.pass(time.Second)
	assert.Empty(t, w.find(mine))
	assert.Equal(t, []models.SessionKey{mine}, w.question())
	w.reply(reported(shopReport(0, "b2")), nil)
	w.idle()
	assert.Equal(t, []string{"https://github.com/acme/shop b2"}, w.find(mine))

	// It was erased.
	w.pass(reportedFor)
	assert.Empty(t, w.find(mine))
	w.question()
	w.reply(reported(), nil)
	w.idle()
	assert.Empty(t, w.find(mine))

	// None counts for 30 seconds: a late report is found then.
	w.pass(notReportedFor - time.Second)
	assert.Empty(t, w.find(mine))
	w.idle()
	w.pass(time.Second)
	assert.Empty(t, w.find(mine))
	w.question()
	w.reply(reported(shopReport(0, "c3")), nil)
	w.idle()
	assert.Equal(t, []string{"https://github.com/acme/shop c3"}, w.find(mine))
}

func TestReportedRepositories_OnlyWhatWasAskedFor(t *testing.T) {
	w := newReportedWorld(t)
	k := reportedKey(1, 2, "s")
	for name, r := range map[string]*pb.VCSReport{
		"another place": shopReport(1, ""), "far away": shopReport(1<<31, ""), "no repository": {Type: "git", Revision: "a1"},
		"not an address": {Type: "git", Repository: "/home/dev/shop"}, "nil": nil,
	} {
		assert.Empty(t, w.find(k), name)
		w.question()
		w.reply(reported(r), nil)
		w.idle()
		assert.Empty(t, w.seen(k), name)
		w.pass(notReportedFor)
	}
	w.find(k)
	w.question()
	w.reply(reported(&pb.VCSReport{Type: "git", Repository: "https://dev:not-a-real-password@github.com/acme/shop"}), nil)
	w.idle()
	for _, got := range w.seen(k) {
		assert.Equal(t, "https://github.com/acme/shop ", got, "without the password")
	}
}

func TestReportedRepositories_NoAnswer(t *testing.T) {
	w := newReportedWorld(t)
	a, b := reportedKey(1, 2, "a"), reportedKey(1, 2, "b")

	// The hub cannot be reached: nothing is taken for "none", and what is known ends.
	w.find(a)
	w.question()
	w.reply(reported(shopReport(0, "a1")), nil)
	w.idle()
	w.find(b)
	w.question()
	w.find(reportedKey(1, 2, "c")) // waits
	w.reply(nil, errors.New("not connected"))
	w.idle()
	assert.Len(t, w.find(a), 1)
	w.pass(reportedPauseOnFail - time.Second)
	assert.Empty(t, w.find(b))
	w.idle()
	w.pass(time.Second)
	w.find(b)
	assert.Equal(t, []models.SessionKey{b}, w.question(), "asked again after the pause")
	w.reply(nil, errors.New("not connected"))
	w.idle()
	w.pass(reportedFor)
	assert.Empty(t, w.find(a), "it does not count longer without a hub")
	w.question()

	// A question that is refused does not stop the next one.
	w.find(b)
	w.reply(nil, status.Error(codes.InvalidArgument, "no"))
	assert.Equal(t, []models.SessionKey{b}, w.question())
	w.reply(reported(), nil)
	w.idle()

	// An older hub is not asked again until there is a new stream.
	w.find(a)
	w.question()
	w.reply(nil, status.Error(codes.Unimplemented, "unknown method"))
	w.idle()
	w.pass(24 * time.Hour)
	assert.Empty(t, w.find(a))
	w.idle()
	for _, ready := range w.hub.ready {
		ready()
	}
	w.find(a)
	w.question()
	w.reply(reported(), nil)
	w.idle()
}

func TestReportedRepositories_Limits(t *testing.T) {
	w := newReportedWorld(t)
	w.find(reportedKey(1, 1, "first"))
	w.question()

	// While it runs, one user has up to 20 waiting, and all users up to 1,000.
	for i := range 2 * maxReportedPerUser {
		w.find(reportedKey(1, 2, fmt.Sprint(i)))
	}
	assert.Len(t, w.s.queue, maxReportedPerUser)
	for user := uint(3); user < 100; user++ {
		for i := range maxReportedPerUser {
			w.find(reportedKey(1, user, fmt.Sprint(i)))
		}
	}
	assert.Len(t, w.s.queue, maxReportedWaiting)
	w.reply(reported(), nil)
	for asked := 0; asked < maxReportedWaiting; {
		n := len(w.question())
		assert.LessOrEqual(t, n, reportedBatch)
		asked += n
		w.reply(reported(), nil)
	}
	w.idle()

	// Sessions without a repository do not push out those with one.
	w.find(reportedKey(1, 1, "known"))
	w.question()
	w.reply(reported(shopReport(0, "a1")), nil)
	w.idle()
	for i := range maxReportedKept + 1 {
		w.s.none.Add(fmt.Sprint(i), w.s.now())
	}
	assert.Len(t, w.find(reportedKey(1, 1, "known")), 1)
}

// Two questions are never closer than reportedEvery.
func TestReportedRepositories_Pace(t *testing.T) {
	w := newReportedWorld(t)
	w.s.every = 100 * time.Millisecond
	w.find(reportedKey(1, 1, "a"))
	w.question()
	start := time.Now()
	w.reply(reported(), nil)
	w.find(reportedKey(1, 1, "b"))
	w.question()
	assert.GreaterOrEqual(t, time.Since(start), w.s.every)
	w.reply(reported(), nil)
	w.idle()
}
