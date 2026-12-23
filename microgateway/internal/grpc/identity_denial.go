package grpc

import (
	"encoding/json"
	"errors"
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
	if !c.connected.Load() {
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
	return c.denialReports.send(func() error {
		return c.send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
			Id:      uuid.NewString(),
			Topic:   eventbridge.IdentityDenialTopic,
			Origin:  c.config.HubSpoke.EdgeID,
			Dir:     int32(eventbridge.DirUp),
			Payload: payload,
		}}})
	})
}

// denialReports tells which reports the control plane has. A send on a
// stream succeeds before the message has arrived, and there is no answer to
// a report; but the control plane reads the stream in order and answers
// each heartbeat, so an answer covers every report sent before that
// heartbeat. What is uncovered when the stream ends may be lost, and is
// logged: a report is not sent again, which could record it twice.
type denialReports struct {
	mu sync.Mutex
	// sent and confirmed count this stream's reports; heartbeats holds sent
	// as it was at each heartbeat not answered yet, oldest first.
	sent, confirmed int
	heartbeats      []int
	// stream numbers the streams.
	stream int
}

// send runs f, which writes one report on the stream. The report is counted
// once f has returned, so a heartbeat never covers one still being sent. The
// lock is not held over f, which can block: the receive loop takes it.
func (r *denialReports) send(f func() error) error {
	r.mu.Lock()
	stream := r.stream
	r.mu.Unlock()
	if err := f(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stream != stream {
		// Which of the two streams took it is not known.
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

func (r *denialReports) heartbeatSent() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heartbeats = append(r.heartbeats, r.sent)
}

// heartbeatNotSent takes back the last heartbeatSent: no answer will come.
func (r *denialReports) heartbeatNotSent() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.heartbeats); n > 0 {
		r.heartbeats = r.heartbeats[:n-1]
	}
}

func (r *denialReports) heartbeatAnswered() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.heartbeats) > 0 {
		r.confirmed, r.heartbeats = r.heartbeats[0], r.heartbeats[1:]
	}
}

// streamEnded logs the reports that may not have arrived, and starts over
// for the next stream. It returns how many there were.
func (r *denialReports) streamEnded() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.sent - r.confirmed
	r.sent, r.confirmed, r.heartbeats = 0, 0, nil
	r.stream++
	if n > 0 {
		logUnconfirmed(n)
	}
	return n
}
