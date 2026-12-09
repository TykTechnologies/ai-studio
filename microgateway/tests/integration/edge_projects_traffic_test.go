package integration

import (
	"bytes"
	"io"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// X-Tyk-Project through the assembled microgateway (midsommar-clean-uise.12):
// an App charged to a project accepts its own budget code, never forwards
// the header to the vendor, and names the project in the response; another
// code is refused before the vendor is called.
func TestGatewayTraffic_ProjectHeader(t *testing.T) {
	baseURL, backend := setupTrafficTestSeeded(t, config.GatewayConfig{}, func(db *gorm.DB, _ *mgwdb.LLM, app *mgwdb.App) {
		require.NoError(t, db.Model(app).Updates(map[string]interface{}{"project_id": 4, "project_code": "ENG-4"}).Error)
	})
	post := func(project string) (*http.Response, []byte) {
		req, err := http.NewRequest(http.MethodPost, baseURL+"/ai/mock-openai/v1/chat/completions",
			bytes.NewReader([]byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+trafficTestToken)
		req.Header.Set("X-Tyk-Project", project)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, body
	}

	resp, body := post("eng-4")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)
	assert.Equal(t, "ENG-4", resp.Header.Get("X-Tyk-Project"), "the response names the project")
	reqs := backend.GetRequests()
	require.NotEmpty(t, reqs)
	assert.Empty(t, reqs[len(reqs)-1].Headers.Get("X-Tyk-Project"), "the header never reaches the vendor")

	before := backend.GetRequestCount()
	resp, body = post("OTHER-1")
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	assert.Contains(t, string(body), "project_mismatch")
	assert.Equal(t, before, backend.GetRequestCount(), "a refused request does not reach the vendor")
}
