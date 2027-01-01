package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/googleai"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

// A Bedrock rung of the failover waterfall is a translator, as every other
// vendor's is: the AWS SDK client it calls is pointed at the proxy's own
// /llm/call/{slug} (newBedrockLoopbackClient), and the inner hop does the
// rest (the authentication hand-off, plugins, budget, filters, signing,
// response hooks, analytics) against the native Converse body. What fails
// before a byte is written (the request, the inner hop's refusal, the
// Converse call) is returned as an attemptFailure the loop can act on; only
// a successful call is turned into a response and written.

// translateConverse is bedrockConverseInput for one attempt, in its
// aistudio.translate span.
func translateConverse(r *http.Request, a llmAttempt, req *ChatCompletionRequest) (*bedrockruntime.ConverseInput, attemptFailure) {
	translate := startTranslate(r.Context(), translateFromOpenAI, a.conf)
	input, fail := bedrockConverseInput(a.conf, req, a.model)
	endTranslate(translate, fail.err != nil)
	return input, fail
}

// bedrockConverseInput builds the Converse request for model.
func bedrockConverseInput(conf *models.LLM, req *ChatCompletionRequest, model string) (*bedrockruntime.ConverseInput, attemptFailure) {
	// Determine model ID
	modelID := bedrockVendor.GetModelID(conf, model)
	if modelID == "" {
		return nil, attemptFailure{err: fmt.Errorf("model ID is required"), status: http.StatusBadRequest, hasStatus: true}
	}

	// Convert OpenAI messages to Converse format
	chatMessages := openAIMessagesToChatMessages(req.Messages)
	converseMsgs, systemBlocks := bedrockVendor.ConvertChatMessagesToConverse(chatMessages)

	// Build inference config
	temperature, topP := samplingFor(modelID, req.Temperature, req.TopP)
	inferenceConfig := bedrockVendor.BuildInferenceConfig(req.OutputTokenLimit(), temperature, topP, req.Stop)

	// Build tool config, with the caller's tool_choice (it used to be dropped).
	var toolConfig *types.ToolConfiguration
	if len(req.Tools) > 0 {
		choice, err := llms.ResolveToolChoice(req.ToolChoice)
		if err != nil {
			return nil, attemptFailure{err: err, status: http.StatusBadRequest, hasStatus: true}
		}
		// Converse cannot be told to call no tool. Sending no tools has that
		// effect, so "none" does that. The one case it cannot cover is a
		// conversation that already holds tool calls: Bedrock refuses those
		// without the tool configuration, and agent frameworks send exactly
		// that ("none" on the turn that should only summarise). There the
		// tools are sent and "none" is not enforced, as before this change,
		// rather than refusing a request that used to work.
		if choice.Mode != llms.ToolChoiceNone || req.hasToolHistory() {
			toolConfig = bedrockVendor.BuildToolConfig(openAIToolsToToolDefs(req.Tools))
			if toolConfig != nil {
				switch choice.Mode {
				case llms.ToolChoiceAuto:
					toolConfig.ToolChoice = bedrockVendor.ToolChoiceAuto()
				case llms.ToolChoiceRequired:
					toolConfig.ToolChoice = bedrockVendor.ToolChoiceAny()
				case llms.ToolChoiceFunction:
					toolConfig.ToolChoice = bedrockVendor.ToolChoiceTool(choice.Name)
				}
			}
		}
	}

	return &bedrockruntime.ConverseInput{
		ModelId:         aws.String(modelID),
		Messages:        converseMsgs,
		System:          systemBlocks,
		InferenceConfig: inferenceConfig,
		ToolConfig:      toolConfig,
	}, attemptFailure{}
}

// bedrockChatCompletionAttempt runs one non-streaming Bedrock rung of the
// waterfall for the /ai/v1/chat/completions endpoint, translating OpenAI
// format <-> Converse API format over the loopback. Nothing is written: on
// success the caller writes the returned body, with the inner hop's plugin
// headers from relay.
func (p *Proxy) bedrockChatCompletionAttempt(ctx context.Context, r *http.Request, a llmAttempt, req *ChatCompletionRequest) (body []byte, relay *loopbackRelay, failure attemptFailure) {
	input, fail := translateConverse(r, a, req)
	if fail.err != nil {
		return nil, nil, fail
	}

	relay = &loopbackRelay{}
	output, err := p.newBedrockLoopbackClient(r, a).Converse(bedrockLoopbackContext(ctx, r, relay), input)
	if err != nil {
		// The inner hop's refusal (a policy or budget block, the vendor's
		// own error) when the relay could read it, else the status the SDK
		// read: "no such model" is not a retryable server fault.
		return nil, relay, classifyBedrockError(fmt.Errorf("Bedrock Converse failed: %w", err), ctx).withLoopback(relay)
	}

	if output.StopReason == "" { // the conversion makes it "stop"
		return nil, relay, classifyBedrockError(noFinishReason(ctx, models.BEDROCK), ctx).withLoopback(relay)
	}

	// Convert Converse response to OpenAI format. The model echoed is the one
	// that answered.
	respBody, err := json.Marshal(converseOutputToOpenAI(output, relay.servedModel(a.model)))
	if err != nil {
		return nil, relay, attemptFailure{err: fmt.Errorf("failed to marshal response: %w", err), status: http.StatusInternalServerError, hasStatus: true}
	}
	return respBody, relay, attemptFailure{}
}

// bedrockStreamAttempt runs one streaming Bedrock rung for the
// /ai/v1/chat/completions endpoint with stream=true. It reports whether the
// response is committed to this rung: once a frame is out, the pump writes
// everything including [DONE]. A failure before that (the inner hop's refusal,
// or a stream that broke with nothing relayed) is returned with nothing
// written, so the loop can move on to the next rung; one after it has been
// written to the client and is returned for the caller's records. whole is the
// relay of a stream that came to its end, nil when it broke or was blocked.
// answer is the reply as the pump assembled it, for the agent tracing capture
// (nil with tracing off).
func (p *Proxy) bedrockStreamAttempt(
	attempt *streamAttempt,
	w http.ResponseWriter,
	flusher http.Flusher,
	r *http.Request,
	a llmAttempt,
	req *ChatCompletionRequest,
	completionID string,
	created int64,
) (committed bool, whole *loopbackRelay, answer []byte, failure attemptFailure) {
	converseInput, fail := translateConverse(r, a, req)
	if fail.err != nil {
		return false, nil, nil, fail
	}

	// Call ConverseStream
	input := &bedrockruntime.ConverseStreamInput{
		ModelId:         converseInput.ModelId,
		Messages:        converseInput.Messages,
		System:          converseInput.System,
		InferenceConfig: converseInput.InferenceConfig,
		ToolConfig:      converseInput.ToolConfig,
	}

	relay := &loopbackRelay{attempt: attempt}
	output, err := p.newBedrockLoopbackClient(r, a).ConverseStream(bedrockLoopbackContext(attempt, r, relay), input)
	if err != nil {
		// Nothing has been written yet, so the caller can still be given the
		// status the inner hop or Bedrock returned instead of a 200 whose
		// only frame says the request failed.
		return false, nil, nil, classifyBedrockError(fmt.Errorf("Bedrock ConverseStream failed: %w", err), attempt).withLoopback(relay)
	}

	stream := output.GetStream()
	if stream == nil {
		return false, nil, nil, attemptFailure{err: fmt.Errorf("Bedrock returned no stream"), status: http.StatusBadGateway}
	}
	defer stream.Close()

	committed, ended, answer, err := p.bedrockPumpStream(attempt, w, flusher, r, relay, stream, relay.servedModel(a.model), completionID, created)
	if err != nil {
		return committed, nil, nil, classifyBedrockError(fmt.Errorf("Bedrock ConverseStream failed: %w", err), attempt).withLoopback(relay)
	}
	if ended {
		whole = relay
	}
	return true, whole, answer, attemptFailure{}
}

// bedrockPumpStream re-encodes a Converse event stream as OpenAI SSE frames.
// servedModel is echoed on every chunk. The inner hop screened the stream; a
// block it ended the stream with (its trailer, read through relay) ends this
// one as on every other vendor's bridge, and ended is then false. A stream
// that broke, or stopped without messageStop, gives an error: the client has
// been told when something was written (committed), and nothing has been
// written otherwise. answer is the reply it relayed in the non-streamed shape
// while agent tracing is on, else nil.
func (p *Proxy) bedrockPumpStream(
	attempt *streamAttempt,
	w http.ResponseWriter,
	flusher http.Flusher,
	r *http.Request,
	relay *loopbackRelay,
	stream *bedrockruntime.ConverseStreamEventStream,
	servedModel string,
	completionID string,
	created int64,
) (committed, ended bool, answer []byte, err error) {
	var textBuffer strings.Builder
	var finishReason string
	var usage *CompletionUsage

	// Bedrock numbers every content block in one sequence, text and tool use
	// alike, but OpenAI's tool_calls[].index counts tool calls only - it is what
	// a client uses to reassemble argument fragments, so the two numberings have
	// to be mapped rather than passed through.
	toolCallIndexes := map[int32]int{}
	toolArgsSeen := map[int32]bool{}
	nextToolCallIndex := 0
	// The tool calls as relayed, for the tracing capture.
	var toolCalls []map[string]interface{}

	send := func(delta ChatCompletionDelta, finishReason *string, usage *CompletionUsage) {
		if !attempt.beginOutput() {
			return // it has timed out: the next attempt may answer
		}
		if !committed {
			// The first frame carries the role, and the inner hop's plugin
			// headers go out with it.
			delta.Role = "assistant"
			relay.applyTo(w.Header())
			committed = true
		}
		sendSSEChunk(w, flusher, ChatCompletionChunk{
			ID:      completionID,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   servedModel,
			Choices: []ChatCompletionChunkChoice{{
				Index:        0,
				Delta:        delta,
				FinishReason: finishReason,
			}},
			Usage: usage,
		})
	}
	sendChunk := func(delta ChatCompletionDelta) { send(delta, nil, nil) }
	addArgs := func(index int, fragment string) {
		if index >= len(toolCalls) {
			return
		}
		fn := toolCalls[index]["function"].(map[string]interface{})
		fn["arguments"] = fn["arguments"].(string) + fragment
	}

	// Every event received is sent on: the SDK closes Events when the
	// stream fails, and its reader may already have failed on the next
	// message when this one arrives, so an error is checked after the loop,
	// never per event (an event checked that way was dropped).
	for event := range stream.Events() {
		switch v := event.(type) {
		case *types.ConverseStreamOutputMemberContentBlockStart:
			// The opening fragment of a tool call: it is the only place Bedrock
			// sends the id and the function name. Dropping this event is why
			// streamed Bedrock tool calls used to vanish entirely - the
			// arguments that follow have nothing to attach to.
			toolUse, ok := v.Value.Start.(*types.ContentBlockStartMemberToolUse)
			if !ok {
				continue
			}
			blockIndex := aws.ToInt32(v.Value.ContentBlockIndex)
			toolCallIndexes[blockIndex] = nextToolCallIndex
			nextToolCallIndex++
			toolCalls = append(toolCalls, map[string]interface{}{
				"id": aws.ToString(toolUse.Value.ToolUseId), "type": "function",
				"function": map[string]interface{}{"name": aws.ToString(toolUse.Value.Name), "arguments": ""},
			})

			sendChunk(ChatCompletionDelta{ToolCalls: []ChatCompletionToolCallDelta{{
				Index: toolCallIndexes[blockIndex],
				ID:    aws.ToString(toolUse.Value.ToolUseId),
				Type:  "function",
				Function: &ChatCompletionFunctionDelta{
					Name: aws.ToString(toolUse.Value.Name),
				},
			}}})

		case *types.ConverseStreamOutputMemberContentBlockStop:
			// A tool call whose input was empty produced no argument fragments,
			// and "" does not parse. Clients concatenate the fragments and
			// json.Unmarshal the result, so close the call with an empty object.
			blockIndex := aws.ToInt32(v.Value.ContentBlockIndex)
			toolIndex, isTool := toolCallIndexes[blockIndex]
			if !isTool || toolArgsSeen[blockIndex] {
				continue
			}
			addArgs(toolIndex, "{}")
			sendChunk(ChatCompletionDelta{ToolCalls: []ChatCompletionToolCallDelta{{
				Index:    toolIndex,
				Function: &ChatCompletionFunctionDelta{Arguments: "{}"},
			}}})

		case *types.ConverseStreamOutputMemberContentBlockDelta:
			if toolDelta, ok := v.Value.Delta.(*types.ContentBlockDeltaMemberToolUse); ok {
				blockIndex := aws.ToInt32(v.Value.ContentBlockIndex)
				toolIndex, isTool := toolCallIndexes[blockIndex]
				if !isTool {
					continue
				}
				fragment := aws.ToString(toolDelta.Value.Input)
				if fragment == "" {
					continue
				}
				toolArgsSeen[blockIndex] = true
				addArgs(toolIndex, fragment)
				sendChunk(ChatCompletionDelta{ToolCalls: []ChatCompletionToolCallDelta{{
					Index:    toolIndex,
					Function: &ChatCompletionFunctionDelta{Arguments: fragment},
				}}})
				continue
			}

			if textDelta, ok := v.Value.Delta.(*types.ContentBlockDeltaMemberText); ok {
				textBuffer.WriteString(textDelta.Value)
				sendChunk(ChatCompletionDelta{Content: textDelta.Value})
			}

		case *types.ConverseStreamOutputMemberMessageStop:
			// Sent once the stream has ended: a client that has a finish
			// reason takes the answer for complete.
			// An empty one stays empty, so that it counts as cut off below.
			if v.Value.StopReason != "" {
				finishReason = bedrockVendor.ConvertConverseStopReason(v.Value.StopReason)
			}

		case *types.ConverseStreamOutputMemberMetadata:
			if v.Value.Usage != nil {
				inputTokens := int(aws.ToInt32(v.Value.Usage.InputTokens))
				outputTokens := int(aws.ToInt32(v.Value.Usage.OutputTokens))
				usage = &CompletionUsage{
					PromptTokens:     inputTokens,
					CompletionTokens: outputTokens,
					TotalTokens:      inputTokens + outputTokens,
				}
			}
		}
	}
	streamErr := stream.Err()
	// The inner hop's trailer says whether its filters blocked the stream;
	// it arrives once the stream is read to its end, which Close does.
	_ = stream.Close()
	if msg := relay.streamBlocked(); msg != "" {
		framesSent := 0
		if committed {
			framesSent = 1
		}
		p.failStreamBlocked(w, flusher, framesSent, msg)
		return committed, false, nil, nil
	}
	// The SDK reports no error for a loopback stream that broke off, nor for
	// one that closed cleanly before messageStop.
	if streamErr != nil || relay.streamBroke() || finishReason == "" || !attempt.beginOutput() {
		streamErr = llms.StreamCutOffError(attempt, streamErr)
		log.Error().Ctx(reqLogCtx(r)).Err(streamErr).Msg("Bedrock ConverseStream error")
		if !committed {
			return false, false, nil, streamErr
		}
		// The stream broke: end it with an OpenAI error object and [DONE],
		// which SDKs raise, rather than a bare [DONE] that reads as a
		// complete answer.
		detail := ChatCompletionErrorDetail{Message: "the Bedrock stream failed before it completed", Type: "upstream_error"}
		if relay.tooLarge() {
			tooLarge := responseTooLarge()
			detail = ChatCompletionErrorDetail{Message: tooLarge.Message, Type: tooLarge.Type}
		}
		b, _ := json.Marshal(ChatCompletionStreamError{Error: detail})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
		flusher.Flush()
		return true, false, nil, streamErr
	}

	send(ChatCompletionDelta{}, &finishReason, nil)
	if usage != nil {
		send(ChatCompletionDelta{}, nil, usage)
	}
	// Send [DONE] marker
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()

	if agenttrace.From(r.Context()) == nil {
		return true, true, nil, nil
	}
	// The stream was relayed as it came; the capture reads the answer in
	// the non-streamed shape.
	msg := ChatCompletionMessage{Role: "assistant", Content: textBuffer.String(), ToolCalls: toolCalls}
	if len(toolCalls) > 0 {
		msg.Content = ""
	}
	reply := &ChatCompletionResponse{
		ID: completionID, Object: "chat.completion", Created: created, Model: servedModel,
		Choices: []ChatCompletionChoice{{Index: 0, Message: msg, FinishReason: finishReason}},
	}
	if usage != nil {
		reply.Usage = *usage
	}
	b, _ := json.Marshal(reply)
	return true, true, b, nil
}

// --- Helper functions ---

func openAIMessagesToChatMessages(messages []Message) []bedrockVendor.ChatMessage {
	result := make([]bedrockVendor.ChatMessage, 0, len(messages))
	for _, msg := range messages {
		content := ""
		switch v := msg.Content.(type) {
		case string:
			content = v
		case []interface{}:
			// Multi-part content: extract text parts
			for _, part := range v {
				if partMap, ok := part.(map[string]interface{}); ok {
					if partMap["type"] == "text" {
						if text, ok := partMap["text"].(string); ok {
							content += text
						}
					}
				}
			}
		}
		cm := bedrockVendor.ChatMessage{
			Role:       msg.Role,
			Content:    content,
			ToolCallID: googleai.ShortSignatureID(msg.ToolCallID), // see DriverMessages
		}
		for _, c := range msg.ToolCalls {
			cm.ToolCalls = append(cm.ToolCalls, bedrockVendor.ChatToolCall{ID: googleai.ShortSignatureID(c.ID), Name: c.Function.Name, Arguments: googleai.StripThoughtSignatureArg(c.Function.Arguments)})
		}
		result = append(result, cm)
	}
	return result
}

func openAIToolsToToolDefs(tools []Tool) []bedrockVendor.ToolDef {
	result := make([]bedrockVendor.ToolDef, 0, len(tools))
	for _, tool := range tools {
		result = append(result, bedrockVendor.ToolDef{
			Type: tool.Type,
			Function: bedrockVendor.ToolFuncDef{
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Parameters:  tool.Function.Parameters,
			},
		})
	}
	return result
}

func converseOutputToOpenAI(output *bedrockruntime.ConverseOutput, model string) *ChatCompletionResponse {
	response := &ChatCompletionResponse{
		ID:      "chatcmpl-" + uuid.New().String(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: make([]ChatCompletionChoice, 0),
	}

	// Extract content from output
	if msgOutput, ok := output.Output.(*types.ConverseOutputMemberMessage); ok {
		text := bedrockVendor.ExtractTextFromContentBlocks(msgOutput.Value.Content)
		toolCalls := bedrockVendor.ExtractToolCallsFromContentBlocks(msgOutput.Value.Content)

		choice := ChatCompletionChoice{
			Index: 0,
			Message: ChatCompletionMessage{
				Role:    "assistant",
				Content: text,
			},
			FinishReason: bedrockVendor.ConvertConverseStopReason(output.StopReason),
		}

		if len(toolCalls) > 0 {
			choice.Message.ToolCalls = toolCalls
			choice.Message.Content = ""
		}

		response.Choices = append(response.Choices, choice)
	}

	// Set usage
	if output.Usage != nil {
		response.Usage = CompletionUsage{
			PromptTokens:     int(aws.ToInt32(output.Usage.InputTokens)),
			CompletionTokens: int(aws.ToInt32(output.Usage.OutputTokens)),
			TotalTokens:      int(aws.ToInt32(output.Usage.TotalTokens)),
		}
	}

	return response
}

func sendSSEChunk(w http.ResponseWriter, flusher http.Flusher, chunk ChatCompletionChunk) {
	jsonBytes, err := json.Marshal(chunk)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "data: %s\n\n", jsonBytes)
	flusher.Flush()
}

// recordBedrockFailedAttempt leaves a ProxyLog for a native Bedrock stream
// that failed before anything was relayed, with the status and body Bedrock
// returned (or the transport's failure), so a failed rung's row sits beside
// the fallback's row exactly as an OpenAI-shaped rung's would.
func recordBedrockFailedAttempt(llm *models.LLM, app *models.App, modelID string, reqBody []byte, status int, respBody []byte, r *http.Request, timestamp time.Time) {
	const maxBodySize = 65535

	proxyLog := &models.ProxyLog{
		AppID:        app.ID,
		UserID:       app.UserID,
		TimeStamp:    timestamp,
		LLMID:        llm.ID,
		Vendor:       string(llm.Vendor),
		ModelName:    modelID,
		RequestBody:  truncateString(string(reqBody), maxBodySize),
		ResponseBody: truncateString(string(respBody), maxBodySize),
		ResponseCode: status,
	}
	proxyLog.MarkBlock() // before the body is dropped
	if llm.DontLogBodies {
		proxyLog.RequestBody = ""
		proxyLog.ResponseBody = ""
	}
	applyFailoverMarker(proxyLog, r.Context())
	bedrockRequestedModel(proxyLog, modelID)
	analytics.RecordProxyLog(context.WithoutCancel(r.Context()), proxyLog)
}

// recordBedrockStreamAnalytics records the proxy log and chat record for
// Bedrock streaming paths where recordBedrockAnalytics (which expects a
// ConverseOutput) cannot be used.
func recordBedrockStreamAnalytics(p *Proxy, llm *models.LLM, app *models.App, modelID string, reqBody []byte, responseText string, status int, usage bedrockUsage, r *http.Request, timestamp time.Time, bt *bedrockTrace) {
	proxyLog := bedrockProxyLog(llm, app, modelID, reqBody, responseText, status, r, timestamp)
	record := bedrockChatRecord(p, llm, app, modelID, usage, timestamp)
	stampChatTimings(record, r)
	recordLedgerCall(r, llm, record, status, reqBody, nil) // before the handler has record
	recordBedrockExchange(p, llm, app, proxyLog, record, r)
	if bt != nil {
		bt.setResponse([]byte(responseText))
	}
	captureBedrock(r, llm, app, modelID, reqBody, proxyLog, record, bt)
}

// recordBedrockExchange records a Bedrock request's proxy log with its chat
// record (nil when there was no usage), then triggers the budget analysis.
func recordBedrockExchange(p *Proxy, llm *models.LLM, app *models.App, proxyLog *models.ProxyLog, record *models.LLMChatRecord, r *http.Request) {
	ctx := context.WithoutCancel(r.Context())
	noteAnalyzeUsage(ctx, "", record) // Converse names no model
	analytics.RecordExchange(ctx, proxyLog, record)
	if record != nil {
		// Count the spend and trigger budget analysis
		analyzeBudget(ctx, p.budgetService, llm, app, record)
	}
}

// bedrockProxyLog builds the proxy log entry for a Bedrock streaming path.
func bedrockProxyLog(llm *models.LLM, app *models.App, modelID string, reqBody []byte, responseText string, status int, r *http.Request, timestamp time.Time) *models.ProxyLog {
	const maxBodySize = 65535

	proxyLog := &models.ProxyLog{
		AppID:        app.ID,
		UserID:       app.UserID,
		TimeStamp:    timestamp,
		LLMID:        llm.ID,
		Vendor:       string(llm.Vendor),
		ModelName:    modelID,
		RequestBody:  truncateString(string(reqBody), maxBodySize),
		ResponseBody: truncateString(responseText, maxBodySize),
		ResponseCode: status,
	}
	proxyLog.MarkBlock() // before the body is dropped
	if llm.DontLogBodies {
		proxyLog.RequestBody = ""
		proxyLog.ResponseBody = ""
	}
	applyFailoverMarker(proxyLog, r.Context())
	bedrockRequestedModel(proxyLog, modelID)
	return proxyLog
}

// bedrockChatRecord builds the LLMChatRecord for all Bedrock paths
// (non-streaming /ai/, streaming /ai/, and streaming /llm/stream/) the way
// every other vendor's is built (buildChatRecordFor): the same price lookup,
// cost (models.ChatRecordCost and its cache-price rules), total tokens and
// default currency. Bedrock reports cache tokens apart from the input count.
// It returns nil when the response reported no usage. The usage's model is
// set to modelID.
func bedrockChatRecord(p *Proxy, llm *models.LLM, app *models.App, modelID string, usage bedrockUsage, timestamp time.Time) *models.LLMChatRecord {
	if usage.prompt == 0 && usage.response == 0 && usage.cacheWrite == 0 && usage.cacheRead == 0 {
		return nil
	}
	usage.model = modelID
	return buildChatRecordFor(p.gatewayService, llm, app, &usage, modelID, timestamp)
}

// bedrockUsage is a Bedrock response's usage as a models.ICacheTTLResponse.
// cacheWrite1h is the part of cacheWrite written with the 1 hour TTL
// (usage.cacheDetails).
type bedrockUsage struct {
	model                                   string
	prompt, response, cacheWrite, cacheRead int
	cacheWrite1h                            int
	reported                                bool // by the event that ends a stream (read)
}

func (u *bedrockUsage) GetPromptTokens() int   { return u.prompt }
func (u *bedrockUsage) GetResponseTokens() int { return u.response }
func (u *bedrockUsage) GetChoiceCount() int    { return 1 }
func (u *bedrockUsage) GetToolCount() int      { return 0 }
func (u *bedrockUsage) GetModel() string       { return u.model }

// MissingUsage reports the counts to estimate: those a stream that broke off
// before its usage lacks (Claude's gives the prompt at its start), and both when
// the usage is all zero.
func (u *bedrockUsage) MissingUsage() (prompt, completion bool) {
	noPrompt := u.prompt == 0 && u.cacheWrite == 0 && u.cacheRead == 0
	missing := !u.reported || noPrompt && u.response == 0
	return missing && noPrompt, missing && u.response == 0
}
func (u *bedrockUsage) GetCacheWritePromptTokens() int { return u.cacheWrite }
func (u *bedrockUsage) GetCacheReadPromptTokens() int  { return u.cacheRead }
func (u *bedrockUsage) GetCacheWrite1hPromptTokens() int {
	return u.cacheWrite1h
}

// bedrockRequestedModel names the model a Bedrock attempt asked for, the
// model id it addressed, when the request context names none.
func bedrockRequestedModel(l *models.ProxyLog, modelID string) {
	if l.RequestedModel == nil && modelID != "" {
		l.RequestedModel = &modelID
	}
}
