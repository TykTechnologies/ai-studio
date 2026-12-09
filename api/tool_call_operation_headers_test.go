package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// POST /tools/:id/call-operation is open to anyone who may execute tools, so
// only the headers the operation declares reach it, as on the gateway's
// /tools endpoint and in chat (TAS-91, C-L4).
func TestCallToolOperation_OnlyDeclaredHeaders(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"%s"}],
"paths":{"/items":{"get":{"operationId":"listItems","parameters":[
  {"name":"X-Request-Id","in":"header","schema":{"type":"string"}}],
  "responses":{"200":{"description":"ok"}}}}}}`, upstream.URL)

	api, db := setupTestAPI(t)
	tool, err := api.service.CreateTool("Header tool", "d", models.ToolTypeREST,
		base64.StdEncoding.EncodeToString([]byte(spec)), 0, "", "")
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", tool.ID).Update("allow_internal_host", true).Error)

	body := map[string]any{"data": map[string]any{"type": "tool-operation", "attributes": map[string]any{
		"operation_id": "listItems",
		"headers": map[string][]string{
			"x-request-id":    {"r1"},
			"X-Forwarded-For": {"10.0.0.1"},
			"X-User-Email":    {"admin@example.com"},
		},
	}}}
	w := performRequest(api.router, "POST", fmt.Sprintf("/api/v1/tools/%d/call-operation", tool.ID), body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, got)
	assert.Equal(t, "r1", got.Get("X-Request-Id"), "a declared header is kept")
	assert.Empty(t, got.Get("X-Forwarded-For"), "an undeclared header is dropped")
	assert.Empty(t, got.Get("X-User-Email"), "an undeclared header is dropped")
}
