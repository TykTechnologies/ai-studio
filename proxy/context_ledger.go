package proxy

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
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
// A call without a row is not covered (models/ledger.go, Coverage). That is also
// so for a call through the /ai/, /anthropic/ and /v1 bridges: this hop sees it
// after its translation, not in the format the caller spoke.
func recordLedgerCall(r *http.Request, llm *models.LLM, record *models.LLMChatRecord, status int, reqBody, respBody []byte) {
	ledger := ledgercapture.Installed()
	if !ledger.On() || record == nil || record.InteractionType != models.ProxyInteraction || status < 200 || status > 299 {
		return
	}
	id := authidentity.From(r.Context())
	if id == nil || id.SessionID == "" {
		return
	}
	identity := models.NewAnalyticsIdentity(&id.IdentityContext)
	if off, _ := r.Context().Value(noLedgerKey{}).(bool); off {
		return
	}
	input := record.PromptTokens + record.CacheReadPromptTokens + record.CacheWritePromptTokens
	format := ledgerFormat(r.URL.Path)
	if format == "" || input == 0 ||
		min(record.PromptTokens, record.CacheReadPromptTokens, record.CacheWritePromptTokens, record.ResponseTokens) < 0 ||
		max(input, record.PromptTokens, record.CacheReadPromptTokens, record.CacheWritePromptTokens, record.ResponseTokens) > math.MaxInt32 ||
		strings.Contains(record.RequestedModel, ":prompt/") {
		// Another API, a vendor that reported no usage or a count that can't be
		// right (or fit a block's row), or a Bedrock prompt (its ARN in place of
		// a model), whose text is at the vendor.
		return
	}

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
	calledAt := record.TimeStamp
	if t := streamTimingFrom(r.Context()); t != nil {
		calledAt = t.start
	}
	ledger.Record(&ledgercapture.Call{
		Row: models.LedgerCall{
			CalledAt: calledAt, RequestID: requestid.FromContext(r.Context()),
			AppID: record.AppID, UserID: userID, SessionID: identity.SessionID, ThreadID: threadID, TurnID: turnID,
			LLMID: llm.ID, Vendor: record.Vendor, Model: models.BoundTraceIdentity(record.Name), WireFormat: format,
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
	})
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
	framer := newEventFramer("")
	events := framer.feed(body)
	if last := framer.flush(); last != nil {
		events = append(events, *last)
	}
	payloads := make([][]byte, len(events))
	for i, e := range events {
		payloads[i] = e.data
	}
	return contextledger.ReadStream(format, payloads)
}

// ledgerRequest notes on a request what its ledger rows need, before it goes to
// the vendor: the body as received, when the filters changed it, and whether it
// is the hop of a bridge. The hop's header is gone when the call is recorded.
func ledgerRequest(r *http.Request, received, filtered []byte) *http.Request {
	if !ledgercapture.Installed().On() {
		return r
	}
	if IsInternalHop(r) {
		return withoutLedger(r)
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
// gateway's estimate, not the vendor's, or its body is a translation.
func withoutLedger(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), noLedgerKey{}, true))
}
