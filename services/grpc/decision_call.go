package grpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gosimple/slug"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// agentGatewayClient calls the gateway agent plugins' LLM calls go through
// (config.AppConf.AgentGatewayURL), so every call is authenticated, filtered,
// budgeted and recorded like any App's. It follows no redirect: net/http keeps
// the Authorization header, the App's credential, for another port of the same
// host and for its subdomains.
var agentGatewayClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// callAgentGateway posts an agent call as app and returns the answer's status
// and body, the credential taken out of the body should the gateway repeat it.
// A body of more than maxBytes is an error.
func callAgentGateway(ctx context.Context, app *models.App, path string, body []byte, maxBytes int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.Get("").AgentGatewayURL()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("proxy call failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+app.Credential.Secret)
	resp, err := agentGatewayClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("proxy call failed: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("failed to read response: %w", err)
	}
	if int64(len(out)) > maxBytes {
		return resp.StatusCode, nil, fmt.Errorf("failed to read response: it is larger than %d bytes", maxBytes)
	}
	if secret := []byte(app.Credential.Secret); len(secret) > 0 && bytes.Contains(out, secret) {
		out = bytes.ReplaceAll(out, secret, []byte("[credential]"))
	}
	return resp.StatusCode, out, nil
}

// answerExcerpt is the part of a gateway's error that goes into the log and to
// the plugin, which cannot receive a message of any size.
func answerExcerpt(body []byte) string {
	if len(body) <= maxAnswerExcerptBytes {
		return string(body)
	}
	return strings.ToValidUTF8(string(body[:maxAnswerExcerptBytes]), "") + " [shortened]"
}

// agentGatewayHint is what to check when the gateway refused the agent App's
// credential.
func agentGatewayHint(statusCode int) string {
	if statusCode != http.StatusUnauthorized || config.Get("").AgentGateway == "" {
		return ""
	}
	return " (check that the gateway at AGENT_GATEWAY_URL can see the agent's App and has the LLM: both must be available in its namespace)"
}

// maxDecisionCallBytes and maxLLMCallBytes bound the answers read from the
// gateway.
const (
	maxDecisionCallBytes = 8 << 20
	maxLLMCallBytes      = 64 << 20
)

// maxAnswerExcerptBytes bounds an answerExcerpt.
const maxAnswerExcerptBytes = 4 << 10

// agentLLMForPlugin loads the agent configuration of plugin (its App, with
// LLMs and credential) and the LLM it may call. It is the access check every
// agent model call shares: the LLM must be one the agent's App holds.
func (s *AIStudioManagementServer) agentLLMForPlugin(plugin *models.Plugin, llmID uint32) (*models.AgentConfig, *models.LLM, error) {
	var agentConfig models.AgentConfig
	if err := s.service.GetDB().
		Preload("App.LLMs").
		Preload("App.Credential").
		Where("plugin_id = ?", plugin.ID).
		First(&agentConfig).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, status.Errorf(codes.NotFound, "no agent configuration found for plugin")
		}
		log.Error().Err(err).Uint("plugin_id", plugin.ID).Msg("Failed to load agent config")
		return nil, nil, status.Errorf(codes.Internal, "failed to load agent configuration")
	}

	allowed := false
	for _, l := range agentConfig.App.LLMs {
		if l.ID == uint(llmID) {
			allowed = true
			break
		}
	}
	if !allowed {
		log.Warn().
			Uint32("llm_id", llmID).
			Uint("app_id", agentConfig.App.ID).
			Msg("LLM not allowed for agent's app")
		return nil, nil, status.Errorf(codes.PermissionDenied, "LLM not allowed for this agent")
	}

	var llm models.LLM
	if err := s.service.GetDB().First(&llm, llmID).Error; err != nil {
		log.Error().Err(err).Uint32("llm_id", llmID).Msg("Failed to load LLM")
		return nil, nil, status.Errorf(codes.Internal, "failed to load LLM")
	}
	if agentConfig.App.Credential.Secret == "" {
		return nil, nil, status.Errorf(codes.FailedPrecondition, "the agent's app has no credential")
	}
	return &agentConfig, &llm, nil
}

// CallDecision asks a decision model through the gateway's /ai/{slug}/v1/decisions
// bridge with the agent App's credential, so the call is governed exactly like
// an App's: access, filters, plugins, budget and analytics.
func (s *AIStudioManagementServer) CallDecision(ctx context.Context, req *pb.CallDecisionRequest) (*pb.CallDecisionResponse, error) {
	plugin, err := s.validatePluginScope(ctx, models.ServiceScopeLLMsProxy)
	if err != nil {
		return nil, err
	}
	ctx = SetPluginInContext(ctx, plugin)

	agentConfig, llm, err := s.agentLLMForPlugin(plugin, req.GetLlmId())
	if err != nil {
		return nil, err
	}

	body, err := decisionCallBody(req.GetRequestJson(), llm.DefaultModel)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%v", err)
	}

	statusCode, out, err := callAgentGateway(ctx, agentConfig.App, "/ai/"+slug.Make(llm.Name)+"/v1/decisions", body, maxDecisionCallBytes)
	if err != nil {
		log.Error().Err(err).Msg("Failed to call decision proxy")
		return &pb.CallDecisionResponse{Success: false, ErrorMessage: err.Error(), StatusCode: int32(statusCode)}, nil
	}
	if statusCode != http.StatusOK {
		return &pb.CallDecisionResponse{
			Success:      false,
			ErrorMessage: decisionCallError(statusCode, out) + agentGatewayHint(statusCode),
			StatusCode:   int32(statusCode),
		}, nil
	}

	log.Debug().
		Uint32("llm_id", req.GetLlmId()).
		Uint("app_id", agentConfig.App.ID).
		Uint("plugin_id", plugin.ID).
		Msg("Agent decision call completed")
	return &pb.CallDecisionResponse{Success: true, ResponseJson: string(out), StatusCode: int32(statusCode)}, nil
}

// decisionCallBody validates the plugin's request JSON as an OpenAI Decisions
// request and fills in the LLM's default model when the request names none.
// The model is bare: the call is addressed to the LLM's own route.
func decisionCallBody(requestJSON, defaultModel string) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(requestJSON), &fields); err != nil {
		return nil, fmt.Errorf("request_json must be an OpenAI Decisions JSON object: %w", err)
	}
	var req decisions.Request
	if err := json.Unmarshal([]byte(requestJSON), &req); err != nil {
		return nil, fmt.Errorf("request_json must be an OpenAI Decisions JSON object: %w", err)
	}
	if req.Model == "" {
		if defaultModel == "" {
			return nil, errors.New("request_json names no model and the LLM has no default model")
		}
		fields["model"], _ = json.Marshal(defaultModel)
	}
	return json.Marshal(fields)
}

// decisionCallError renders a gateway refusal for the plugin: the OpenAI
// envelope's message when there is one.
func decisionCallError(statusCode int, body []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && envelope.Error.Message != "" {
		return fmt.Sprintf("decision call failed (status %d): %s", statusCode, answerExcerpt([]byte(envelope.Error.Message)))
	}
	return fmt.Sprintf("decision call failed (status %d): %s", statusCode, answerExcerpt(bytes.TrimSpace(body)))
}
