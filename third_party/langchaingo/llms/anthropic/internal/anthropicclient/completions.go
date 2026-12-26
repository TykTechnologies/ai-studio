package anthropicclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

type completionPayload struct {
	Model       string   `json:"model"`
	Prompt      string   `json:"prompt"`
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   int      `json:"max_tokens_to_sample,omitempty"`
	TopP        float64  `json:"top_p,omitempty"`
	StopWords   []string `json:"stop_sequences,omitempty"`
	Stream      bool     `json:"stream,omitempty"`

	StreamingFunc func(ctx context.Context, chunk []byte) error `json:"-"`
}

type CompletionResponsePayload struct {
	Completion string `json:"completion,omitempty"`
	LogID      string `json:"log_id,omitempty"`
	Model      string `json:"model,omitempty"`
	Stop       string `json:"stop,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
}

func (c *Client) setCompletionDefaults(payload *completionPayload) {
	// Set defaults
	if payload.MaxTokens == 0 {
		payload.MaxTokens = 2048
	}

	if len(payload.StopWords) == 0 {
		payload.StopWords = nil
	}

	switch {
	// Prefer the model specified in the payload.
	case payload.Model != "":

	// If no model is set in the payload, take the one specified in the client.
	case c.Model != "":
		payload.Model = c.Model
	// Fallback: use the default model
	default:
		payload.Model = defaultModel
	}
	if payload.StreamingFunc != nil {
		payload.Stream = true
	}
}

// nolint:lll
func (c *Client) createCompletion(ctx context.Context, payload *completionPayload) (*CompletionResponsePayload, error) {
	c.setCompletionDefaults(payload)

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}

	resp, err := c.do(ctx, "/complete", payloadBytes)
	if err != nil {
		return nil, fmt.Errorf("failed request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.decodeError(resp)
	}

	if payload.StreamingFunc != nil {
		return parseStreamingCompletionResponse(ctx, resp, payload)
	}

	var response CompletionResponsePayload
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	return &response, nil
}

func parseStreamingCompletionResponse(ctx context.Context, r *http.Response, payload *completionPayload) (*CompletionResponsePayload, error) { // nolint:lll
	scanner := bufio.NewScanner(r.Body)
	// Tyk: read on the caller's goroutine. Upstream used a second one, which
	// stayed blocked on its channel when StreamingFunc returned an error.
	response := CompletionResponsePayload{}
	finished := false // an event carried the stop reason
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		event := CompletionResponsePayload{}
		if err := json.NewDecoder(bytes.NewReader([]byte(data))).Decode(&event); err != nil {
			return nil, fmt.Errorf("failed to parse stream event: %w", err)
		}
		response.Completion += event.Completion
		if payload.StreamingFunc != nil {
			err := payload.StreamingFunc(ctx, []byte(event.Completion))
			if err != nil {
				return nil, fmt.Errorf("streaming func returned an error: %w", err)
			}
		}
		// The last event describes the whole answer. An event after the stop
		// reason, such as a ping, does not clear it.
		if event.Model != "" {
			response.Model = event.Model
		}
		if event.LogID != "" {
			response.LogID = event.LogID
		}
		if event.StopReason != "" {
			response.Stop = event.Stop
			response.StopReason = event.StopReason
			finished = true
		}
	}
	// Tyk: without a stop reason the stream was cut off. Upstream only logged
	// a read error and returned what had arrived.
	if !finished {
		return nil, fmt.Errorf("issue scanning response: %w", llms.StreamCutOffError(ctx, scanner.Err()))
	}
	return &response, nil
}
