package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

var (
	// Legacy variables kept for backwards compatibility
	recStarted bool
	recMutex   sync.RWMutex
)

// stampIdentity records on a proxy log and chat record who the request was
// for and the agent that made it, and the rest of its identity (contract
// section 9, models.AnalyticsIdentity), and on the proxy log the identity
// context (authidentity.Identity, put on the context by the credential
// validator). Values a writer already set are kept; a proxy log that
// carries an identity context with no stored fields (the hub ingesting an
// edge's) gets them from it, and its chat record gets the log's.
// on_behalf_of and acting_agent are stored bounded (BoundTraceIdentity).
func stampIdentity(ctx context.Context, log *models.ProxyLog, rec *models.LLMChatRecord) {
	if id := authidentity.From(ctx); id != nil {
		if log != nil && log.Identity == nil {
			ic := id.IdentityContext
			log.Identity = &ic
		}
		if log != nil {
			if log.OnBehalfOf == "" {
				log.OnBehalfOf = id.OnBehalfOf()
			}
			if log.ActingAgent == "" {
				log.ActingAgent = id.ActingAgent()
			}
		}
		if rec != nil {
			if rec.OnBehalfOf == "" {
				rec.OnBehalfOf = id.OnBehalfOf()
			}
			if rec.ActingAgent == "" {
				rec.ActingAgent = id.ActingAgent()
			}
			if log == nil && !rec.AnalyticsIdentity.Recorded() {
				rec.AnalyticsIdentity = models.NewAnalyticsIdentity(&id.IdentityContext)
			}
			if log == nil && rec.Identity == nil {
				ic := id.IdentityContext
				rec.Identity = &ic
			}
		}
	}
	if log != nil {
		if !log.AnalyticsIdentity.Recorded() && log.Identity != nil {
			log.AnalyticsIdentity = models.NewAnalyticsIdentity(log.Identity)
		}
		log.OnBehalfOf = models.BoundTraceIdentity(log.OnBehalfOf)
		log.ActingAgent = models.BoundTraceIdentity(log.ActingAgent)
	}
	if rec != nil {
		if !rec.AnalyticsIdentity.Recorded() && log != nil {
			rec.AnalyticsIdentity = log.AnalyticsIdentity
		}
		rec.OnBehalfOf = models.BoundTraceIdentity(rec.OnBehalfOf)
		rec.ActingAgent = models.BoundTraceIdentity(rec.ActingAgent)
		if log != nil {
			stampAgentCall(ctx, rec)
			if ref, ok := vcsref.From(ctx); ok {
				rec.VCS = ref
			}
		}
	}
}

// stampAgentCall records on a proxied call's chat record where the call sits
// in its coding agent's session (agentident.Call), whether its project expects
// its agent type (agentident.MismatchFrom), and the policy checksum the
// identity carries. A guardrail judge's call has no proxy log and is not
// the agent's own, so it is not stamped.
func stampAgentCall(ctx context.Context, rec *models.LLMChatRecord) {
	id := authidentity.From(ctx)
	if id == nil {
		return
	}
	if p := id.ManagedPolicy; p != nil && p.ID != "" {
		rec.ManagedPolicyChecksum = models.BoundPolicyChecksum(p.Checksum)
	}
	if client, ok := agentident.ClientFrom(ctx); ok && (id.AgentType == nil || id.AgentType.ID == "") {
		rec.Client = client.String()
	}
	if flag := models.AgentTypeMismatch(agentident.MismatchFrom(ctx)); flag.Known() {
		rec.AgentTypeMismatch = flag
	}
	call := agentident.CallFrom(ctx)
	if id.SessionID != "" {
		rec.SessionBinding = models.WorkUnitAsserted // X-Tyk-Session-Id
		if call != nil && call.SessionID == id.SessionID {
			rec.SessionBinding = models.WorkUnitInferred
		}
	}
	if call == nil {
		return
	}
	rec.TurnID = models.BoundTraceIdentity(call.TurnID)
	rec.ParentSessionID = models.BoundTraceIdentity(call.ParentSessionID)
	rec.RequestClass = models.RequestClass(call.RequestClass)
	rec.Autonomy = models.Autonomy(call.Autonomy)
}

// stampToolCallIdentity records on a tool call record the calling request's
// App and identity (contract section 9), from the request context; nothing
// for a call with no authenticated gateway request (chat).
func stampToolCallIdentity(ctx context.Context, rec *models.ToolCallRecord) {
	id := authidentity.From(ctx)
	if id == nil || rec == nil {
		return
	}
	if id.AppID != 0 {
		appID := id.AppID
		rec.AppID = &appID
	}
	rec.OnBehalfOf = models.BoundTraceIdentity(id.OnBehalfOf())
	rec.ActingAgent = models.BoundTraceIdentity(id.ActingAgent())
	rec.AnalyticsIdentity = models.NewAnalyticsIdentity(&id.IdentityContext)
}

// stampTrace links a proxy log and its chat record to their agent tracing
// span: the logical call's gateway span id, shared by every failover rung of an
// /ai/ call. The log also gets the trace, when the client declared it. Nothing
// happens (and nothing is allocated) while tracing is off.
func stampTrace(ctx context.Context, log *models.ProxyLog, rec *models.LLMChatRecord) {
	if log == nil {
		return
	}
	if log.TraceSpanID == "" {
		if r := agenttrace.From(ctx); r != nil {
			log.TraceSpanID = r.LogicalSpanID().String()
			log.TraceID = r.DeclaredTraceID().String()
		}
	}
	if rec != nil && rec.TraceSpanID == "" {
		rec.TraceSpanID = log.TraceSpanID
	}
}

// stampRequestIDs records on a proxy log the gateway's request id and the
// caller's (pkg/requestid), from the request context. Values a writer
// already set are kept (the hub sets an edge's from the pulse).
func stampRequestIDs(ctx context.Context, log *models.ProxyLog) {
	if log == nil {
		return
	}
	if log.RequestID == "" {
		log.RequestID = requestid.FromContext(ctx)
	}
	if log.ClientRequestID == "" {
		log.ClientRequestID = requestid.ClientFromContext(ctx)
	}
}

// stampStudioSource marks a record written by Studio itself (embedded
// gateway, chat, guardrail judge runs); edge ingestion sets
// models.RecordSourceEdge before it gets here.
func stampStudioSource(rec *models.LLMChatRecord) {
	if rec != nil && rec.Source == "" {
		rec.Source = models.RecordSourceStudio
	}
}

func RecordProxyLog(ctx context.Context, log *models.ProxyLog) {
	stampIdentity(ctx, log, nil)
	stampTrace(ctx, log, nil)
	stampRequestIDs(ctx, log)
	log.MarkBlock()

	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordProxyLog(ctx, log)
	}

	recordProxyLogMetrics(ctx, log)
}

// RecordExchange records a proxied request's proxy log together with its chat
// record (nil when the response yielded no usage). A handler that implements
// ExchangeRecorder gets both in one call; any other handler gets
// RecordProxyLog followed by RecordChatRecord, as before.
func RecordExchange(ctx context.Context, log *models.ProxyLog, rec *models.LLMChatRecord) {
	stampIdentity(ctx, log, rec)
	stampTrace(ctx, log, rec)
	stampRequestIDs(ctx, log)
	// Proxy paths that drop the body (dont_log_bodies) mark it first; any
	// other writer is marked from the body it hands over.
	log.MarkBlock()
	if rec != nil {
		// The spend record links to its proxy log by the gateway request id.
		if rec.RequestID == "" && log != nil {
			rec.RequestID = log.RequestID
		}
		stampStudioSource(rec)
	}

	// The proxy paths build chat records without a latency; the gateway put
	// the request's start on the context (WithRequestStart).
	if rec != nil && rec.TotalTimeMS == 0 {
		if ms, ok := RequestLatencyMS(ctx, rec.TimeStamp); ok {
			rec.TotalTimeMS = ms
		}
	}

	// Metrics read the records before they are handed off: a handler writes
	// them asynchronously, and GORM sets columns with a default (request_kind)
	// on the struct while it inserts, so reading after the hand-off races.
	recordProxyLogMetrics(ctx, log)
	if rec != nil {
		recordChatRecordMetrics(ctx, rec)
	}

	h, release := handlerFor(ctx)
	defer release()

	if er, ok := h.(ExchangeRecorder); ok {
		er.RecordExchange(ctx, log, rec)
	} else if h != nil {
		h.RecordProxyLog(ctx, log)
		if rec != nil {
			h.RecordChatRecord(ctx, rec)
		}
	}
}

func recordProxyLogMetrics(ctx context.Context, log *models.ProxyLog) {
	metrics.RecordRequest(ctx,
		fmt.Sprintf("%d", log.AppID),
		log.Vendor,
		log.ModelName,
		log.ResponseCode,
	)
}

func RecordToolCall(ctx context.Context, name string, t time.Time, execTime int, toolID uint) {
	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordToolCall(ctx, name, t, execTime, toolID)
	}

	// The metric's app_id is the calling App (it used to be given the tool
	// id); empty when the context carries no App (an edge's pulse on the hub).
	appID := ""
	if app, ok := ctx.Value("app").(*models.App); ok && app != nil {
		appID = fmt.Sprintf("%d", app.ID)
	}
	metrics.RecordToolCall(ctx, name, appID)
	metrics.ObserveToolDuration(ctx, name, float64(execTime)/1000.0)
}

// RecordMCPCalls records MCP calls a Tyk Gateway proxied, as ingested from
// Tyk Pump. It returns ErrRecorderBusy when the handler could not take the
// batch, so the sender retries it. With no handler, or one that does not
// record MCP calls (MCPCallRecorder), there is nothing to record into and a
// retry would never succeed: the batch is dropped (logged once).
func RecordMCPCalls(ctx context.Context, records []models.MCPCallRecord) error {
	if len(records) == 0 {
		return nil
	}

	h, release := handlerFor(ctx)
	defer release()

	if r, ok := h.(MCPCallRecorder); ok {
		return r.RecordMCPCalls(ctx, records)
	}
	noMCPRecorderOnce.Do(func() {
		logger.Warnf("The analytics handler does not record MCP calls (%T); Tyk MCP analytics are dropped", h)
	})
	return nil
}

var noMCPRecorderOnce sync.Once

func RecordContentMessage(
	mc *llms.MessageContent,
	cr *llms.ContentResponse,
	vendor models.Vendor,
	name, chatID string,
	timeMs int, userID, appID, llmID uint,
	t time.Time,
	svc services.ServiceInterface,
	dontLogBodies bool,
) {
	RecordProjectContentMessage(mc, cr, vendor, name, chatID, timeMs, userID, appID, llmID, t, svc, dontLogBodies, nil)
}

// RecordProjectContentMessage is RecordContentMessage for a chat session
// charged to a project (DESIGN D14): the record carries projectID, and the
// writer's stamper adds its budget code. nil is no project.
func RecordProjectContentMessage(
	mc *llms.MessageContent,
	cr *llms.ContentResponse,
	vendor models.Vendor,
	name, chatID string,
	timeMs int, userID, appID, llmID uint,
	t time.Time,
	svc services.ServiceInterface,
	dontLogBodies bool,
	projectID *uint,
) {
	handlerMu.RLock()
	defer handlerMu.RUnlock()
	// Check if analytics handler is available
	if globalHandler == nil {
		return
	}

	rec := &models.LLMChatRecord{}

	promptTokens := 0
	responseTokens := 0
	toolCalls := 0

	// Usage belongs to the response, not to a choice: the langchaingo providers
	// copy the response's full usage onto every choice (Anthropic returns one
	// choice per content block, OpenAI and Google one per candidate). Read it
	// once, from the first choice that carries it, as the translator does
	// (proxy extractTokenUsageFromContentResponse).
	var usageInfo map[string]any
	responseParts := []string{}
	for _, c := range cr.Choices {
		toolCalls += len(c.ToolCalls)
		if usageInfo == nil {
			if _, pt, rt := switches.GetTokenCounts(c, vendor); pt+rt > 0 {
				promptTokens, responseTokens = pt, rt
				usageInfo = c.GenerationInfo
			}
		}

		if c.Content != "" {
			responseParts = append(responseParts, c.Content)
		}
	}

	promptParts := []string{}
	for _, p := range mc.Parts {
		tp, ok := p.(llms.TextContent)
		if !ok {
			continue
		}

		if tp.Text != "" {
			promptParts = append(promptParts, tp.Text)
		}
	}

	prompt := strings.Join(promptParts, "\n")

	price, err := svc.GetModelPriceByModelNameAndVendor(name, string(vendor))
	if err != nil || price == nil {
		price = &models.ModelPrice{
			CPT:       0.0,
			CPIT:      0.0,
			ModelName: name,
			Vendor:    string(vendor),
			Currency:  "USD",
		}
	}

	// Get cache token information from the response if available. Value types
	// differ by provider (Google's are int32), and OpenAI reports its cached
	// prompt tokens as PromptCachedTokens and PromptCacheWriteTokens.
	if usageInfo == nil && len(cr.Choices) > 0 {
		usageInfo = cr.Choices[0].GenerationInfo
	}
	if usageInfo != nil {
		info := usageInfo
		logger.Log.Debug().Interface("keys", info).Msg("GenerationInfo keys")

		rec.CacheWritePromptTokens = generationInfoInt(info, "CacheCreationInputTokens")
		rec.CacheReadPromptTokens = generationInfoInt(info, "CacheReadInputTokens")
		if rec.CacheReadPromptTokens == 0 && vendor == models.OPENAI {
			rec.CacheReadPromptTokens = generationInfoInt(info, "PromptCachedTokens")
		}
		if rec.CacheWritePromptTokens == 0 && vendor == models.OPENAI {
			rec.CacheWritePromptTokens = generationInfoInt(info, "PromptCacheWriteTokens")
		}
	}

	// Same accounting as the proxy path (proxy.buildChatRecordFor): carve the
	// cache tokens out of the prompt count where the vendor includes them.
	promptTokens = models.PromptTokensExcludingCache(string(vendor), promptTokens, rec.CacheWritePromptTokens, rec.CacheReadPromptTokens)

	rec.Choices = len(cr.Choices)
	// Use provided model name if available, fallback to price model name
	if name != "" {
		rec.Name = name
	} else {
		rec.Name = price.ModelName
	}
	rec.Vendor = string(vendor)
	rec.TotalTimeMS = timeMs
	rec.PromptTokens = promptTokens
	rec.ResponseTokens = responseTokens
	rec.TotalTokens = promptTokens + responseTokens + rec.CacheWritePromptTokens + rec.CacheReadPromptTokens
	rec.TimeStamp = t
	rec.UserID = userID
	rec.ToolCalls = toolCalls
	rec.ChatID = chatID
	rec.AppID = appID
	// An unset (zero) cache price bills those tokens at the input price.
	rec.Cost = models.ChatRecordCost(string(vendor), price.CPT, price.CPIT, price.CacheWritePT, price.CacheReadPT,
		promptTokens, responseTokens, rec.CacheWritePromptTokens, rec.CacheReadPromptTokens)
	rec.Currency = price.Currency
	rec.InteractionType = models.ChatInteraction
	rec.LLMID = llmID
	if projectID != nil {
		pid := *projectID
		rec.ProjectID = &pid
	}

	chatLog := &models.LLMChatLogEntry{}
	chatLog.Name = name
	chatLog.Vendor = string(vendor)
	chatLog.TimeStamp = t
	chatLog.Tokens = promptTokens
	chatLog.UserID = userID
	chatLog.ChatID = chatID

	if !dontLogBodies {
		chatLog.Prompt = prompt
		chatLog.Response = strings.Join(responseParts, "\n")
	}

	// No HTTP request context available in chat session path
	RecordChatRecord(context.Background(), rec)
	RecordChatLogEntry(context.Background(), chatLog)
}

// generationInfoInt reads a token count from a langchaingo GenerationInfo map,
// whatever integer or float type the provider stored it as; 0 when absent.
func generationInfoInt(info map[string]any, key string) int {
	switch v := info[key].(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func RecordChatRecord(ctx context.Context, record *models.LLMChatRecord) {
	stampIdentity(ctx, nil, record)
	stampStudioSource(record)

	// Before the hand-off; see RecordExchange.
	recordChatRecordMetrics(ctx, record)

	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordChatRecord(ctx, record)
	}
}

func recordChatRecordMetrics(ctx context.Context, record *models.LLMChatRecord) {
	appID := fmt.Sprintf("%d", record.AppID)
	metrics.RecordTokens(ctx, record.Vendor, record.Name, "prompt", record.PromptTokens)
	metrics.RecordTokens(ctx, record.Vendor, record.Name, "completion", record.ResponseTokens)
	metrics.RecordTokens(ctx, record.Vendor, record.Name, "cache_read", record.CacheReadPromptTokens)
	metrics.RecordTokens(ctx, record.Vendor, record.Name, "cache_write", record.CacheWritePromptTokens)
	metrics.RecordCost(ctx, record.Vendor, record.Name, appID, record.Cost)
	recordAgentTokenMetrics(ctx, record)
	// Only a call the model answered or refused adds series: a failed call
	// (possibly naming a model the caller invented) counts nothing, so the
	// model label comes from the vendor's own response.
	if record.RequestKind == models.DecisionRequest && record.Choices+record.DecisionRefusals > 0 {
		metrics.RecordDecisionQuestions(ctx, record.Vendor, record.Name, record.Choices, record.DecisionRefusals)
	}
}

// recordAgentTokenMetrics counts the tokens of a call with an agent type. The
// label is not verified: a client that declares a built-in type is counted
// under it. The analytics records keep every type's own id and source. A
// guardrail judge's call has the agent type of the request it judged, but is
// not the agent's own.
func recordAgentTokenMetrics(ctx context.Context, record *models.LLMChatRecord) {
	if record.InteractionType.OwnCall() {
		return
	}
	for _, n := range [...]struct {
		tokenType string
		count     int
	}{
		{"prompt", record.PromptTokens}, {"completion", record.ResponseTokens},
		{"cache_read", record.CacheReadPromptTokens}, {"cache_write", record.CacheWritePromptTokens},
	} {
		metrics.RecordAgentTokens(ctx, record.AgentTypeID, string(record.RequestClass), record.Vendor, n.tokenType, n.count)
	}
}

func RecordChatLogEntry(ctx context.Context, log *models.LLMChatLogEntry) {
	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordChatLogEntry(ctx, log)
	}
}

// RecordComplianceEvents records filter script compliance events asynchronously
func RecordComplianceEvents(ctx context.Context, events []*models.ComplianceEvent) {
	if len(events) == 0 {
		return
	}
	// The portal shows an App's owners the events marked for them: on the
	// hub this covers events recorded here and those an edge sent.
	for _, e := range events {
		if e != nil && !e.OwnerVisible && strings.Contains(e.Metadata, `"owner_visible":true`) {
			var m map[string]any
			if json.Unmarshal([]byte(e.Metadata), &m) == nil {
				e.OwnerVisible, _ = m["owner_visible"].(bool)
			}
		}
	}

	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordComplianceEvents(ctx, events)
	}

	for _, event := range events {
		metrics.RecordComplianceEvent(ctx, event.EventType, event.Severity, event.FilterName)
	}
}

// RecordChatRecordsBatch records multiple chat records in a batch for improved performance
func RecordChatRecordsBatch(ctx context.Context, records []*models.LLMChatRecord) {
	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordChatRecordsBatch(ctx, records)
	}
}

// RecordProxyLogsBatch records multiple proxy logs in a batch for improved performance
func RecordProxyLogsBatch(ctx context.Context, logs []*models.ProxyLog) {
	h, release := handlerFor(ctx)
	defer release()

	if h != nil {
		h.RecordProxyLogsBatch(ctx, logs)
	}
}

// InitDefault initializes the default database analytics handler
func InitDefault(ctx context.Context, db *gorm.DB, opts ...Option) {
	handlerMu.Lock()
	defer handlerMu.Unlock()

	if globalHandler == nil {
		globalHandler = NewDatabaseHandler(ctx, db, opts...)
	}
}

// Init initializes analytics with default database handler (for backward compatibility)
func Init(ctx context.Context, db *gorm.DB) {
	InitDefault(ctx, db)
}

// StartRecording is deprecated, use InitDefault instead
func StartRecording(ctx context.Context, db *gorm.DB, opts ...Option) {
	// Just delegate to the new interface-based system
	InitDefault(ctx, db, opts...)

	// Set the legacy flag for any code that checks it
	recMutex.Lock()
	recStarted = true
	recMutex.Unlock()

	// Wait for context cancellation to reset the flag
	go func() {
		<-ctx.Done()
		recMutex.Lock()
		recStarted = false
		recMutex.Unlock()
	}()
}
