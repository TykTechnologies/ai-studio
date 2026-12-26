package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

func TestIdentityUsageEndpoint(t *testing.T) {
	api, db := setupTestAPI(t)
	at := time.Now().UTC().Add(-time.Hour)
	agent := models.NewAnalyticsIdentity(&authidentity.IdentityContext{
		AppID: 7, AgentID: "7", UserID: 118, CredentialType: authidentity.CredentialJWT,
		AgentType: &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeToken},
	})
	require.NoError(t, db.Create(&[]models.LLMChatRecord{
		{AppID: 7, UserID: 3, Cost: 20000, Currency: "USD", TotalTokens: 5, TimeStamp: at, AnalyticsIdentity: agent},
		{AppID: 5, UserID: 11, Cost: 10000, Currency: "USD", TotalTokens: 7, TimeStamp: at},
	}).Error)
	base := "/api/v1/analytics/identity-usage?start_date=" + at.Format("2006-01-02") +
		"&end_date=" + time.Now().UTC().Add(24*time.Hour).Format("2006-01-02")

	var usage analytics.IdentityUsage
	w := performRequest(api.router, http.MethodGet, base+"&group_by=user_id", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usage))
	assert.Equal(t, "user_id", usage.GroupBy)
	require.Len(t, usage.Rows, 2)
	require.NotNil(t, usage.Rows[0].Key)
	assert.Equal(t, "118", *usage.Rows[0].Key, "the resolved user, not the App owner")
	assert.InDelta(t, 2.0, usage.Rows[0].Cost, 1e-9)
	assert.Nil(t, usage.Rows[1].Key)

	w = performRequest(api.router, http.MethodGet, base+"&group_by=agent_type_id&agent_id=7&user_id=118&agent_type_id=claude_code&agent_type_source=token&app_id=7", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usage))
	require.Len(t, usage.Rows, 1)
	assert.Equal(t, "claude_code", *usage.Rows[0].Key)

	w = performRequest(api.router, http.MethodGet, base+"&group_by=agent_type_id&agent_type_source=declared", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &usage))
	assert.Empty(t, usage.Rows, "no declared agent types")

	for _, q := range []string{"", "&group_by=app_id", "&group_by=agent_id&agent_type_source=verified", "&group_by=agent_id&agent_id=x", "&group_by=agent_id&user_id=-1",
		"&group_by=agent_id&agent_type_id=", "&group_by=agent_id&agent_type_id=a%20b", "&group_by=agent_id&app_id=x"} {
		w = performRequest(api.router, http.MethodGet, base+q, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, q)
	}
	const day = "/api/v1/analytics/identity-usage?group_by=agent_id&end_date=2026-03-02&start_date="
	w = performRequest(api.router, http.MethodGet, day+"2026-03-02", nil)
	assert.Equal(t, http.StatusOK, w.Code, "one day")
	w = performRequest(api.router, http.MethodGet, day+"2026-03-03", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "the end before the start")
	assert.Contains(t, w.Body.String(), "end_date must not be before start_date")
	w = performRequest(api.router, http.MethodGet, "/api/v1/analytics/identity-usage?group_by=agent_id", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}
