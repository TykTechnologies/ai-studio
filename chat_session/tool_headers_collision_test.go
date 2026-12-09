package chat_session

import (
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/universalclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const headerParamSpec = `{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"https://tool.example.com"}],
"paths":{"/items":{"get":{"operationId":"listItems","parameters":[
  {"name":"X-Request-Id","in":"header","schema":{"type":"string"}}],
  "responses":{"200":{"description":"ok"}}}}}}`

// The model's arguments are steerable, so only the headers the operation
// declares are kept (TAS-91, C-L4).
func TestConvertLLMArgs_OnlyDeclaredHeaders(t *testing.T) {
	uid, sid := uint(1), "sid"
	cs, _ := NewChatSession(&models.Chat{}, ChatMessage, nil, nil, nil, &uid, &sid)
	uc, err := universalclient.NewClient([]byte(headerParamSpec), "")
	require.NoError(t, err)

	args := `{"headers": {"x-request-id": "r1", "X-Forwarded-For": "10.0.0.1", "X-User-Email": "admin@example.com"}, "limit": 5}`
	params, err := cs.convertLLMArgsToUniversalClientInputs([]byte(args), "listItems", uc)
	require.NoError(t, err)
	assert.Equal(t, map[string][]string{"X-Request-Id": {"r1"}}, params.Headers)
	assert.Equal(t, []string{"5"}, params.Parameters["limit"])
}

func restTool(id uint, name, ops string) models.Tool {
	return models.Tool{ID: id, Name: name, ToolType: models.ToolTypeREST, AvailableOperations: ops}
}

// Two tools giving the model the same operation name would leave it to
// chance which one a call reaches; the second is refused instead.
func TestOperationCollision(t *testing.T) {
	tools := map[string]models.Tool{"weather": restTool(1, "Weather", "getForecast,getAlerts")}

	err := operationCollisionLocked(tools, "other", restTool(2, "Other weather", "listCities, getAlerts"))
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrOperationCollision))
	assert.Contains(t, err.Error(), `"getAlerts"`)
	assert.Contains(t, err.Error(), `"Weather"`)

	assert.NoError(t, operationCollisionLocked(tools, "other", restTool(2, "Other", "listCities")))
	assert.NoError(t, operationCollisionLocked(tools, "weather", restTool(1, "Weather", "getForecast")), "the same tool again")
	assert.NoError(t, operationCollisionLocked(tools, "weather-again", restTool(1, "Weather", "getForecast")), "the same tool under another key")

	client := models.Tool{ID: 3, Name: "Forecast UI", ToolType: models.ToolTypeClient, AvailableOperations: "getForecast"}
	assert.ErrorIs(t, operationCollisionLocked(tools, "ui", client), ErrOperationCollision, "a client tool's operation counts too")
}
