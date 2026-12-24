package services

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting/llmclient"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// ledgerClassifierConfig is the classifier in the ledger settings of a snapshot,
// nil for none.
func ledgerClassifierConfig(c *pb.ContextLedgerConfig) *classify.Config {
	in := c.GetClassifier()
	if in == nil {
		return nil
	}
	out := &classify.Config{LLMID: uint(in.LlmId), Model: in.Model, Sample: in.Sample,
		ReadableLLMs: make(map[uint]bool, len(in.ReadableLlmIds)), TaxonomyVersionID: uint(c.TaxonomyVersionId),
		Known: knownCategories(c.KnownFingerprints)}
	for _, id := range in.ReadableLlmIds {
		out.ReadableLLMs[uint(id)] = true
	}
	for _, k := range in.Categories {
		if k.Id == 0 || k.Id > math.MaxInt16 || k.ParentId > math.MaxInt16 {
			continue
		}
		out.Categories = append(out.Categories, contextledger.Category{ID: contextledger.CategoryID(k.Id), Key: k.Key, Name: k.Name,
			Description: k.Description, Parent: contextledger.CategoryID(k.ParentId)})
	}
	return out
}

// ledgerClassifierLLMs is what a classifier call needs of the gateway's services
// (GatewayServiceAdapter).
type ledgerClassifierLLMs interface {
	GetLLMByID(id uint) (*models.LLM, error)
	CheckLLMBudget(llm *models.LLM) error
	GetModelPriceByModelNameAndVendor(modelName, vendor string) (*models.ModelPrice, error)
}

// LedgerAsker makes the context ledger's calls to its classifier LLM. They go
// straight to the vendor, as a guardrail judge's do, and are charged to that LLM
// alone.
func LedgerAsker(svc ledgerClassifierLLMs) classify.Asker {
	return func(ctx context.Context, llmID uint, req *decisions.Request) (*decisions.Response, error) {
		llm, err := svc.GetLLMByID(llmID)
		if err != nil {
			return nil, err
		}
		if llm == nil || !llm.Active {
			return nil, errors.New("the classifier LLM is not active")
		}
		if svc.CheckLLMBudget(llm) != nil {
			return nil, classify.ErrBudget
		}
		start := time.Now()
		got, err := llmclient.Decide(ctx, llm, req)
		if err != nil {
			return nil, err
		}
		recordClassifierUsage(svc, llm, req.Model, got, time.Since(start))
		return got.Response, nil
	}
}

// recordClassifierUsage records a call against the classifier LLM. It names no
// App, user, session, agent or request: the call is nobody's usage.
func recordClassifierUsage(svc ledgerClassifierLLMs, llm *models.LLM, asked string, got *llmclient.Decision, took time.Duration) {
	use, vendor := got.Usage, string(llm.Vendor)
	model := use.Model
	if model == "" {
		model = asked
	}
	prompt := models.PromptTokensExcludingCache(vendor, use.PromptTokens, use.CacheWritePromptTokens, use.CacheReadPromptTokens)
	refused := 0
	if got.Response != nil && use.Choices == 0 { // without one the model answered nothing
		refused = 1
	}
	rec := &models.LLMChatRecord{
		LLMID: llm.ID, Name: model, RequestedModel: asked, Vendor: vendor,
		PromptTokens: prompt, ResponseTokens: use.CompletionTokens,
		CacheWritePromptTokens: use.CacheWritePromptTokens, CacheReadPromptTokens: use.CacheReadPromptTokens,
		TotalTokens: prompt + use.CompletionTokens + use.CacheWritePromptTokens + use.CacheReadPromptTokens,
		TotalTimeMS: int(took.Milliseconds()), TimeStamp: time.Now(), Currency: "USD",
		Choices: use.Choices, RequestKind: models.DecisionRequest, DecisionQuestions: 1, DecisionRefusals: refused,
		InteractionType: models.ContextClassifierInteraction,
	}
	// A vendor may answer with the model an alias stands for.
	for _, name := range []string{model, asked} {
		price, err := svc.GetModelPriceByModelNameAndVendor(name, vendor)
		if err != nil || price == nil || price.CPIT == 0 && price.CPT == 0 {
			continue
		}
		if price.Currency != "" {
			rec.Currency = price.Currency
		}
		rec.Cost = models.ChatRecordCost(vendor, price.CPT, price.CPIT, price.CacheWritePT, price.CacheReadPT,
			prompt, use.CompletionTokens, use.CacheWritePromptTokens, use.CacheReadPromptTokens)
		break
	}
	metrics.RecordLedgerClassifierCost(rec.Currency, rec.Cost/10000)
	analytics.RecordChatRecord(context.Background(), rec)
}
