// internal/api/plugin_adapter.go
package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// pluginManagerFull is the full interface that the concrete *plugins.PluginManager satisfies.
type pluginManagerFull interface {
	ExecutePluginChain(llmID uint, hookType interfaces.HookType, input interface{}, pluginCtx *interfaces.PluginContext) (interface{}, error)
	GetPluginsForLLM(llmID uint, hookType interfaces.HookType) ([]*plugins.LoadedPlugin, error)
	IsPluginLoaded(pluginID uint) bool
	RefreshLLMPluginMapping(llmID uint) error
	GetEndpointRoute(method, pluginName, subPath string) *plugins.EndpointRoute
	HandleEndpointRequest(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (*pb.EndpointResponse, error)
	HandleEndpointRequestStream(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (interface{ Recv() (*pb.EndpointResponseChunk, error) }, error)
}

// PluginManagerAdapter adapts the plugins.PluginManager to work with the API middleware
// This avoids circular imports between api and plugins packages
type PluginManagerAdapter struct {
	manager pluginManagerFull
}

// NewPluginManagerAdapter creates a new plugin manager adapter
func NewPluginManagerAdapter(manager interface{}) PluginManagerInterface {
	if pm, ok := manager.(pluginManagerFull); ok {
		return &PluginManagerAdapter{manager: pm}
	}
	log.Fatal().Str("manager_type", fmt.Sprintf("%T", manager)).Msg("FATAL: Plugin manager type assertion failed - interface mismatch")
	return nil // Never reached
}

// ExecutePluginChain adapts the method signature
func (a *PluginManagerAdapter) ExecutePluginChain(llmID uint, hookType string, input interface{}, pluginCtx interface{}) (interface{}, error) {
	// Convert string hookType to interfaces.HookType
	var ht interfaces.HookType
	switch hookType {
	case "pre_auth":
		ht = interfaces.HookTypePreAuth
	case "auth":
		ht = interfaces.HookTypeAuth
	case "post_auth":
		ht = interfaces.HookTypePostAuth
	case "on_response":
		ht = interfaces.HookTypeOnResponse
	default:
		return nil, nil // Unknown hook type, skip
	}

	// Convert pluginCtx map to *interfaces.PluginContext
	ctx := convertMapToPluginContext(pluginCtx)

	// Convert input map to appropriate interface type
	convertedInput, err := convertMapToPluginRequest(input, hookType)
	if err != nil {
		return nil, err
	}

	result, err := a.manager.ExecutePluginChain(llmID, ht, convertedInput, ctx)
	if err != nil {
		return nil, err
	}

	// Convert the result back to map format expected by middleware
	return convertPluginResultToMap(result, hookType), nil
}

// GetPluginsForLLM adapts the method signature
func (a *PluginManagerAdapter) GetPluginsForLLM(llmID uint, hookType string) (interface{}, error) {
	// Convert string hookType to interfaces.HookType
	var ht interfaces.HookType
	switch hookType {
	case "pre_auth":
		ht = interfaces.HookTypePreAuth
	case "auth":
		ht = interfaces.HookTypeAuth
	case "post_auth":
		ht = interfaces.HookTypePostAuth
	case "on_response":
		ht = interfaces.HookTypeOnResponse
	default:
		return nil, nil // Unknown hook type
	}

	return a.manager.GetPluginsForLLM(llmID, ht)
}

// IsPluginLoaded passes through
func (a *PluginManagerAdapter) IsPluginLoaded(pluginID uint) bool {
	return a.manager.IsPluginLoaded(pluginID)
}

// RefreshLLMPluginMapping passes through
func (a *PluginManagerAdapter) RefreshLLMPluginMapping(llmID uint) error {
	return a.manager.RefreshLLMPluginMapping(llmID)
}

// GetEndpointRoute looks up a custom plugin endpoint route and converts to API-layer type
func (a *PluginManagerAdapter) GetEndpointRoute(method, pluginName, subPath string) *EndpointRouteInfo {
	route := a.manager.GetEndpointRoute(method, pluginName, subPath)
	if route == nil {
		return nil
	}
	return &EndpointRouteInfo{
		PluginID:       route.PluginID,
		PluginName:     route.PluginName,
		Path:           route.Path,
		Methods:        route.Methods,
		RequireAuth:    route.RequireAuth,
		StreamResponse: route.StreamResponse,
		Description:    route.Description,
		Metadata:       route.Metadata,
	}
}

// HandleEndpointRequest dispatches a unary endpoint request to the plugin
func (a *PluginManagerAdapter) HandleEndpointRequest(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (*pb.EndpointResponse, error) {
	return a.manager.HandleEndpointRequest(ctx, pluginID, req)
}

// HandleEndpointRequestStream dispatches a streaming endpoint request to the plugin
func (a *PluginManagerAdapter) HandleEndpointRequestStream(ctx context.Context, pluginID uint, req *pb.EndpointRequest) (interface{ Recv() (*pb.EndpointResponseChunk, error) }, error) {
	return a.manager.HandleEndpointRequestStream(ctx, pluginID, req)
}

// Helper conversion functions

func convertMapToPluginContext(ctx interface{}) *interfaces.PluginContext {
	if ctxMap, ok := ctx.(map[string]interface{}); ok {
		pluginCtx := &interfaces.PluginContext{}

		if requestID, ok := ctxMap["request_id"].(string); ok {
			pluginCtx.RequestID = requestID
		}
		if llmID, ok := ctxMap["llm_id"].(uint); ok {
			pluginCtx.LLMID = llmID
		}
		if llmSlug, ok := ctxMap["llm_slug"].(string); ok {
			pluginCtx.LLMSlug = llmSlug
		}
		if vendor, ok := ctxMap["vendor"].(string); ok {
			pluginCtx.Vendor = vendor
		}
		if appID, ok := ctxMap["app_id"].(uint); ok {
			pluginCtx.AppID = appID
		}
		if userID, ok := ctxMap["user_id"].(uint); ok {
			pluginCtx.UserID = userID
		}
		if metadata, ok := ctxMap["metadata"].(map[string]interface{}); ok {
			pluginCtx.Metadata = metadata
		}
		if traceContext, ok := ctxMap["trace_context"].(map[string]string); ok {
			pluginCtx.TraceContext = traceContext
		}

		return pluginCtx
	}
	return &interfaces.PluginContext{}
}

// convertPluginResultToMap converts plugin manager results back to map format expected by middleware
func convertPluginResultToMap(result interface{}, hookType string) map[string]interface{} {
	switch hookType {
	case "pre_auth":
		// For pre-auth plugins, check if a plugin response was returned (indicating modification)
		if pluginResp, ok := result.(*interfaces.PluginResponse); ok && pluginResp != nil {
			return map[string]interface{}{
				"modified":     pluginResp.Modified,
				"block":        pluginResp.Block,
				"status_code":  pluginResp.StatusCode,
				"headers":      pluginResp.Headers,
				"body":         pluginResp.Body,
				"error":        pluginResp.ErrorMessage,
			}
		}
		// Also check for modified plugin request (if plugin returns modified request instead of response)
		if pluginReq, ok := result.(*interfaces.PluginRequest); ok && pluginReq != nil {
			return map[string]interface{}{
				"modified":    true,
				"method":      pluginReq.Method,
				"path":        pluginReq.Path,
				"headers":     pluginReq.Headers,
				"body":        pluginReq.Body,
				"remote_addr": pluginReq.RemoteAddr,
				"block":       false,
			}
		}
		
	case "post_auth":
		// For post-auth plugins, check if a plugin response was returned (indicating modification)
		if pluginResp, ok := result.(*interfaces.PluginResponse); ok && pluginResp != nil {
			return map[string]interface{}{
				"modified":     pluginResp.Modified,
				"block":        pluginResp.Block,
				"status_code":  pluginResp.StatusCode,
				"headers":      pluginResp.Headers,
				"body":         pluginResp.Body,
				"error":        pluginResp.ErrorMessage,
			}
		}
		// Also check for enriched request (if plugin returns modified request instead of response)
		if enrichedReq, ok := result.(*interfaces.EnrichedRequest); ok && enrichedReq != nil && enrichedReq.PluginRequest != nil {
			return map[string]interface{}{
				"modified":    true,
				"method":      enrichedReq.PluginRequest.Method,
				"path":        enrichedReq.PluginRequest.Path,
				"headers":     enrichedReq.PluginRequest.Headers,
				"body":        enrichedReq.PluginRequest.Body,
				"remote_addr": enrichedReq.PluginRequest.RemoteAddr,
				"block":       false,
			}
		}
		// If input is returned unchanged, no modification occurred
		return map[string]interface{}{
			"modified": false,
			"block":    false,
		}
		
	case "auth":
		// For auth plugins, return authentication result
		if authResp, ok := result.(*interfaces.AuthResponse); ok {
			return map[string]interface{}{
				"authenticated": authResp.Authenticated,
				"user_id":       authResp.UserID,
				"app_id":        authResp.AppID,
				"claims":        authResp.Claims,
				"error":         authResp.ErrorMessage,
			}
		}
		
	case "on_response":
		// For response plugins, check if response was modified
		if respData, ok := result.(*interfaces.ResponseData); ok {
			return map[string]interface{}{
				"modified":     true,
				"request_id":   respData.RequestID,
				"status_code":  respData.StatusCode,
				"headers":      respData.Headers,
				"body":         respData.Body,
				"latency_ms":   respData.LatencyMs,
			}
		}
	}
	
	// Default case - no modification
	return map[string]interface{}{
		"modified": false,
		"block":    false,
	}
}

// convertMapToPluginRequest converts a hook input to the plugin request type
// for hookType and logs its metadata. Hook inputs carry the caller's
// credential, headers and bodies, so the logs hold metadata only (TAS-67).
// A malformed input is an error, which fails the request, not the gateway.
func convertMapToPluginRequest(input interface{}, hookType string) (interface{}, error) {
	req, err := buildPluginRequest(input, hookType)
	if err != nil {
		return nil, err
	}
	logPluginRequestMetadata(hookType, req)
	return req, nil
}

// errPostAuthNoRequest is returned for a post-auth hook input without the
// nested request map.
var errPostAuthNoRequest = errors.New("post-auth plugin input has no nested request")

// logPluginRequestMetadata logs a converted hook input without any credential,
// header name or value, or body: only sizes, counts and routing fields.
func logPluginRequestMetadata(hookType string, req interface{}) {
	ev := log.Debug()
	if ev == nil {
		return
	}
	ev = ev.Str("hook_type", hookType)
	switch r := req.(type) {
	case *interfaces.PluginRequest:
		ev = pluginRequestMetadata(ev, r)
	case *interfaces.EnrichedRequest:
		ev = pluginRequestMetadata(ev, r.PluginRequest).Bool("authenticated", r.Authenticated)
	case *interfaces.AuthRequest:
		ev = pluginRequestMetadata(ev, r.Request).
			Bool("has_credential", r.Credential != "").
			Str("auth_type", r.AuthType)
	case *interfaces.ResponseData:
		ev = ev.Int("status_code", r.StatusCode).
			Int("body_len", len(r.Body)).
			Int("header_count", len(r.Headers))
		if r.RequestID != "" {
			ev = ev.Str("request_id", r.RequestID)
		}
	default:
		ev = ev.Str("input_type", fmt.Sprintf("%T", req))
	}
	ev.Msg("Plugin hook input converted")
}

// pluginRequestMetadata adds a request's method, path, body length, header
// count and request ID to ev. r may be nil.
func pluginRequestMetadata(ev *zerolog.Event, r *interfaces.PluginRequest) *zerolog.Event {
	if r == nil {
		return ev.Int("body_len", 0)
	}
	ev = ev.Str("method", r.Method).
		Str("path", r.Path).
		Int("body_len", len(r.Body)).
		Int("header_count", len(r.Headers))
	if r.Context != nil && r.Context.RequestID != "" {
		ev = ev.Str("request_id", r.Context.RequestID)
	}
	return ev
}

func buildPluginRequest(input interface{}, hookType string) (interface{}, error) {
	if inputMap, ok := input.(map[string]interface{}); ok {
		log.Debug().Str("hook_type", hookType).Msg("Input is a map, proceeding with conversion")
		switch hookType {
		case "pre_auth":
			// For pre-auth plugins, extract fields directly
			req := &interfaces.PluginRequest{}
			if method, ok := inputMap["method"].(string); ok {
				req.Method = method
			}
			if path, ok := inputMap["path"].(string); ok {
				req.Path = path
			}
			if headers, ok := inputMap["headers"].(map[string]string); ok {
				req.Headers = headers
			}
			if body, ok := inputMap["body"].([]byte); ok {
				req.Body = body
				log.Debug().Int("body_len", len(body)).Msg("Pre-auth: Successfully extracted body from input")
			}
			if remoteAddr, ok := inputMap["remote_addr"].(string); ok {
				req.RemoteAddr = remoteAddr
			}
			if ctx, ok := inputMap["context"].(map[string]interface{}); ok {
				req.Context = convertMapToPluginContext(ctx)
			}
			return req, nil
			
		case "post_auth":
			// For post-auth plugins, extract the nested request data and preserve auth context
			enriched := &interfaces.EnrichedRequest{}
			
			// Extract auth context from top level
			if userID, ok := inputMap["user_id"].(string); ok {
				enriched.UserID = userID
			}
			if appID, ok := inputMap["app_id"].(string); ok {
				enriched.AppID = appID
			}
			if authenticated, ok := inputMap["authenticated"].(bool); ok {
				enriched.Authenticated = authenticated
			}
			if claims, ok := inputMap["auth_claims"].(map[string]string); ok {
				enriched.AuthClaims = claims
			}
			
			// Extract the nested request data
			if requestData, ok := inputMap["request"].(map[string]interface{}); ok {
				req := &interfaces.PluginRequest{}
				if method, ok := requestData["method"].(string); ok {
					req.Method = method
				}
				if path, ok := requestData["path"].(string); ok {
					req.Path = path
				}
				if headers, ok := requestData["headers"].(map[string]string); ok {
					req.Headers = headers
				}
				if body, ok := requestData["body"].([]byte); ok {
					req.Body = body
					log.Debug().Int("body_len", len(body)).Msg("Post-auth: Successfully extracted body from nested request")
				} else {
					log.Error().Str("body_type", fmt.Sprintf("%T", requestData["body"])).Msg("Post-auth: Failed to extract body from nested request")
				}
				if remoteAddr, ok := requestData["remote_addr"].(string); ok {
					req.RemoteAddr = remoteAddr
				}
				if ctx, ok := requestData["context"].(map[string]interface{}); ok {
					req.Context = convertMapToPluginContext(ctx)
				}
				
				enriched.PluginRequest = req
			} else {
				log.Error().Str("hook_type", hookType).Str("request_type", fmt.Sprintf("%T", inputMap["request"])).
					Msg("Post-auth plugin input has no nested request; failing the request")
				return nil, errPostAuthNoRequest
			}

			return enriched, nil

		case "auth":
			// For auth plugins, create AuthRequest structure
			authReq := &interfaces.AuthRequest{}
			if credential, ok := inputMap["credential"].(string); ok {
				authReq.Credential = credential
			}
			if authType, ok := inputMap["auth_type"].(string); ok {
				authReq.AuthType = authType
			}
			if requestData, ok := inputMap["request"].(map[string]interface{}); ok {
				// Convert nested request to PluginRequest
				pluginReq := &interfaces.PluginRequest{}
				if method, ok := requestData["method"].(string); ok {
					pluginReq.Method = method
				}
				if path, ok := requestData["path"].(string); ok {
					pluginReq.Path = path
				}
				if headers, ok := requestData["headers"].(map[string]string); ok {
					pluginReq.Headers = headers
				}
				if body, ok := requestData["body"].([]byte); ok {
					pluginReq.Body = body
					log.Debug().Int("body_len", len(body)).Msg("Auth: Successfully extracted body from nested request")
				}
				if remoteAddr, ok := requestData["remote_addr"].(string); ok {
					pluginReq.RemoteAddr = remoteAddr
				}
				if ctx, ok := requestData["context"].(map[string]interface{}); ok {
					pluginReq.Context = convertMapToPluginContext(ctx)
				}
				authReq.Request = pluginReq
			}
			return authReq, nil

		case "on_response":
			resp := &interfaces.ResponseData{}
			if requestID, ok := inputMap["request_id"].(string); ok {
				resp.RequestID = requestID
			}
			if statusCode, ok := inputMap["status_code"].(int); ok {
				resp.StatusCode = statusCode
			}
			if headers, ok := inputMap["headers"].(map[string]string); ok {
				resp.Headers = headers
			}
			if body, ok := inputMap["body"].([]byte); ok {
				resp.Body = body
			}
			if latency, ok := inputMap["latency_ms"].(int64); ok {
				resp.LatencyMs = latency
			}
			if ctx, ok := inputMap["context"].(map[string]interface{}); ok {
				resp.Context = convertMapToPluginContext(ctx)
			}
			return resp, nil

		default:
			return input, nil
		}
	}
	return input, nil
}