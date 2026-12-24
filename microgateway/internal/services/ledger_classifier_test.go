package services

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func TestLedgerClassifierConfig(t *testing.T) {
	assert.Nil(t, ledgerClassifierConfig(nil))
	assert.Nil(t, ledgerClassifierConfig(&pb.ContextLedgerConfig{}))
	assert.Equal(t, &classify.Config{LLMID: 5, Model: "m", Sample: 0.5, ReadableLLMs: map[uint]bool{1: true, 2: true}, TaxonomyVersionID: 7,
		Categories: []contextledger.Category{{ID: 20, Key: "user_input", Name: "User input", Description: "d"}, {ID: 1000, Key: "specs", Name: "Specs", Parent: 20}},
		Known:      map[contextledger.Hash]contextledger.CategoryID{{1}: 1000}},
		ledgerClassifierConfig(&pb.ContextLedgerConfig{TaxonomyVersionId: 7,
			KnownFingerprints: []*pb.KnownFingerprintConfig{{Fingerprint: append([]byte{1}, make([]byte, 15)...), CategoryId: 1000}}, Classifier: &pb.LedgerClassifierConfig{LlmId: 5, Model: "m", Sample: 0.5, ReadableLlmIds: []uint32{1, 2},
				Categories: []*pb.LedgerCategoryConfig{{Id: 20, Key: "user_input", Name: "User input", Description: "d"}, {Id: 1000, Key: "specs", Name: "Specs", ParentId: 20},
					{Id: 1 << 15, Key: "too_high"}, {Key: "none"}}}}))
}

type classifierLLMs struct {
	llm    *models.LLM
	budget error
	prices map[string]*models.ModelPrice
}

func (s *classifierLLMs) GetLLMByID(id uint) (*models.LLM, error) {
	if id != s.llm.ID {
		return nil, errors.New("not found")
	}
	return s.llm, nil
}
func (s *classifierLLMs) CheckLLMBudget(*models.LLM) error { return s.budget }
func (s *classifierLLMs) GetModelPriceByModelNameAndVendor(name, _ string) (*models.ModelPrice, error) {
	if p := s.prices[name]; p != nil {
		return p, nil
	}
	return &models.ModelPrice{}, nil
}

// chatRecords is an analytics handler that keeps the chat records.
type chatRecords struct {
	analytics.AnalyticsHandler
	got []*models.LLMChatRecord
}

func (h *chatRecords) RecordChatRecord(_ context.Context, r *models.LLMChatRecord) {
	h.got = append(h.got, r)
}

// A call is charged to the classifier LLM and to nobody else, also when its
// answer is of no use. Without a budget there is none.
func TestLedgerAsker(t *testing.T) {
	calls, answer, status := 0, "", http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	svc := &classifierLLMs{llm: &models.LLM{ID: 5, Name: "Classifier", Vendor: models.OPENAI, APIEndpoint: srv.URL, APIKey: "sk", Active: true, AllowInternalHost: true},
		prices: map[string]*models.ModelPrice{"m": {CPIT: 0.001, CPT: 0.002, Currency: "EUR"}}}
	records := &chatRecords{}
	analytics.SetHandler(records)
	t.Cleanup(analytics.ResetHandler)
	ask := LedgerAsker(svc)
	// As if the request's context had come along.
	ctx := authidentity.With(context.Background(), &authidentity.Identity{IdentityContext: authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "alice"}}})
	req := &decisions.Request{Model: "m", Input: []byte(`"x"`), Questions: []decisions.Question{classify.Question([]contextledger.Category{{ID: 1, Key: "a", Name: "A"}, {ID: 2, Key: "b", Name: "B"}})}}

	answer = `{"model":"m-2026","answers":[{"type":"choice","name":"category","choice":"b"}],"usage":{"input_tokens":50,"output_tokens":2,"input_tokens_details":{"cached_tokens":10}}}`
	got, err := ask(ctx, 5, req)
	require.NoError(t, err)
	assert.Equal(t, "b", got.Answers[0].Choice)
	require.Len(t, records.got, 1)
	rec := *records.got[0]
	assert.False(t, rec.TimeStamp.IsZero())
	assert.InDelta(t, (50*0.001+2*0.002)*10000, rec.Cost, 1e-6)
	want := models.LLMChatRecord{LLMID: 5, Name: "m-2026", RequestedModel: "m", Vendor: "openai", PromptTokens: 40, CacheReadPromptTokens: 10, ResponseTokens: 2, TotalTokens: 52,
		Choices: 1, Currency: "EUR", RequestKind: models.DecisionRequest, DecisionQuestions: 1, InteractionType: models.ContextClassifierInteraction}
	rec.TimeStamp, rec.Cost, rec.TotalTimeMS = want.TimeStamp, 0, 0
	rec.Source = want.Source
	assert.Equal(t, want, rec, "no App, user, session, agent or request")

	answer = `{"answers":[{"type":"refusal","name":"category"}],"usage":{"input_tokens":50}}`
	_, err = ask(ctx, 5, req)
	require.NoError(t, err)
	require.Len(t, records.got, 2)
	assert.Equal(t, []any{"m", 0, 1}, []any{records.got[1].Name, records.got[1].Choices, records.got[1].DecisionRefusals})

	answer = `{"detail":"overloaded"}`
	got, err = ask(ctx, 5, req)
	require.NoError(t, err)
	assert.Nil(t, got)
	require.Len(t, records.got, 3)
	assert.Zero(t, records.got[2].DecisionRefusals, "no answer is no refusal")

	status = http.StatusBadGateway
	_, err = ask(ctx, 5, req)
	assert.Error(t, err)
	svc.budget = errors.New("spent")
	_, err = ask(ctx, 5, req)
	assert.ErrorIs(t, err, classify.ErrBudget)
	svc.budget, svc.llm.Active = nil, false
	_, err = ask(ctx, 5, req)
	assert.Error(t, err)
	_, err = ask(ctx, 6, req)
	assert.Error(t, err)
	assert.Equal(t, 4, calls)
	assert.Len(t, records.got, 3)
}
