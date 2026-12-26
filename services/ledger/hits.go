package ledger

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What the filters flagged in a session, for the API: its compliance events, by
// the ids of its requests. A guardrail's event also says which tool calls it is
// about (models.ComplianceToolRefsKey). Nothing here checks who asks.

// maxHitEvents bounds the events of a session that are read, the last ones.
const maxHitEvents = 5_000

// Hit is something a filter flagged in a session. An agent sends its whole
// conversation with every call, so the same thing is flagged again and again:
// that is one hit.
type Hit struct {
	Filter, EventType, Action string
	Severity                  string // the highest
	// Requests is how many requests it was flagged in, between FirstAt and LastAt.
	Requests        int64
	FirstAt, LastAt time.Time
	EventID         uint // the last compliance event
	// Tool is the tool whose call or result was flagged, "" when it is not known.
	// Result is that result, nil when it is not known: it never reached the model
	// or the raw rows are gone.
	Tool   string
	Result *ToolResult
}

// Hits are the hits of a session, the last ones first.
type Hits struct {
	Hits []Hit
	// Truncated is whether there were more events than are read.
	Truncated bool
	// RawExpiredOn is the day since when a hit's result cannot be told, nil while
	// it can.
	RawExpiredOn *time.Time
}

// toolFlag is a tool call that was flagged in a request.
type toolFlag struct{ request, ref string }

type hitEvent struct {
	models.ComplianceEvent
	refs  []string // of the tool calls it is about
	tools []string
	// besides is whether it is also about something other than tool calls, such as
	// a message.
	besides bool
}

// ReadHits returns what was flagged in a session that started at start.
func ReadHits(ctx context.Context, db *gorm.DB, key models.SessionKey, start time.Time) (out Hits, err error) {
	return readHits(ctx, db, key, start, maxHitEvents, sizeLimit{maxCalls, maxBlocks})
}

func readHits(ctx context.Context, db *gorm.DB, key models.SessionKey, start time.Time, limit int, size sizeLimit) (out Hits, err error) {
	events, over, err := sessionEvents(db.WithContext(ctx), key, start, limit)
	if err != nil {
		return out, err
	}
	var results []ToolResult
	if flags := flagsOf(events); len(flags) > 0 {
		out.RawExpiredOn, err = readRaw(ctx, db, key, size, func(l sessionLedger) { results = l.toolResultsOf(flags, nil) })
		if err != nil {
			return out, err
		}
	}
	out.Hits, out.Truncated = hitsOf(events, results), over
	return out, nil
}

// sessionEvents reads the compliance events of a session, the last ones first.
// The session started at start.
func sessionEvents(db *gorm.DB, key models.SessionKey, start time.Time, limit int) (events []hitEvent, over bool, err error) {
	// A blocked request has no chat record, only a log. proxy_logs has an index by
	// App, response code and time, compliance_events one by App and time. The day
	// is for the first request, if it was blocked, and for SQLite, which compares
	// times as text. Request filters and response filters block with a 400.
	since := start.AddDate(0, 0, -1)
	blocked := db.Model(&models.ProxyLog{}).Select("request_id").
		Where("app_id = ? AND response_code = 400 AND time_stamp >= ?", key.AppID, since).
		Where("session_id = ? AND COALESCE(identity_user_id, 0) = ?", key.SessionID, key.UserID)
	var found []models.ComplianceEvent
	err = db.Select("id", "filter_name", "event_type", "severity", "action", "request_id", "metadata", "time_stamp").
		Where("app_id = ? AND time_stamp >= ? AND request_id <> '' AND request_id IN (?)", key.AppID, since,
			db.Raw("? UNION ?", requestOf(key).Records(db).Select("request_id"), blocked)).
		Order("time_stamp DESC, id DESC").Limit(limit + 1).Find(&found).Error
	if err != nil {
		return nil, false, err
	}
	if over = len(found) > limit; over {
		found = found[:limit]
	}
	for _, e := range found {
		var meta struct {
			Refs  []string `json:"tool_refs"`
			Tools []string `json:"tool_names"`
			Kinds []string `json:"kinds"`
		}
		_ = json.Unmarshal([]byte(e.Metadata), &meta) // a script's can be anything
		h := hitEvent{ComplianceEvent: e, tools: meta.Tools}
		h.besides = slices.ContainsFunc(meta.Kinds, func(k string) bool {
			return k != guardrails.KindToolCall && k != guardrails.KindToolResult
		})
		h.Metadata = ""
		for _, r := range meta.Refs {
			if ref, err := hex.DecodeString(r); err == nil {
				h.refs = append(h.refs, string(ref))
			}
		}
		events = append(events, h)
	}
	return events, over, nil
}

// flagsOf are the tool calls that the events are about.
func flagsOf(events []hitEvent) map[toolFlag]bool {
	out := map[toolFlag]bool{}
	for _, e := range events {
		for _, ref := range e.refs {
			out[toolFlag{*e.RequestID, ref}] = true
		}
	}
	return out
}

// hitsOf puts the events of the same thing together. results are those of
// toolResultsOf(flagsOf(events)).
func hitsOf(events []hitEvent, results []ToolResult) []Hit {
	sent, byRef := map[toolFlag]*ToolResult{}, map[string][]*ToolResult{}
	for i := range results {
		r := &results[i]
		for _, f := range r.requests {
			sent[f] = r
		}
		if r.ref != "" {
			byRef[r.ref] = append(byRef[r.ref], r)
		}
	}
	type key struct {
		filter, event, action string
		ref                   string
		result                *ToolResult
	}
	at := map[key]int{}
	var out []Hit
	type request struct {
		hit int
		id  string
	}
	counted := map[request]bool{}
	for _, e := range events { // the last one first
		refs := e.refs
		if len(refs) == 0 || e.besides {
			refs = append(slices.Clip(refs), "")
		}
		for _, ref := range refs {
			k := key{filter: e.FilterName, event: e.EventType, ref: ref}
			if e.Action != nil {
				k.action = *e.Action
			}
			if ref != "" {
				if k.result = sent[toolFlag{*e.RequestID, ref}]; k.result == nil {
					k.result = nearest(byRef[ref], e.TimeStamp)
				}
			}
			i, ok := at[k]
			if !ok {
				i = len(out)
				at[k] = i
				h := Hit{Filter: k.filter, EventType: k.event, Action: k.action, LastAt: e.TimeStamp.UTC(), EventID: e.ID, Result: k.result}
				if k.result != nil {
					h.Tool = k.result.Tool
				} else if len(e.tools) == 1 && (ref != "" || len(e.refs) == 0) {
					h.Tool = e.tools[0]
				}
				out = append(out, h)
			}
			h := &out[i]
			if r := (request{i, *e.RequestID}); !counted[r] { // a request can have several events
				counted[r] = true
				h.Requests++
			}
			h.FirstAt = e.TimeStamp.UTC()
			if severity[e.Severity] > severity[h.Severity] || h.Severity == "" {
				h.Severity = e.Severity
			}
		}
	}
	return out
}

var severity = map[string]int{"info": 1, "warning": 2, "critical": 3}

// nearest is the result of a tool call that was flagged in a request the ledger
// does not have, as a blocked one: the last one before it, else the first one
// after it, as a tool call is flagged before it has a result. It is nil when
// several threads have a call with that id.
func nearest(results []*ToolResult, at time.Time) *ToolResult {
	var before, after *ToolResult
	for _, r := range results {
		switch {
		case r.thread != results[0].thread:
			return nil
		case r.At.After(at):
			if after == nil || r.At.Before(after.At) {
				after = r
			}
		case before == nil || r.At.After(before.At):
			before = r
		}
	}
	return cmp.Or(before, after)
}
