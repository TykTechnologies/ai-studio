package grpc

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// SendIdentityDenial reports a request this gateway refused for an identity
// requirement to the control plane's audit trail (TAS-119). Like a user
// provision request it is written on the control stream itself, never on
// the event bus plugins see. Without a stream, or before the edge has
// registered on it (the control plane skips what comes earlier), it is an
// error, and the caller (identityaudit.Reporter) counts it in its next report. A report is sent
// once, so one that is recorded is recorded once, whichever control plane
// the edge moves to; one the stream may have lost is logged (denialReports).
func (c *SimpleEdgeClient) SendIdentityDenial(d identityaudit.Denial) error {
	// The stream first: connected is false from the end of one stream until
	// the edge has registered on the next, so this one is registered.
	stream := c.currentStream()
	if stream == nil || !c.connected.Load() {
		return errors.New("not connected to the control plane")
	}
	// The control plane refuses a report that is too large, so cut the texts
	// to what it keeps.
	if !services.BoundEdgeDenial(&d) {
		return errors.New("not a refusal the audit trail records")
	}
	payload, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return stream.denials.send(func() error {
		return stream.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
			Id:      uuid.NewString(),
			Topic:   eventbridge.IdentityDenialTopic,
			Origin:  c.config.HubSpoke.EdgeID,
			Dir:     int32(eventbridge.DirUp),
			Payload: payload,
		}}})
	})
}

// denialReports tells which of one stream's reports the control plane has. A
// send succeeds before the message has arrived, and there is no answer to a
// report; but the control plane reads the stream in order and answers each
// heartbeat, so an answer covers every report sent before that heartbeat.
// What is uncovered when the stream ends may be lost, and is logged: a report
// is not sent again, which could record it twice.
type denialReports struct {
	mu              sync.Mutex
	sent, confirmed int
	// unanswered holds the heartbeats without an answer yet, oldest first.
	unanswered []*sentHeartbeats
	ended      bool
}

// sentHeartbeats is a run of n heartbeats, each sent after the first reports
// reports at least.
type sentHeartbeats struct{ reports, n int }

// maxUnanswered bounds unanswered, should the control plane not answer.
const maxUnanswered = 32

// send runs f, which writes one report on the stream. The report is counted
// once f has returned, so a heartbeat never covers one still being sent. The
// lock is not held over f, which can block: the receive loop takes it.
func (r *denialReports) send(f func() error) error {
	if err := f(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		logUnconfirmed(1)
		return nil
	}
	r.sent++
	return nil
}

func logUnconfirmed(n int) {
	log.Warn().Int("reports", n).
		Msg("The control stream ended before the control plane confirmed these identity refusal reports; they may be missing from the audit trail")
}

// heartbeat runs f, which writes one heartbeat on the stream. It is counted
// before, as the answer can come before f returns, and taken back if f fails.
func (r *denialReports) heartbeat(f func() error) error {
	h := r.heartbeatSent()
	err := f()
	if err != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.drop(slices.Index(r.unanswered, h))
	}
	return err
}

// heartbeatSent adds a heartbeat to the last run if no report was sent since,
// or if there are too many runs: its answer then confirms fewer reports than
// it could, never more.
func (r *denialReports) heartbeatSent() *sentHeartbeats {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.unanswered); n > 0 {
		if last := r.unanswered[n-1]; last.reports == r.sent || n >= maxUnanswered {
			last.n++
			return last
		}
	}
	h := &sentHeartbeats{reports: r.sent, n: 1}
	r.unanswered = append(r.unanswered, h)
	return h
}

// drop takes one heartbeat off run i, if there is one. The caller holds mu.
func (r *denialReports) drop(i int) {
	if i < 0 {
		return
	}
	if r.unanswered[i].n--; r.unanswered[i].n == 0 {
		r.unanswered = slices.Delete(r.unanswered, i, i+1)
	}
}

func (r *denialReports) heartbeatAnswered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.unanswered) > 0 {
		r.confirmed = r.unanswered[0].reports
		r.drop(0)
	}
}

// streamEnded logs the reports that may not have arrived. It returns how
// many there were.
func (r *denialReports) streamEnded() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
	n := r.sent - r.confirmed
	if n > 0 {
		logUnconfirmed(n)
	}
	return n
}
