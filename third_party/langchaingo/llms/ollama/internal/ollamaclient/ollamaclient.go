package ollamaclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/httputil"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

type Client struct {
	base       *url.URL
	httpClient *http.Client
}

func checkError(resp *http.Response, body []byte) error {
	if resp.StatusCode < http.StatusBadRequest {
		return nil
	}

	apiError := StatusError{StatusCode: resp.StatusCode}

	err := json.Unmarshal(body, &apiError)
	if err != nil {
		// Use the full body as the message if we fail to decode a response.
		apiError.ErrorMessage = string(body)
	}

	return apiError
}

func NewClient(ourl *url.URL, ohttp *http.Client) (*Client, error) {
	if ourl == nil {
		// Tyk: the local default, never OLLAMA_HOST from the environment;
		// callers pass the server URL.
		ourl = &url.URL{
			Scheme: "http",
			Host:   net.JoinHostPort("127.0.0.1", "11434"),
		}
	}

	if ohttp == nil {
		ohttp = httputil.DefaultClient
	}

	client := Client{
		base:       ourl,
		httpClient: ohttp,
	}

	return &client, nil
}

func (c *Client) do(ctx context.Context, method, path string, reqData, respData any) error {
	var reqBody io.Reader
	var data []byte
	var err error
	if reqData != nil {
		data, err = json.Marshal(reqData)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(data)
	}

	requestURL := c.base.JoinPath(path)
	request, err := http.NewRequestWithContext(ctx, method, requestURL.String(), reqBody)
	if err != nil {
		return err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")

	respObj, err := c.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer respObj.Body.Close()

	respBody, err := io.ReadAll(respObj.Body)
	if err != nil {
		return err
	}

	if err := checkError(respObj, respBody); err != nil {
		return err
	}

	if len(respBody) > 0 && respData != nil {
		if err := json.Unmarshal(respBody, respData); err != nil {
			return err
		}
	}
	return nil
}

const maxBufferSize = 512 * 1000

// stream calls fn with each line of the answer. Tyk: untilDone says that the
// answer ends with a line that has "done": true (generate and chat, not pull),
// and that a stream without one was cut off.
func (c *Client) stream(ctx context.Context, method, path string, data any, untilDone bool, fn func([]byte) error) error {
	var buf *bytes.Buffer
	if data != nil {
		bts, err := json.Marshal(data)
		if err != nil {
			return err
		}

		buf = bytes.NewBuffer(bts)
	}

	requestURL := c.base.JoinPath(path)
	request, err := http.NewRequestWithContext(ctx, method, requestURL.String(), buf)
	if err != nil {
		return err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/x-ndjson")

	response, err := c.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	scanner := bufio.NewScanner(response.Body)
	// increase the buffer size to avoid running out of space
	scanBuf := make([]byte, 0, maxBufferSize)
	scanner.Buffer(scanBuf, maxBufferSize)
	done := false
	for scanner.Scan() {
		var errorResponse struct {
			Error string `json:"error,omitempty"`
			Done  bool   `json:"done"`
		}

		bts := scanner.Bytes()
		if err := json.Unmarshal(bts, &errorResponse); err != nil {
			return err
		}

		if errorResponse.Error != "" {
			return fmt.Errorf("%s", errorResponse.Error)
		}

		if response.StatusCode >= http.StatusBadRequest {
			return StatusError{
				StatusCode:   response.StatusCode,
				Status:       response.Status,
				ErrorMessage: errorResponse.Error,
			}
		}

		if err := fn(bts); err != nil {
			return err
		}
		done = done || errorResponse.Done
	}

	// Tyk: upstream returned success however the stream ended.
	if done {
		return nil
	}
	if response.StatusCode >= http.StatusBadRequest {
		return StatusError{StatusCode: response.StatusCode, Status: response.Status}
	}
	if err := scanner.Err(); err != nil || untilDone {
		return llms.StreamCutOffError(ctx, err)
	}
	return nil
}

type (
	GenerateResponseFunc func(GenerateResponse) error
	ChatResponseFunc     func(ChatResponse) error
)

func (c *Client) Generate(ctx context.Context, req *GenerateRequest, fn GenerateResponseFunc) error {
	if req == nil {
		return fmt.Errorf("request cannot be nil")
	}
	// If streaming is disabled, accumulate all chunks and call fn once with the complete response
	if req.Stream != nil && !*req.Stream {
		var finalResp GenerateResponse
		var accumulatedResponse string
		return c.stream(ctx, http.MethodPost, "/api/generate", req, true, func(bts []byte) error {
			var resp GenerateResponse
			if err := json.Unmarshal(bts, &resp); err != nil {
				return err
			}

			// Copy the response structure
			finalResp = resp

			// Accumulate response
			if resp.Response != "" {
				accumulatedResponse += resp.Response
			}

			// If this is the final chunk, set the complete response and call fn
			if resp.Done {
				finalResp.Response = accumulatedResponse
				return fn(finalResp)
			}

			return nil
		})
	}

	// For streaming, pass through each chunk
	return c.stream(ctx, http.MethodPost, "/api/generate", req, true, func(bts []byte) error {
		var resp GenerateResponse
		if err := json.Unmarshal(bts, &resp); err != nil {
			return err
		}

		return fn(resp)
	})
}

func (c *Client) GenerateChat(ctx context.Context, req *ChatRequest, fn ChatResponseFunc) error {
	// If streaming is disabled, accumulate all chunks and call fn once with the complete response
	if !req.Stream {
		var finalResp ChatResponse
		var accumulatedContent string
		return c.stream(ctx, http.MethodPost, "/api/chat", req, true, func(bts []byte) error {
			var resp ChatResponse
			if err := json.Unmarshal(bts, &resp); err != nil {
				return err
			}

			// Copy the response structure
			finalResp = resp

			// Accumulate content
			if resp.Message != nil && resp.Message.Content != "" {
				accumulatedContent += resp.Message.Content
			}

			// If this is the final chunk, set the complete content and call fn
			if resp.Done {
				if finalResp.Message == nil {
					finalResp.Message = &Message{}
				}
				finalResp.Message.Content = accumulatedContent
				return fn(finalResp)
			}

			return nil
		})
	}

	// For streaming, pass through each chunk
	return c.stream(ctx, http.MethodPost, "/api/chat", req, true, func(bts []byte) error {
		var resp ChatResponse
		if err := json.Unmarshal(bts, &resp); err != nil {
			return err
		}

		return fn(resp)
	})
}

func (c *Client) CreateEmbedding(ctx context.Context, req *EmbeddingRequest) (*EmbeddingResponse, error) {
	resp := &EmbeddingResponse{}
	if err := c.do(ctx, http.MethodPost, "/api/embed", req, &resp); err != nil {
		return resp, err
	}
	return resp, nil
}

func (c *Client) Pull(ctx context.Context, req *PullRequest) error {
	// Use streaming to handle the pull properly
	req.Stream = true

	var lastResponse PullResponse
	err := c.stream(ctx, http.MethodPost, "/api/pull", req, false, func(bts []byte) error {
		var resp PullResponse
		if err := json.Unmarshal(bts, &resp); err != nil {
			return err
		}

		// Store the last response
		lastResponse = resp

		// Check if there was an error in the response
		if resp.Error != "" {
			return fmt.Errorf("pull failed: %s", resp.Error)
		}

		// Continue processing
		return nil
	})
	if err != nil {
		return fmt.Errorf("error during pull: %w", err)
	}

	// Check the final status if we have a response
	if lastResponse.Error != "" {
		return fmt.Errorf("pull failed: %s", lastResponse.Error)
	}

	return nil
}
