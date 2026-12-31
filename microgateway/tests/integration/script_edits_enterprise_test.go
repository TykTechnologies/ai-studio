//go:build enterprise

package integration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Microgateway refuses a request that a filter script's edit can't be
// written into, and logs the same line as AI Studio.
func TestEdge_ScriptEditNotApplied(t *testing.T) {
	logs := &syncBuffer{}
	prevLevel := zerolog.GlobalLevel()
	t.Cleanup(func() {
		testLogs.set(nil)
		zerolog.SetGlobalLevel(prevLevel)
	})
	testLogs.set(logs)
	e := newEdgeE2E(t)
	zerolog.SetGlobalLevel(zerolog.InfoLevel)

	code, body, _ := e.post("/llm/rest/guarded/v1/responses", `{"model":"gpt-4","input":"HIDE THIS"}`)
	require.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Contains(t, string(body), "script_edit_not_applied")
	assert.Contains(t, string(body), "guard")
	assert.NotContains(t, string(body), "HIDE THIS")
	assert.Empty(t, e.vendor.body)

	var found []map[string]any
	for _, line := range logs.take(t) {
		text, err := json.Marshal(line)
		require.NoError(t, err)
		assert.NotContains(t, string(text), "HIDE THIS")
		if line["reason"] == "script_edit_not_applied" {
			found = append(found, line)
		}
	}
	require.Len(t, found, 1, "one line per refusal")
	line := found[0]
	assert.Equal(t, "warn", line["level"])
	assert.Equal(t, "guard", line["filter_name"])
	assert.Equal(t, float64(e.appID), line["app_id"])
	assert.NotEmpty(t, line["request_id"])
	assert.Equal(t, 1.0, line["messages_shown"])
	assert.Equal(t, 2.0, line["messages_returned"])
}
