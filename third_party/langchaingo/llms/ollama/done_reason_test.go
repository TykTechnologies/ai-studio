package ollama

// Tyk: the reason an answer ended with reaches the caller (TAS-137).

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

func TestGenerateContent_StopReason(t *testing.T) {
	for name, tc := range map[string]struct{ sent, want string }{
		"num_predict":            {`,"done_reason":"length"`, "length"},
		"stop":                   {`,"done_reason":"stop"`, "stop"},
		"an older server's done": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"hello"},"done":false}`+"\n"+
					`{"message":{"role":"assistant","content":""},"done":true`+tc.sent+`}`+"\n")
			}))
			defer srv.Close()
			llm, err := New(WithServerURL(srv.URL), WithModel("llama3"))
			require.NoError(t, err)
			for call, opts := range map[string][]llms.CallOption{
				"buffered": nil,
				"streamed": {llms.WithStreamingFunc(func(context.Context, []byte) error { return nil })},
			} {
				resp, err := llm.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hi")}, opts...)
				require.NoError(t, err, call)
				require.Len(t, resp.Choices, 1, call)
				assert.Equal(t, "hello", resp.Choices[0].Content, call)
				assert.Equal(t, tc.want, resp.Choices[0].StopReason, call)
			}
		})
	}
}
