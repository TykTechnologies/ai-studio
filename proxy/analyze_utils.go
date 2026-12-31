package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/switches"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/andybalholm/brotli"
	zlog "github.com/rs/zerolog/log"
)

const maxBodySize = 65535 // Maximum size for TEXT column (64KB)

// truncateString cuts between characters: a text column takes no part of one.
func truncateString(s string, maxSize int) string {
	return boundStreamText(s, maxSize)
}

func AnalyzeResponse(service services.ServiceInterface, llm *models.LLM, app *models.App, statusCode int, body []byte, reqBody []byte, r *http.Request) {
	analyzeAnswer(service, llm, app, statusCode, statusCode, body, loggedText(body), reqBody, r)
}

// analyzeAnswer charges and logs a buffered answer. body is what the vendor's
// parser reads, with vendorCode; statusCode and logged are what the proxy log
// shows.
func analyzeAnswer(service services.ServiceInterface, llm *models.LLM, app *models.App, vendorCode, statusCode int, body []byte, logged string, reqBody []byte, r *http.Request) {
	// An answer the vendor's parser can't read is logged without usage.
	parsedLLM, parsedApp, response, err := switches.AnalyzeResponse(llm, app, vendorCode, body, r)
	if err != nil {
		zlog.Log().Ctx(reqLogCtx(r)).Msgf("failed to analyze response: %v", err)
		response = nil
	} else {
		llm, app = parsedLLM, parsedApp
	}
	if response == nil && vendorCode >= 200 && vendorCode < 300 && billedWithoutTokens(r.URL.Path) {
		metrics.RecordUnpricedUsage(context.WithoutCancel(r.Context()), string(llm.Vendor), llm.Name)
	}
	applyDecisionRequest(response, reqBody, r)

	l := &models.ProxyLog{
		AppID:        app.ID,
		UserID:       app.UserID,
		TimeStamp:    time.Now(),
		LLMID:        llm.ID,
		Vendor:       string(llm.Vendor),
		ModelName:    llm.Name,
		RequestBody:  truncateString(string(reqBody), maxBodySize),
		ResponseBody: truncateString(logged, maxBodySize),
		ResponseCode: statusCode,
		RequestKind:  requestKindOf(response),
		ServiceTier:  serviceTierOf(response),
	}

	l.MarkBlock() // before the body is dropped
	if llm.DontLogBodies {
		l.RequestBody = ""
		l.ResponseBody = ""
	}
	applyFailoverMarker(l, r.Context())

	// Use WithoutCancel to preserve trace context without lifecycle coupling,
	// since this function is called from goroutines after the HTTP response is sent.
	ctx := context.WithoutCancel(r.Context())
	if response == nil {
		// A call without usage to read (Anthropic count_tokens, an audio
		// answer): log it, without a chat record or budget usage.
		analytics.RecordExchange(ctx, l, nil)
		captureLLM(r, llm, app, statusCode, nil, reqBody, body, false, "")
		return
	}
	record := analyzeExchange(service, llm, app, response, ctx, r, l, time.Now(), reqBody, body)
	captureLLM(r, llm, app, statusCode, record, reqBody, body, false, "")
}

// billedWithoutTokens reports a path whose answer may have no token usage
// though the vendor charges for it: per image, or per second or character of
// audio.
func billedWithoutTokens(path string) bool {
	path = strings.ToLower(path)
	return strings.Contains(path, "/images/") || strings.Contains(path, "/audio/")
}

// loggedText is an answer as the proxy log shows it: one that is not text, such
// as audio, by its type and size only. A text column takes no other bytes.
func loggedText(body []byte) string {
	if utf8.Valid(body) && bytes.IndexByte(body, 0) < 0 {
		return string(body)
	}
	return fmt.Sprintf("not text: %s, %d bytes", http.DetectContentType(body), len(body))
}

func AnalyzeStreamingResponse(service services.ServiceInterface, llm *models.LLM, app *models.App, statusCode int, responses []byte, reqBody []byte, r *http.Request, chunks [][]byte, timestamp time.Time, contentEncoding string) {
	contentType, _ := r.Context().Value(upstreamContentTypeKey{}).(string)
	analyzeEndedStream(service, llm, app, cutStream{
		upstreamStatus:  statusCode,
		contentType:     contentType,
		contentEncoding: contentEncoding,
		dialect:         streamDialect(requestFilterFormatFor(r, llm)),
	}, responses, reqBody, r, chunks, timestamp)
}

// recordStreamExchange records a streamed exchange: its proxy log, with
// statusCode and body, and its chat record and budget usage from response
// (nil: the proxy log only, as for an error answer no parser can read).
func recordStreamExchange(service services.ServiceInterface, llm *models.LLM, app *models.App, response models.ITokenResponse, dialect streamDialect, statusCode int, body, reqBody []byte, r *http.Request, timestamp time.Time) {
	applyDecisionRequest(response, reqBody, r)

	l := &models.ProxyLog{
		AppID:        app.ID,
		UserID:       app.UserID,
		TimeStamp:    timestamp,
		LLMID:        llm.ID,
		Vendor:       string(llm.Vendor),
		ModelName:    llm.Name,
		RequestBody:  truncateString(string(reqBody), maxBodySize),
		ResponseBody: truncateString(string(body), maxBodySize),
		ResponseCode: statusCode,
		RequestKind:  requestKindOf(response),
		ServiceTier:  serviceTierOf(response),
	}

	l.MarkBlock() // before the body is dropped
	if llm.DontLogBodies {
		l.RequestBody = ""
		l.ResponseBody = ""
	}
	applyFailoverMarker(l, r.Context())

	// Use WithoutCancel to preserve trace context without lifecycle coupling,
	// since this function is called from goroutines after the HTTP response is sent.
	ctx := context.WithoutCancel(r.Context())
	if response == nil {
		// A stream that carries no usage here (an OpenAI background
		// response, accounted by the native reconciler): log it only.
		analytics.RecordExchange(ctx, l, nil)
		captureLLM(r, llm, app, statusCode, nil, reqBody, body, true, dialect)
		return
	}
	record := analyzeExchange(service, llm, app, response, ctx, r, l, timestamp, reqBody, body)
	captureLLM(r, llm, app, statusCode, record, reqBody, body, true, dialect)
}

// analyzeExchange records a request's proxy log and chat record in one call
// (analytics.RecordExchange), then runs the steps that follow a chat record. The
// context ledger gets the call with its whole bodies.
func analyzeExchange(service services.ServiceInterface, llm *models.LLM, app *models.App, response models.ITokenResponse, ctx context.Context, r *http.Request, l *models.ProxyLog, timestamp time.Time, reqBody, body []byte) *models.LLMChatRecord {
	rec := buildChatRecord(service, llm, app, response, r, timestamp)
	stampChatTimings(rec, r)
	noteAnalyzeUsage(r.Context(), response.GetModel(), rec)
	recordLedgerCall(r, llm, rec, l.ResponseCode, reqBody, body) // before the handler has rec
	analytics.RecordExchange(ctx, l, rec)
	afterChatRecord(service, llm, app, rec, ctx, r, timestamp)
	return rec
}

func AnalyzeCompletionResponse(service services.ServiceInterface, llm *models.LLM, app *models.App, response models.ITokenResponse, ctx context.Context, r *http.Request, timestamp time.Time) {
	rec := buildChatRecord(service, llm, app, response, r, timestamp)
	stampChatTimings(rec, r)

	// Record the chat record with retries
	analytics.RecordChatRecord(ctx, rec)

	afterChatRecord(service, llm, app, rec, ctx, r, timestamp)
}

// buildChatRecord turns a parsed response into the request's chat record,
// priced from the model's price.
func buildChatRecord(service services.ServiceInterface, llm *models.LLM, app *models.App, response models.ITokenResponse, r *http.Request, timestamp time.Time) *models.LLMChatRecord {
	return buildChatRecordFor(service, llm, app, response, requestedModel(r), timestamp)
}

// buildChatRecordFor is buildChatRecord without a request: requested is the
// model the caller asked for (the fallback name and price when the response
// names none, or an unpriced one). Usage recorded after the request that
// produced it has gone, such as an async batch's results, is built here.
// A response implementing models.IPriceAdjustedResponse has its cost scaled
// by its multiplier.
func buildChatRecordFor(service services.ServiceInterface, llm *models.LLM, app *models.App, response models.ITokenResponse, requested string, timestamp time.Time) *models.LLMChatRecord {
	var pt, rt, choices, tools, cacheWriteTokens, cacheWrite1hTokens, cacheReadTokens int
	// Get model from response, fallback to the requested model if not available
	model := ""
	if response != nil {
		model = response.GetModel()
	}
	if model == "" {
		model = requested
	}

	if response != nil {
		pt = response.GetPromptTokens()
		rt = response.GetResponseTokens()
		choices = response.GetChoiceCount()
		tools = response.GetToolCount()
		cacheWriteTokens = response.GetCacheWritePromptTokens()
		cacheReadTokens = response.GetCacheReadPromptTokens()
		cacheWrite1hTokens = models.CacheWrite1hPromptTokens(response)
	}

	// Get pricing information
	var cpt, cpit, cacheWritePT, cacheWrite1hPT, cacheReadPT float64
	var currency string = "USD" // Default currency if no price found
	price, err := priceForExchange(service, model, requested, string(llm.Vendor))
	if err == nil && price != nil { // Check price != nil to avoid nil dereference
		cpt = price.CPT
		cpit = price.CPIT
		cacheWritePT = price.CacheWritePT
		cacheWrite1hPT = price.CacheWrite1hPT
		cacheReadPT = price.CacheReadPT
		currency = price.Currency
		// Bedrock reports no model, so the record would be named by the
		// identifier the client sent. When that was priced under the model
		// it names (vendorPricingAlias), name the record by the priced
		// model: requested_model keeps what the client sent, and the same
		// model reads the same in analytics however it was addressed.
		if llm.Vendor == models.BEDROCK && !unpriced(price) && price.ModelName != "" &&
			price.ModelName != model && price.ModelName != requested {
			model = price.ModelName
		}
	} else {
		log.Printf("Price not found for model: %s, vendor: %s", model, llm.Vendor)
	}
	if (price == nil || unpriced(price)) && pt+rt+cacheWriteTokens+cacheReadTokens > 0 {
		noteUnpricedUsage(service, llm, app, model)
	}

	// Subtract cached tokens from prompt tokens for vendors whose prompt token
	// count already includes them, so the cache tokens are not counted twice in
	// TotalTokens or in the cost below: Google's promptTokenCount includes
	// cachedContentTokenCount, and OpenAI's prompt_tokens includes
	// prompt_tokens_details.cached_tokens (and cache_write_tokens).
	pt = models.PromptTokensExcludingCache(string(llm.Vendor), pt, cacheWriteTokens, cacheReadTokens)

	// Use actual timestamp for the record, not budget start dates
	rec := &models.LLMChatRecord{
		LLMID:                    llm.ID,
		Name:                     model, // Set the model name from the response
		Vendor:                   string(llm.Vendor),
		PromptTokens:             pt,
		ResponseTokens:           rt,
		CacheWritePromptTokens:   cacheWriteTokens,
		CacheWrite1hPromptTokens: cacheWrite1hTokens,
		CacheReadPromptTokens:    cacheReadTokens,
		TotalTokens:              pt + rt + cacheWriteTokens + cacheReadTokens,
		TimeStamp:                timestamp,
		Choices:                  choices,
		ToolCalls:                tools,
		AppID:                    app.ID,
		UserID:                   app.UserID,
		// An unset (zero) cache price bills those tokens at the input price,
		// an unset 1 hour price at the cache write price.
		Cost: models.ChatRecordCostTTL(string(llm.Vendor), cpt, cpit, cacheWritePT, cacheWrite1hPT, cacheReadPT,
			pt, rt, cacheWriteTokens, cacheWrite1hTokens, cacheReadTokens),
		Currency:        currency, // Set the currency (defaults to USD if no price found)
		InteractionType: models.ProxyInteraction,
		RequestedModel:  requested,
	}
	if response != nil {
		rec.ReasoningTokens = models.ReasoningTokens(response)
	}
	multiplier := 1.0
	if pa, ok := response.(models.IPriceAdjustedResponse); ok {
		// The LLM's per-tier override (negotiated pricing) wins over the
		// vendor's multiplier.
		multiplier = llm.PriceMultipliers.Multiplier(pa.ServiceTier(), pa.PriceMultiplier())
		rec.Cost *= multiplier
		rec.ServiceTier = pa.ServiceTier()
	}
	rec.PriceMultiplier = &multiplier
	if dr, ok := response.(models.IDecisionResponse); ok {
		rec.RequestKind = models.DecisionRequest
		rec.DecisionQuestions = dr.GetDecisionQuestions()
		rec.DecisionRefusals = dr.GetDecisionRefusals()
	}
	return rec
}

// requestedModel is the model the caller asked for, as the model validation
// middleware read it from the request.
func requestedModel(r *http.Request) string {
	if r == nil {
		return ""
	}
	m, _ := r.Context().Value("model_name").(string)
	return m
}

// priceForExchange prices an exchange by the model the vendor reported and,
// when that model has no price, by the model the caller asked for. Vendors
// answer an alias with the model it resolved to (TypeSafe's jev-latest comes
// back as jev-1.13.0; OpenAI dates its snapshots), and an admin prices the
// name they configured. Without the fallback such calls were recorded at
// zero cost and never reached a budget. A miss is a zero price on both the
// Studio and the edge side (Studio stores one), so "no price" is all rates
// zero. A Bedrock exchange with no price under either name is priced by the
// model its identifier names (vendorPricingAlias).
func priceForExchange(service services.ServiceInterface, reported, requested, vendor string) (*models.ModelPrice, error) {
	price, err := service.GetModelPriceByModelNameAndVendor(reported, vendor)
	if err == nil && price != nil && !unpriced(price) {
		return price, nil
	}
	if requested != "" && requested != reported {
		fallback, ferr := service.GetModelPriceByModelNameAndVendor(requested, vendor)
		if ferr == nil && fallback != nil && !unpriced(fallback) {
			return fallback, nil
		}
	}
	if alias := vendorPricingAlias(service, reported, requested, vendor); alias != nil {
		return alias, nil
	}
	return price, err
}

// vendorPricingAlias prices an exchange neither of whose names has a price
// by another name the vendor gives the same model. Bedrock addresses one
// model by its id, by a cross-region inference-profile id and by ARN, and an
// admin prices one of them: without this a call by ARN was recorded at zero
// cost and never reached a budget. The names are derived from the identifier
// alone (bedrockVendor.PricingModelIDs); an identifier that names no model
// has none and stays unpriced. nil when no such name has a price.
func vendorPricingAlias(service services.ServiceInterface, reported, requested, vendor string) *models.ModelPrice {
	if vendor != string(models.BEDROCK) {
		return nil
	}
	names := []string{reported}
	if requested != "" && requested != reported {
		names = append(names, requested)
	}
	for _, name := range names {
		for _, id := range bedrockVendor.PricingModelIDs(name) {
			if p, err := service.GetModelPriceByModelNameAndVendor(id, vendor); err == nil && p != nil && !unpriced(p) {
				return p
			}
		}
	}
	return nil
}

func unpriced(p *models.ModelPrice) bool {
	return p.CPT == 0 && p.CPIT == 0 && p.CacheWritePT == 0 && p.CacheWrite1hPT == 0 && p.CacheReadPT == 0
}

// serviceTierOf is the vendor service tier an analysed response was billed
// at, when it says ("" for list-price traffic).
func serviceTierOf(response models.ITokenResponse) string {
	if pa, ok := response.(models.IPriceAdjustedResponse); ok {
		return pa.ServiceTier()
	}
	return ""
}

// requestKindOf is the request kind an analysed response belongs to.
func requestKindOf(response models.ITokenResponse) models.RequestKind {
	if _, ok := response.(models.IDecisionResponse); ok {
		return models.DecisionRequest
	}
	return models.GenerativeRequest
}

// applyDecisionRequest recounts a decision response's questions against the
// request that produced it: System One responses leave unanswered questions
// out, so only the request says how many were asked.
func applyDecisionRequest(response models.ITokenResponse, reqBody []byte, r *http.Request) {
	dr, ok := response.(*responses.DecisionResponse)
	if !ok || len(reqBody) == 0 {
		return
	}
	format, ok := decisions.FormatForPath(r.URL.Path)
	if !ok {
		return
	}
	dr.ApplyRequest(reqBody, format)
}

// afterChatRecord runs what follows a recorded chat record: the
// time-per-output-token metric and the budget analysis.
func afterChatRecord(service services.ServiceInterface, llm *models.LLM, app *models.App, rec *models.LLMChatRecord, ctx context.Context, r *http.Request, timestamp time.Time) {
	// time-per-output-token needs both the streaming landmarks and the completion
	// token count, and this is the only point where both are in hand: the
	// request's duration (to now) less its time to first token, the caller's
	// (stream_timing.go), over the tokens after the first. A non-streaming
	// request has no first token, which correctly skips the metric.
	if first := streamTimingFrom(r.Context()).landmarks().CallerFirstToken; !first.IsZero() {
		metrics.ObserveTimePerOutputToken(ctx, string(llm.Vendor), rec.Name, timestamp.Sub(first).Seconds(), rec.ResponseTokens)
	}
	// time.Sleep(200 * time.Millisecond) // Removed: Unreliable fixed sleep. Test should handle waiting.

	analyzeBudget(r.Context(), budgetServiceOf(service), llm, app, rec)
}

// budgetServiceOf returns the budget service behind service, or nil.
func budgetServiceOf(service services.ServiceInterface) services.BudgetServiceInterface {
	if s, ok := service.(*services.Service); ok && s.Budget != nil {
		return s.Budget
	}
	if budgetService, ok := service.(interface {
		GetBudgetService() services.BudgetService
	}); ok {
		if bs := budgetService.GetBudgetService(); bs != nil {
			return bs
		}
	}
	return nil
}

// analyzeBudget runs what follows a recorded chat record on the budget side:
// the request's tokens go to the rate limit token rules it was checked
// against (ctx is the request's), its cost into the budget service's running
// totals (so the next CheckBudget counts it without waiting for the analytics
// write to reach the database), then the threshold analysis runs. rec may be
// nil.
func analyzeBudget(ctx context.Context, bs services.BudgetServiceInterface, llm *models.LLM, app *models.App, rec *models.LLMChatRecord) {
	countRateLimitTokens(ctx, rec)
	if bs == nil {
		return
	}
	if sr, ok := bs.(budget.SpendRecorder); ok && rec != nil && rec.Cost > 0 {
		sr.RecordSpend(app, llm, rec.Cost/10000)
	}
	bs.AnalyzeBudgetUsage(app, llm)
}

// bodyDecoders are the content encodings the gateway can read.
var bodyDecoders = map[string]func(io.Reader) (io.Reader, error){
	"identity": func(r io.Reader) (io.Reader, error) { return r, nil },
	"gzip": func(r io.Reader) (io.Reader, error) {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("failed to create gzip reader: %w", err)
		}
		return gz, nil
	},
	"br":     func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil },
	"brotli": func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil },
}

func decompressResponseBody(data []byte, contentEncoding string) ([]byte, error) {
	return decompressUpTo(data, contentEncoding, int(DefaultMaxResponseBytes))
}

// decompressUpTo decodes data, or fails with errAnswerTooLarge when that is
// larger than limit. Data without an encoding is returned as it is.
func decompressUpTo(data []byte, contentEncoding string, limit int) ([]byte, error) {
	plain, rest, err := decodeUpTo(data, contentEncoding, limit)
	if rest != nil {
		return nil, errAnswerTooLarge
	}
	return plain, err
}

// decodeUpTo is decompressUpTo, but of data larger than limit it returns the
// start, and rest to read on from there.
func decodeUpTo(data []byte, contentEncoding string, limit int) (plain []byte, rest io.Reader, err error) {
	encoding := strings.ToLower(contentEncoding)
	if len(data) == 0 || encoding == "" || encoding == "identity" {
		return data, nil, nil
	}
	open := bodyDecoders[encoding]
	if open == nil {
		return nil, nil, fmt.Errorf("decompression is not supported for %s", contentEncoding)
	}
	reader, err := open(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	plain, err = io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	switch {
	case err != nil && encoding == "gzip":
		return nil, nil, fmt.Errorf("failed to decompress gzip data: %w", err)
	case err != nil:
		return nil, nil, fmt.Errorf("failed to decompress brotli data: %w", err)
	case len(plain) > limit:
		return plain, reader, nil
	}
	return plain, nil, nil
}

// acceptReadable leaves an Accept-Encoding that names only encodings the
// gateway can read as it is. Any other becomes gzip when the caller accepts
// that, else it is dropped: the transport then asks for gzip and decodes it.
func acceptReadable(h http.Header) {
	readable, accepts := true, map[string]bool{}
	for _, part := range strings.Split(strings.Join(h.Values("Accept-Encoding"), ","), ",") {
		name, weight, _ := strings.Cut(strings.ToLower(part), ";")
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimPrefix(strings.ReplaceAll(weight, " ", ""), "q="), 64)
		accepts[name] = err != nil || q > 0
		readable = readable && bodyDecoders[name] != nil
	}
	if readable {
		return
	}
	h.Del("Accept-Encoding")
	if gz, named := accepts["gzip"]; gz || !named && accepts["*"] {
		h.Set("Accept-Encoding", "gzip")
	}
}
