package services

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/lrucache"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// VCSReportSource has the control plane say on which repository sessions work
// (*grpc.SimpleEdgeClient).
type VCSReportSource interface {
	LookupVCSReports(ctx context.Context, req *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error)
	// AddStreamReadyHook has fn called for each new stream to a control plane,
	// which can be a newer one.
	AddStreamReadyHook(fn func())
}

const (
	// An answer is used for this long from when the question was sent, whether or
	// not the control plane can still be reached. After that it is asked again, so
	// a report that came, changed or was erased since counts.
	reportedFor    = 60 * time.Second
	notReportedFor = 30 * time.Second
	// maxReportedKept bounds the sessions with a repository that are kept, and
	// separately those without one. Clients name the sessions.
	maxReportedKept = 10_000

	reportedBatch       = 100 // sessions in one question; the control plane takes no more
	maxReportedWaiting  = 1_000
	maxReportedPerUser  = 20 // waiting, so that one user does not take the places of the others
	reportedEvery       = 250 * time.Millisecond
	reportedTimeout     = 2 * time.Second
	reportedPauseOnFail = 30 * time.Second
)

// ReportedRepositories knows on which repository the sessions of signed-in users
// work, if tyk-ai reported it to the control plane (TAS-114). It is for the spans of
// calls that do not say it themselves. It asks in the background, for the sessions
// this edge serves, and keeps the answers in memory for a short time.
//
// The answers belong on spans only. In the usage records, the control plane puts
// what is right when it stores them.
type ReportedRepositories struct {
	source VCSReportSource
	now    func() time.Time
	every  time.Duration // between two questions

	mu      sync.Mutex
	known   *lrucache.Cache[reportedRepository]
	none    *lrucache.Cache[time.Time] // until when
	waiting map[models.SessionKey][]func(vcsref.Reference)
	queue   []models.SessionKey // of waiting, those not asked for yet
	perUser map[uint]int        // of queue
	asking  bool                // ask runs
	pause   time.Time           // no question before
	off     bool                // the control plane does not answer such questions
}

type reportedRepository struct {
	ref   vcsref.Reference
	until time.Time
}

// NewReportedRepositories returns one that asks source.
func NewReportedRepositories(source VCSReportSource) *ReportedRepositories {
	s := &ReportedRepositories{
		source: source, now: time.Now, every: reportedEvery,
		known:   lrucache.New[reportedRepository](maxReportedKept),
		none:    lrucache.New[time.Time](maxReportedKept),
		waiting: map[models.SessionKey][]func(vcsref.Reference){},
		perUser: map[uint]int{},
	}
	source.AddStreamReadyHook(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.off, s.pause = false, time.Time{}
	})
	return s
}

// Find calls use with the repository reported for session: now if it is known,
// later from another goroutine if the control plane names it, and never if there is
// none or it cannot be found out. It does not wait.
func (s *ReportedRepositories) Find(session models.SessionKey, use func(vcsref.Reference)) {
	if ref, ok := s.find(session, use); ok {
		use(ref)
	}
}

func (s *ReportedRepositories) find(session models.SessionKey, use func(vcsref.Reference)) (ref vcsref.Reference, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, id := s.now(), reportedID(session)
	if r, ok := s.known.Get(id); ok && now.Before(r.until) {
		return r.ref, true
	}
	if until, ok := s.none.Get(id); ok && now.Before(until) {
		return ref, false
	}
	if uses, ok := s.waiting[session]; ok {
		s.waiting[session] = append(uses, use)
		return ref, false
	}
	if s.off || now.Before(s.pause) || len(s.queue) >= maxReportedWaiting || s.perUser[session.UserID] >= maxReportedPerUser {
		return ref, false // the session's next call tries again
	}
	s.waiting[session] = []func(vcsref.Reference){use}
	s.queue = append(s.queue, session)
	s.perUser[session.UserID]++
	if !s.asking {
		s.asking = true
		go s.ask()
	}
	return ref, false
}

func reportedID(s models.SessionKey) string {
	return fmt.Sprintf("%d/%d/%s", s.AppID, s.UserID, s.SessionID)
}

// ask asks for what is queued, one question at a time, until nothing is.
func (s *ReportedRepositories) ask() {
	for {
		sessions := s.next()
		if len(sessions) == 0 {
			return
		}
		sent := s.now()
		req := &pb.VCSReportsRequest{}
		for _, k := range sessions {
			req.Sessions = append(req.Sessions, &pb.VCSReportSession{AppId: uint32(k.AppID), UserId: uint32(k.UserID), SessionId: k.SessionID})
		}
		ctx, cancel := context.WithTimeout(context.Background(), reportedTimeout)
		resp, err := s.source.LookupVCSReports(ctx, req)
		cancel()
		if err != nil {
			s.failed(sessions, err)
		} else {
			s.answered(sessions, resp, sent)
		}
		time.Sleep(s.every)
	}
}

// next takes the next sessions to ask for from the queue. With none, ask ends.
func (s *ReportedRepositories) next() []models.SessionKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(len(s.queue), reportedBatch)
	sessions := append([]models.SessionKey(nil), s.queue[:n]...)
	s.queue = append([]models.SessionKey(nil), s.queue[n:]...)
	for _, k := range sessions {
		if s.perUser[k.UserID]--; s.perUser[k.UserID] <= 0 {
			delete(s.perUser, k.UserID)
		}
	}
	s.asking = n > 0
	return sessions
}

func (s *ReportedRepositories) answered(sessions []models.SessionKey, resp *pb.VCSReportsResponse, sent time.Time) {
	refs := map[models.SessionKey]vcsref.Reference{}
	for _, r := range resp.GetReports() {
		if int(r.GetSession()) >= len(sessions) {
			continue
		}
		if ref, invalid := vcsref.Clean(r.GetType(), r.GetRepository(), r.GetRevision()); len(invalid) == 0 && ref.Repository != "" {
			refs[sessions[r.GetSession()]] = ref
		}
	}
	uses := map[models.SessionKey][]func(vcsref.Reference){}
	s.mu.Lock()
	for _, k := range sessions {
		id := reportedID(k)
		if ref, ok := refs[k]; ok {
			s.known.Add(id, reportedRepository{ref, sent.Add(reportedFor)})
			s.none.Remove(id)
			uses[k] = s.waiting[k]
		} else {
			s.known.Remove(id)
			s.none.Add(id, sent.Add(notReportedFor))
		}
		delete(s.waiting, k)
	}
	s.mu.Unlock()
	for k, of := range uses {
		for _, use := range of {
			use(refs[k])
		}
	}
}

// failed gives up on everything that waits. It is asked for again with a later call
// of its session.
func (s *ReportedRepositories) failed(sessions []models.SessionKey, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch status.Code(err) {
	case codes.InvalidArgument: // what is asked for next can be right
		for _, k := range sessions {
			delete(s.waiting, k)
		}
		log.Warn().Err(err).Msg("Repositories for spans: the control plane refused the question")
		return
	case codes.Unimplemented:
		s.off = true
		log.Info().Msg("Repositories for spans: the control plane does not tell reported ones. Spans have only those in a call's headers")
	default:
		s.pause = s.now().Add(reportedPauseOnFail)
		log.Warn().Err(err).Msg("Repositories for spans: the control plane could not be asked")
	}
	clear(s.waiting)
	clear(s.perUser)
	s.queue = nil
}
