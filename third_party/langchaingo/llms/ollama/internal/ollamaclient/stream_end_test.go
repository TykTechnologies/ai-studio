package ollamaclient

// Tyk: a stream that is cut off is an error, never a complete answer (TAS-137).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/testing/llmtest"
)

func newTestClient(t *testing.T, server string) *Client {
	t.Helper()
	u, err := url.Parse(server)
	require.NoError(t, err)
	c, err := NewClient(u, http.DefaultClient)
	require.NoError(t, err)
	return c
}

func TestStream_CutOff(t *testing.T) {
	t.Run("chat", func(t *testing.T) {
		llmtest.StreamCutOffs(t, llmtest.CutOffStream{
			ContentType: "application/x-ndjson",
			Partial:     `{"message":{"role":"assistant","content":"hello"},"done":false}` + "\n",
			Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
				return newTestClient(t, url).GenerateChat(ctx, &ChatRequest{Stream: true}, func(r ChatResponse) error {
					return fn(ctx, []byte(r.Message.Content))
				})
			},
		})
	})
	t.Run("generate", func(t *testing.T) {
		llmtest.StreamCutOffs(t, llmtest.CutOffStream{
			ContentType: "application/x-ndjson",
			Partial:     `{"response":"hello","done":false}` + "\n",
			Call: func(ctx context.Context, url string, fn func(context.Context, []byte) error) error {
				return newTestClient(t, url).Generate(ctx, &GenerateRequest{}, func(r GenerateResponse) error {
					return fn(ctx, []byte(r.Response))
				})
			},
		})
	})
}

func TestStream_Ends(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		wantErr string
	}{
		"done": {http.StatusOK, `{"message":{"content":"hel"}}` + "\n" + `{"message":{"content":"lo"},"done":true,"eval_count":2}` + "\n", ""},
		"an error status without a body keeps the status": {http.StatusBadGateway, "", "502 Bad Gateway"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			for _, stream := range []bool{true, false} {
				text, evals := "", 0
				err := newTestClient(t, srv.URL).GenerateChat(context.Background(), &ChatRequest{Stream: stream}, func(r ChatResponse) error {
					text += r.Message.Content
					evals = r.EvalCount
					return nil
				})
				if tc.wantErr != "" {
					require.EqualError(t, err, tc.wantErr, "stream=%v", stream)
					continue
				}
				require.NoError(t, err, "stream=%v", stream)
				assert.Equal(t, "hello", text, "stream=%v", stream)
				assert.Equal(t, 2, evals, "stream=%v", stream)
			}
		})
	}
}

// A model pull has no done marker: its stream still ends with a plain close.
func TestPull_NeedsNoDoneMarker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"pulling"}` + "\n" + `{"status":"success"}` + "\n"))
	}))
	defer srv.Close()
	require.NoError(t, newTestClient(t, srv.URL).Pull(context.Background(), &PullRequest{}))
}
