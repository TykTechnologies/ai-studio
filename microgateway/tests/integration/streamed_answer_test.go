package integration

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A stream that answers a call the gateway takes for a buffered one is charged
// from the vendor's usage: Bedrock's streaming operation on /llm/rest, and a
// request whose second "Stream" member hides the first. So is a buffered
// InvokeModel answer, which is in the model's own format.
func TestGatewayTraffic_StreamedAnswerIsCharged(t *testing.T) {
	const converse = `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
	var frames bytes.Buffer
	for _, ev := range [][2]string{
		{"contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"hello"}}`},
		{"messageStop", `{"stopReason":"end_turn"}`},
		{"metadata", `{"usage":{"inputTokens":700,"outputTokens":500,"totalTokens":1200}}`},
	} {
		msg := eventstream.Message{Payload: []byte(ev[1])}
		msg.Headers.Set(":message-type", eventstream.StringValue("event"))
		msg.Headers.Set(":event-type", eventstream.StringValue(ev[0]))
		require.NoError(t, eventstream.NewEncoder().Encode(&frames, msg))
	}
	for name, tc := range map[string]struct {
		vendor, contentType, answer, path, body string
	}{
		"bedrock": {"bedrock", "application/vnd.amazon.eventstream", frames.String(), "/llm/rest/mock-openai/model/m/converse-stream", converse},
		"openai": {"openai", "text/event-stream",
			`data: {"model":"gpt-4","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":700,"completion_tokens":500,"total_tokens":1200}}` + "\n\ndata: [DONE]\n\n",
			"/llm/call/mock-openai/v1/chat/completions", `{"model":"gpt-4","stream":true,"Stream":false,"messages":[{"role":"user","content":"hi"}]}`},
		"bedrock invoke": {"bedrock", "application/json",
			`{"content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":700,"output_tokens":500}}`,
			"/llm/rest/mock-openai/model/m/invoke", `{"max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.answer)
			}))
			t.Cleanup(upstream.Close)
			var db *gorm.DB
			base, _ := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(d *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
				db = d
				require.NoError(t, d.Model(llm).Updates(map[string]any{"endpoint": upstream.URL, "vendor": tc.vendor,
					"metadata": `{"aws_access_key_id":"AKIDTEST","aws_secret_access_key":"not-a-real-key","aws_region":"us-east-1"}`}).Error)
			})
			req, err := http.NewRequest(http.MethodPost, base+tc.path, strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+trafficTestToken)
			if tc.vendor == "bedrock" {
				req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+trafficTestToken+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", got)
			assert.Equal(t, tc.answer, string(got))

			var events []mgwdb.AnalyticsEvent
			require.Eventually(t, func() bool {
				return db.Find(&events).Error == nil && len(events) > 0 && events[0].PromptTokens > 0
			}, 15*time.Second, 50*time.Millisecond, "no charge")
			require.Len(t, events, 1)
			assert.Equal(t, []int{700, 500}, []int{events[0].PromptTokens, events[0].ResponseTokens})
		})
	}
}
