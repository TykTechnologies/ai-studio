package proxy

import (
	"bytes"
	"context"
	"iter"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	ledgercapture "github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// recordLedgerCall hands an answered call of a coding agent to the context
// ledger (Enterprise, hub-managed Microgateways). It runs on the analytics
// goroutine; reading the bodies is the recorder's work. reqBody is the body the
// gateway sent on, before any translation, and respBody the response as the
// caller got it. The record is not stamped yet: the session, user and turn come
// from the request, as analytics stamps them.
//
// A call without a row is not covered (models/ledger.go, Coverage). The hop of a
// bridge (/ai/, /anthropic/, /v1) has the bodies after their translation: it only
// gives its tokens to the bridge, which records the call (context_ledger_bridge.go).
func recordLedgerCall(r *http.Request, llm *models.LLM, record *models.LLMChatRecord, status int, reqBody, respBody []byte) {
	ledger := ledgercapture.Installed()
	if !ledger.On() || record == nil || record.InteractionType != models.ProxyInteraction || status < 200 || status > 299 {
		return
	}
	if off, _ := r.Context().Value(noLedgerKey{}).(bool); off {
		return
	}
	input := record.PromptTokens + record.CacheReadPromptTokens + record.CacheWritePromptTokens
	hop, format := ledgerHopFrom(r.Context()), ledgerFormat(r.URL.Path)
	if hop == nil && format == "" || input == 0 ||
		min(record.PromptTokens, record.CacheReadPromptTokens, record.CacheWritePromptTokens, record.ResponseTokens) < 0 ||
		max(input, record.PromptTokens, record.CacheReadPromptTokens, record.CacheWritePromptTokens, record.ResponseTokens) > math.MaxInt32 ||
		strings.Contains(record.RequestedModel, ":prompt/") {
		// Another API, a vendor that reported no usage or a count that can't be
		// right (or fit a block's row), or a Bedrock prompt (its ARN in place of
		// a model), whose text is at the vendor.
		return
	}
	calledAt := record.TimeStamp
	if t := streamTimingFrom(r.Context()); t != nil {
		calledAt = t.start
	}
	if hop != nil {
		hop.answered(ledgerAnswer{llm.ID, *record, calledAt, ReceivedBody(r) != nil})
		return
	}
	queueLedgerCall(r, format, ledgerAnswer{llm.ID, *record, calledAt, false}, reqBody, respBody)
}

// ledgerAnswer is what the ledger takes from an answered vendor call.
type ledgerAnswer struct {
	llmID    uint
	record   models.LLMChatRecord
	calledAt time.Time
	// changed: a filter or plugin on a bridge's hop changed the translated body.
	changed bool
}

// queueLedgerCall gives the recorder a call of a known session. r is the
// caller's request, and the bodies are in the caller's format.
func queueLedgerCall(r *http.Request, format string, answer ledgerAnswer, reqBody, respBody []byte) {
	id := authidentity.From(r.Context())
	if id == nil || id.SessionID == "" {
		return
	}
	if answer.changed {
		// What the vendor got can't be told in the caller's format, and the
		// caller's body has what a filter may have masked.
		metrics.RecordLedgerCall("not_covered")
		return
	}
	identity, record := models.NewAnalyticsIdentity(&id.IdentityContext), &answer.record
	var threadID, turnID string
	if call := agentident.CallFrom(r.Context()); call != nil {
		threadID, turnID = models.BoundTraceIdentity(call.SubagentID), models.BoundTraceIdentity(call.TurnID)
	}
	var userID uint
	if identity.IdentityUserID != nil {
		userID = *identity.IdentityUserID
	}
	var reasoning *int64
	if record.ReasoningTokens != nil {
		n := int64(*record.ReasoningTokens)
		reasoning = &n
	}
	ledgercapture.Installed().Record(&ledgercapture.Call{
		Row: models.LedgerCall{
			CalledAt: answer.calledAt, RequestID: requestid.FromContext(r.Context()),
			AppID: record.AppID, UserID: userID, SessionID: identity.SessionID, ThreadID: threadID, TurnID: turnID,
			LLMID: answer.llmID, Vendor: record.Vendor, Model: models.BoundTraceIdentity(record.Name), WireFormat: format,
			UncachedTokens:     int64(record.PromptTokens),
			CacheReadTokens:    int64(record.CacheReadPromptTokens),
			CacheWriteTokens:   int64(record.CacheWritePromptTokens),
			CacheWrite1hTokens: int64(record.CacheWrite1hPromptTokens),
			OutputTokens:       int64(record.ResponseTokens),
			ReasoningTokens:    reasoning,
		},
		Request: reqBody, Received: ReceivedBody(r),
		Response:      func() ([]contextledger.Block, error) { return readLedgerResponse(format, respBody) },
		ResponseBytes: len(respBody),
		AgentType:     ledgerAgentType(identity.AgentTypeID), SpanID: ledgerSpanID(r.Context()),
		Caller: ledgerCaller(r.Context(), id.OnBehalfOf(), reqBody),
	})
}

// ledgerAgentType is the agent type of a call's tool definitions, spelled as a
// CatalogAgentType.ID: a client can declare claude-code for claude_code. It need
// not be in the catalog. "" for one that is too long.
func ledgerAgentType(id string) string {
	if len(id) > 64 {
		return ""
	}
	return models.DiscoveredAgentTypeID(id)
}

// ledgerSpanID is the call's trace span, nil with tracing off.
func ledgerSpanID(ctx context.Context) []byte {
	id := agenttrace.From(ctx).LogicalSpanID()
	if id.IsZero() {
		return nil
	}
	return id[:]
}

// ledgerCaller reads what agent tracing knows of a call: who it was for and, with
// tracing on, the session and end user the client declared to it, also in the
// body (applyDeclaredBody).
func ledgerCaller(ctx context.Context, onBehalfOf string, body []byte) func() models.IntegrityCaller {
	st, _ := ctx.Value(captureStateKey{}).(*captureState)
	return func() models.IntegrityCaller {
		c := models.IntegrityCaller{OnBehalfOf: models.BoundTraceIdentity(onBehalfOf)}
		if st != nil {
			res := st.declared
			res.Invalid = nil // the capture appends to it at the same time
			declared.Default().ApplyBody(&res, body)
			c.TraceSession, c.EndUser = models.BoundTraceIdentity(res.Declared.SessionID), models.BoundTraceIdentity(res.Declared.EndUserID)
		}
		return c
	}
}

// ledgerFormat is the wire format of a native call the ledger covers, by its
// path, or "". Only the path tells: a vendor can offer several APIs, and a chat
// completion is the same at any of them. Bedrock's own API is not covered.
func ledgerFormat(path string) string {
	path = strings.TrimSuffix(path, "/")
	switch {
	case strings.HasSuffix(path, "/chat/completions"):
		return contextledger.FormatOpenAI
	case strings.HasSuffix(path, "/responses"):
		return contextledger.FormatOpenAIResponses
	case strings.HasSuffix(path, "/messages"):
		return contextledger.FormatAnthropic
	}
	_, method, _ := strings.Cut(path[strings.LastIndexByte(path, '/')+1:], ":")
	switch method {
	case "generateContent", "streamGenerateContent":
		return contextledger.FormatGoogleAI
	case "rawPredict", "streamRawPredict":
		if strings.Contains(path, "/publishers/anthropic/") {
			return contextledger.FormatAnthropic
		}
	}
	return ""
}

func readLedgerResponse(format string, body []byte) ([]contextledger.Block, error) {
	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '{' {
		return contextledger.ReadResponse(format, body)
	}
	return contextledger.ReadStream(format, eventPayloads(body))
}

// eventPayloads are the payloads of a streamed body's events. It frames the
// body as they are taken, so only those of one chunk are held.
func eventPayloads(body []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		framer := newEventFramer("")
		for chunk := range slices.Chunk(body, 32<<10) {
			for _, e := range framer.feed(chunk) {
				if !yield(e.data) {
					return
				}
			}
		}
		if last := framer.flush(); last != nil {
			yield(last.data)
		}
	}
}

// ledgerRequest notes on a request what its ledger rows need, before it goes to
// the vendor: the body as received, when the filters changed it, and the bridge
// whose hop it is. The hop's headers are gone when the call is recorded.
func ledgerRequest(r *http.Request, received, filtered []byte) *http.Request {
	if !ledgercapture.Installed().On() {
		return r
	}
	if IsInternalHop(r) {
		r = withLedgerHop(r)
	}
	return KeepReceivedBody(r, received, filtered)
}

type receivedBodyKey struct{}

// KeepReceivedBody keeps the body the caller sent for the context ledger, when
// the gateway changed it: before and after are the body around a change. The
// first change counts.
func KeepReceivedBody(r *http.Request, before, after []byte) *http.Request {
	if !ledgercapture.Installed().On() || r.Context().Value(receivedBodyKey{}) != nil || bytes.Equal(before, after) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), receivedBodyKey{}, before))
}

// ReceivedBody is the body KeepReceivedBody kept, nil without one.
func ReceivedBody(r *http.Request) []byte {
	b, _ := r.Context().Value(receivedBodyKey{}).([]byte)
	return b
}

type noLedgerKey struct{}

// withoutLedger keeps a call out of the context ledger: its tokens are the
// gateway's estimate, not the vendor's, or its caller can't record it.
func withoutLedger(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), noLedgerKey{}, true))
}
