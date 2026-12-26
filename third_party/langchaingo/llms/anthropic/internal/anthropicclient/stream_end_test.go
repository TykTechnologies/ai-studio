package anthropicclient

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/testing/llmtest"
)

const (
	partialMessage = `data: {"type":"message_start","message":{"id":"m","model":"claude","role":"assistant","type":"message","usage":{"input_tokens":3}}}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}

`
	messageDelta      = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}` + "\n\n"
	messageStop       = `data: {"type":"message_stop"}` + "\n\n"
	partialCompletion = `data: {"type":"completion","completion":"hello","stop_reason":null,"model":"claude-2"}` + "\n\n"
	completionStop    = `data: {"type":"completion","completion":"","stop_reason":"stop_sequence","model":"claude-2"}` + "\n\n"
)

func TestStream_CutOff(t *testing.T) {
	t.Run("messages", func(t *testing.T) {
		llmtest.StreamCutOffs(t, llmtest.CutOffStream{
			ContentType: "text/event-stream",
			Partial:     partialMessage,
			Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
				c, err := New("key", "claude", url)
				require.NoError(t, err)
				_, err = c.CreateMessage(ctx, &MessageRequest{Model: "claude", StreamingFunc: fn})
				return err
			},
		})
	})
	t.Run("completions", func(t *testing.T) {
		llmtest.StreamCutOffs(t, llmtest.CutOffStream{
			ContentType: "text/event-stream",
			Partial:     partialCompletion,
			Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
				c, err := New("key", "claude-2", url)
				require.NoError(t, err)
				_, err = c.CreateCompletion(ctx, &CompletionRequest{Model: "claude-2", Prompt: "hi", StreamingFunc: fn})
				return err
			},
		})
	})
}

// brokenAfter reads as s and then fails like a broken connection.
func brokenAfter(s string) *http.Response {
	return &http.Response{Body: io.NopCloser(io.MultiReader(strings.NewReader(s), brokenReader{}))}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestStream_EndMarkers(t *testing.T) {
	noop := func(context.Context, []byte) error { return nil }

	_, err := parseStreamingMessageResponse(context.Background(), brokenAfter(partialMessage+messageDelta), &messagePayload{StreamingFunc: noop})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a stop reason without message_stop is not the end")

	msg, err := parseStreamingMessageResponse(context.Background(), brokenAfter(partialMessage+messageDelta+messageStop), &messagePayload{StreamingFunc: noop})
	require.NoError(t, err, "the answer was complete before the connection broke")
	assert.Equal(t, "end_turn", msg.StopReason)
	assert.Equal(t, 1, msg.Usage.OutputTokens)
	require.Len(t, msg.Content, 1)
	assert.Equal(t, "hello", msg.Content[0].(*TextContent).Text)

	_, err = parseStreamingMessageResponse(context.Background(),
		brokenAfter(partialMessage+`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n\n"), &messagePayload{StreamingFunc: noop})
	require.ErrorContains(t, err, "received error event")
	require.ErrorContains(t, err, "Overloaded")

	comp, err := parseStreamingCompletionResponse(context.Background(), brokenAfter(partialCompletion+completionStop+"data: {}\n\n"), &completionPayload{StreamingFunc: noop})
	require.NoError(t, err)
	assert.Equal(t, CompletionResponsePayload{Completion: "hello", Model: "claude-2", StopReason: "stop_sequence"}, *comp)

	_, err = parseStreamingCompletionResponse(context.Background(), &http.Response{Body: http.NoBody}, &completionPayload{StreamingFunc: noop})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "an empty stream used to panic")
}
