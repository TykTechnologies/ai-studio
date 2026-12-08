package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// pairHandler records the calls it receives, like a handler that predates
// ExchangeRecorder.
type pairHandler struct {
	mockHandler
	calls []string
}

func (p *pairHandler) RecordProxyLog(_ context.Context, _ *models.ProxyLog) {
	p.calls = append(p.calls, "proxy_log")
}

func (p *pairHandler) RecordChatRecord(_ context.Context, _ *models.LLMChatRecord) {
	p.calls = append(p.calls, "chat_record")
}

// exchangeHandler implements ExchangeRecorder.
type exchangeHandler struct {
	pairHandler
	exchanges int
	lastRec   *models.LLMChatRecord
}

func (e *exchangeHandler) RecordExchange(_ context.Context, _ *models.ProxyLog, rec *models.LLMChatRecord) {
	e.exchanges++
	e.lastRec = rec
}

func withHandler(t *testing.T, h AnalyticsHandler) {
	t.Helper()
	handlerMu.Lock()
	old := globalHandler
	globalHandler = h
	handlerMu.Unlock()
	t.Cleanup(func() {
		handlerMu.Lock()
		globalHandler = old
		handlerMu.Unlock()
	})
}

func TestRecordExchangeFallsBackToSeparateCalls(t *testing.T) {
	h := &pairHandler{}
	withHandler(t, h)

	log := &models.ProxyLog{AppID: 1, TimeStamp: time.Now()}
	RecordExchange(context.Background(), log, &models.LLMChatRecord{AppID: 1})
	RecordExchange(context.Background(), log, nil)

	want := []string{"proxy_log", "chat_record", "proxy_log"}
	if len(h.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", h.calls, want)
	}
	for i := range want {
		if h.calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", h.calls, want)
		}
	}
}

func TestRecordExchangeUsesExchangeRecorder(t *testing.T) {
	h := &exchangeHandler{}
	withHandler(t, h)

	rec := &models.LLMChatRecord{AppID: 1}
	RecordExchange(context.Background(), &models.ProxyLog{AppID: 1}, rec)

	if h.exchanges != 1 || h.lastRec != rec {
		t.Fatalf("exchanges = %d, rec passed = %v", h.exchanges, h.lastRec == rec)
	}
	if len(h.calls) != 0 {
		t.Fatalf("separate calls made too: %v", h.calls)
	}
}

func TestRecordExchangeWithoutHandler(t *testing.T) {
	withHandler(t, nil)
	RecordExchange(context.Background(), &models.ProxyLog{AppID: 1}, &models.LLMChatRecord{AppID: 1})
}

// The proxy builds chat records without a latency; RecordExchange fills
// total_time_ms from the request start the gateway put on the context.
func TestRecordExchangeFillsLatencyFromTheRequestStart(t *testing.T) {
	h := &exchangeHandler{}
	withHandler(t, h)

	start := time.Now().Add(-250 * time.Millisecond)
	ctx := WithRequestStart(context.Background(), start)

	rec := &models.LLMChatRecord{AppID: 1, TimeStamp: start.Add(120 * time.Millisecond)}
	RecordExchange(ctx, &models.ProxyLog{AppID: 1}, rec)
	if rec.TotalTimeMS != 120 {
		t.Fatalf("TotalTimeMS = %d, want 120 (start to the record's timestamp)", rec.TotalTimeMS)
	}

	// A timestamp taken at the start of the request measures up to now.
	rec = &models.LLMChatRecord{AppID: 1, TimeStamp: start}
	RecordExchange(ctx, &models.ProxyLog{AppID: 1}, rec)
	if rec.TotalTimeMS < 250 {
		t.Fatalf("TotalTimeMS = %d, want >= 250", rec.TotalTimeMS)
	}

	// A latency the caller already set is kept, and no start means no guess.
	rec = &models.LLMChatRecord{AppID: 1, TotalTimeMS: 7, TimeStamp: time.Now()}
	RecordExchange(ctx, &models.ProxyLog{AppID: 1}, rec)
	if rec.TotalTimeMS != 7 {
		t.Fatalf("TotalTimeMS = %d, want the caller's 7", rec.TotalTimeMS)
	}
	rec = &models.LLMChatRecord{AppID: 1, TimeStamp: time.Now()}
	RecordExchange(context.Background(), &models.ProxyLog{AppID: 1}, rec)
	if rec.TotalTimeMS != 0 {
		t.Fatalf("TotalTimeMS = %d without a start, want 0", rec.TotalTimeMS)
	}
}

// A spend record takes its proxy log's gateway request id (the one on the
// request's context when the log has none) and is marked as written by
// Studio; an id or source already set is kept. A chat record (no gateway
// request) has no request id.
func TestRecordIdentityStamps(t *testing.T) {
	h := &exchangeHandler{}
	withHandler(t, h)

	ctx := requestid.WithID(context.Background(), "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1d", "")
	rec := &models.LLMChatRecord{AppID: 1}
	log := &models.ProxyLog{AppID: 1}
	RecordExchange(ctx, log, rec)
	if rec.RequestID != "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1d" || rec.RequestID != log.RequestID || rec.Source != models.RecordSourceStudio {
		t.Fatalf("record %q %q, log %q", rec.RequestID, rec.Source, log.RequestID)
	}

	kept := &models.LLMChatRecord{AppID: 1, RequestID: "tyai_judged", Source: models.RecordSourceEdge}
	RecordExchange(ctx, &models.ProxyLog{AppID: 1}, kept)
	if kept.RequestID != "tyai_judged" || kept.Source != models.RecordSourceEdge {
		t.Fatalf("kept %q %q", kept.RequestID, kept.Source)
	}

	chat := &models.LLMChatRecord{UserID: 1, InteractionType: models.ChatInteraction}
	RecordChatRecord(context.Background(), chat)
	if chat.RequestID != "" || chat.Source != models.RecordSourceStudio {
		t.Fatalf("chat %q %q", chat.RequestID, chat.Source)
	}
}
