package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/switches"
)

// How a stream ends when the gateway blocks it. Every format ends with its
// error event (errorEvent), which the vendor's SDK raises. Many coding agents
// do not take that as the end of an answer: they ask the model again, some
// without a limit, and each time is a paid call. So OpenAI Responses also gets
// the ending its clients do stop at. The block message is the only text added.

// blockText is a filter's block message as the client reads it.
func blockText(msg string) string { return "Response blocked by filter: " + msg }

// streamSoFar is what has come of a stream when the gateway blocks it.
type streamSoFar struct {
	// created is the data of an OpenAI Responses stream's created event, and
	// sequence the highest sequence number of its events.
	created  []byte
	sequence int64
	// answered: the upstream ended the answer, and not with a failure.
	answered bool
	// failure is what an upstream that ended the stream with a failure said of
	// it (failureEvent): an error event, a failed response, or both.
	failure []byte
	// ended: the client has the event that ends the answer, or the upstream's
	// failure.
	ended bool
}

// readSoFar reads an SSE stream's body, of which the client has the first
// sent bytes. It is nil for another wire. It is read once, at the block, so a
// stream that is not blocked costs nothing.
func (d streamDialect) readSoFar(contentType string, body []byte, sent int) *streamSoFar {
	f := newEventFramer(contentType)
	events := f.feed(body)
	if ev := f.flush(); ev != nil {
		events = append(events, *ev)
	}
	if f.wire != wireSSE {
		return nil
	}
	s := &streamSoFar{}
	at := 0
	for _, ev := range events {
		at += len(ev.raw)
		var e struct {
			Type           string          `json:"type"`
			SequenceNumber int64           `json:"sequence_number"`
			Error          json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(ev.data, &e) // an event that is not JSON has no type
		s.sequence = max(s.sequence, e.SequenceNumber)
		if s.created == nil && e.Type == "response.created" {
			s.created = ev.data
		}
		if d.ends(ev) {
			switch {
			case e.Type == "error" || e.Type == "response.failed" || len(e.Error) > 0 && string(e.Error) != "null":
				s.answered = false
				s.failure = append(s.failure, failureEvent(e.Type, ev)...)
			case string(bytes.TrimSpace(ev.data)) == "[DONE]":
				// The end of the stream, whichever way the answer ended.
			default:
				s.answered, s.failure = true, nil
			}
			s.ended = s.ended || at <= sent
		}
	}
	return s
}

// failureEvent builds an OpenAI Responses upstream's failure anew from the
// members clients read it by: an error event, with or without a type, or a
// failed response. Nothing else of the event is repeated, since no filter has
// read it. It is nil for any other event, also when it has an error member.
func failureEvent(typ string, ev streamEvent) []byte {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(ev.data, &m)
	const errorMembers = "type code message param"
	out := scalars(m, "type sequence_number")
	if e := object(m["error"]); e != nil {
		out["error"] = scalars(e, errorMembers)
	} else if v, ok := scalars(m, "error")["error"]; ok {
		out["error"] = v
	}
	head := "event: " + typ + "\n"
	switch typ {
	case "error":
		maps.Copy(out, scalars(m, errorMembers))
	case "response.failed":
		from := object(m["response"])
		resp := scalars(from, "id object created_at model status")
		resp["output"] = []any{}
		resp["error"] = scalars(object(from["error"]), errorMembers)
		out["response"] = resp
	case "":
		if head = ""; ev.name == "error" {
			head = "event: error\n"
		}
	default:
		return nil
	}
	b, _ := json.Marshal(out)
	return []byte(head + "data: " + string(b) + "\n\n")
}

// object is raw as an object, or nil.
func object(raw json.RawMessage) (m map[string]json.RawMessage) {
	_ = json.Unmarshal(raw, &m)
	return m
}

// scalars is the members of m named in keys that are no object or list.
func scalars(m map[string]json.RawMessage, keys string) map[string]any {
	out := map[string]any{}
	for _, k := range strings.Fields(keys) {
		if v := m[k]; len(v) > 0 && v[0] != '{' && v[0] != '[' {
			out[k] = v
		}
	}
	return out
}

// vendorFailure returns the events of an upstream failure that the client gets
// in place of a block, or nil. cause is why the filters could not read the
// answer. An answer that failed with nothing to read is no decision of the
// guardrail: the client must learn of the failure, and wait before it asks
// again as it does without the gateway.
//
// The other formats still get a block here.
func (d streamDialect) vendorFailure(so *streamSoFar, cause error) []byte {
	var nothing *switches.NoReadableContentError
	if d != "openai_responses" || so == nil || !errors.As(cause, &nothing) {
		return nil
	}
	return so.failure
}

// blockIsFinal says whether a block is the gateway's decision on the answer,
// which the client must not ask for again, or only stands for an upstream
// failure, after which it may. cause is why the filters could not read the
// answer, or nil when they read it and blocked it. The cases:
//   - the filters blocked what they read: final;
//   - an event could not be read, such as one that is not JSON: final, whatever
//     followed, since it may come again each time;
//   - nothing to read, in an answer the upstream ended: final, since that is
//     its answer;
//   - nothing to read, and the stream broke off: not final, since it is the
//     upstream's failure. When the upstream named the failure, the client gets
//     that and no block (vendorFailure).
func blockIsFinal(so *streamSoFar, cause error) bool {
	var nothing *switches.NoReadableContentError
	return !errors.As(cause, &nothing) || so == nil || so.answered
}

// blockEvent ends a stream the gateway blocked: errorEvent, and when the block
// is final (blockIsFinal) the format's ending. so is the stream so far;
// without it, or when the client already has the end of the answer, the error
// event is all there is to send.
func (d streamDialect) blockEvent(f *eventFramer, msg string, so *streamSoFar, final bool) []byte {
	b := d.errorEvent(f, msg, final)
	if d == "openai_responses" && final && so != nil && !so.ended {
		b = append(b, so.responsesEnding(blockText(msg))...)
	}
	return b
}

// responsesFinalCode is the error code of a blocked OpenAI Responses answer.
// Codex ignores the error event and asks the model again (five times by
// default, each a paid call) when a stream ends without a terminal event, or
// with a failed response of a code it does not know, such as
// policy_violation. For this one it shows the message and stops.
const responsesFinalCode = "invalid_prompt"

// responsesEnding is the response.failed event that ends a blocked OpenAI
// Responses stream. It names the response the stream announced, or a new one
// when it was not announced, and repeats nothing else of it: the upstream may
// have put text there.
func (s *streamSoFar) responsesEnding(text string) []byte {
	var created struct {
		Response struct {
			ID        string      `json:"id"`
			CreatedAt json.Number `json:"created_at"`
			Model     string      `json:"model"`
		} `json:"response"`
	}
	_ = json.Unmarshal(s.created, &created)
	resp := map[string]any{
		"id": created.Response.ID, "object": "response", "created_at": created.Response.CreatedAt,
		"status": "failed", "output": []any{},
		"error": map[string]string{"code": responsesFinalCode, "message": text},
	}
	if created.Response.ID == "" {
		resp["id"] = "resp_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if created.Response.CreatedAt == "" {
		resp["created_at"] = time.Now().Unix()
	}
	if created.Response.Model != "" {
		resp["model"] = created.Response.Model
	}
	b, _ := json.Marshal(map[string]any{"type": "response.failed", "sequence_number": s.sequence + 1, "response": resp})
	return []byte("event: response.failed\ndata: " + string(b) + "\n\n")
}
