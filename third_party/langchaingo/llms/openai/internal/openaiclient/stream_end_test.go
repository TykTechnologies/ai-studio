package openaiclient

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/testing/llmtest"
)

const helloChunk = `data: {"choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}` + "\n\n"

func streamChat(ctx context.Context, t *testing.T, url string, fn func(context.Context, []byte) error) (*ChatCompletionResponse, error) {
	t.Helper()
	c, err := New("key", "gpt-4o", url, "", APITypeOpenAI, "", http.DefaultClient, "", nil)
	require.NoError(t, err)
	return c.CreateChat(ctx, &ChatRequest{Model: "gpt-4o", StreamingFunc: fn})
}

func TestStream_CutOff(t *testing.T) {
	llmtest.StreamCutOffs(t, llmtest.CutOffStream{
		ContentType: "text/event-stream",
		Partial:     helloChunk,
		Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
			_, err := streamChat(ctx, t, url, fn)
			return err
		},
	})
}

// The ticket's case: the vendor keeps sending chunks when a real deadline
// passes. Which goroutine noticed it first used to decide between an error
// and a partial answer without one.
func TestStream_DeadlineWhileVendorIsSending(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			_, _ = io.WriteString(w, helloChunk)
			_ = http.NewResponseController(w).Flush()
			time.Sleep(time.Millisecond)
		}
	}))
	defer srv.Close()

	// The deadline is set here, but a slow machine must not reach it before
	// the headers arrive: that error is a different one (sanitizeHTTPError).
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	chunks := 0
	_, err := streamChat(ctx, t, srv.URL, func(context.Context, []byte) error { chunks++; return nil })
	if chunks == 0 {
		t.Skip("the machine is too slow: no chunk within the deadline")
	}
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestStream_EndMarkers(t *testing.T) {
	const (
		finish = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}` + "\n\n"
		usage  = `data: {"choices":[{"index":0,"delta":{},"finish_reason":null}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\n"
		done   = "data: [DONE]\n\n"
	)
	for name, tc := range map[string]struct {
		body       string
		wantReason FinishReason
		wantErr    bool
	}{
		"finish reason and [DONE]":                 {body: helloChunk + finish + done, wantReason: "length"},
		"finish reason only":                       {body: helloChunk + finish, wantReason: "length"},
		"[DONE] only":                              {body: helloChunk + done},
		"usage chunk after the finish reason":      {body: helloChunk + finish + usage + done, wantReason: "length"},
		"neither":                                  {body: helloChunk, wantErr: true},
		"the string null is not a finish reason":   {body: strings.Replace(helloChunk, "null", `"null"`, 1), wantErr: true},
		"no event at all, such as a buffered body": {body: `{"choices":[]}`, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := parseStreamingChatResponse(context.Background(),
				&http.Response{Body: io.NopCloser(strings.NewReader(tc.body))},
				&ChatRequest{StreamingFunc: func(context.Context, []byte) error { return nil }})
			if tc.wantErr {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "hello", resp.Choices[0].Message.Content)
			assert.Equal(t, tc.wantReason, resp.Choices[0].FinishReason)
		})
	}
}

// The reader goroutine ends when the caller stops a stream that has more to say.
func TestStream_ReaderStopsWithTheCaller(t *testing.T) {
	stop := errors.New("stop")
	_, err := parseStreamingChatResponse(context.Background(),
		&http.Response{Body: io.NopCloser(strings.NewReader(strings.Repeat(helloChunk, 100)))},
		&ChatRequest{StreamingFunc: func(context.Context, []byte) error { return stop }})
	require.ErrorIs(t, err, stop)
	require.Eventually(t, func() bool {
		buf := make([]byte, 1<<20)
		return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "openaiclient.parseStreamingChatResponse")
	}, 10*time.Second, 5*time.Millisecond, "the reader goroutine leaked")
}
