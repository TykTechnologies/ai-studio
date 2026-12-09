package chat_session

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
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

func exposedSummary(tools map[string]models.Tool) map[string]string {
	out := map[string]string{}
	for name, o := range exposedOperations(tools) {
		out[name] = o.tool.Name + "/" + o.operation
	}
	return out
}

var validFunctionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// An operation keeps its name while no other tool in the chat has it; when
// tools share one, each is offered as <tool-slug>_<operation> (TAS-91, E5).
func TestExposedOperations(t *testing.T) {
	tools := map[string]models.Tool{
		"weather": restTool(1, "Weather", "getForecast,getAlerts"),
		"other":   restTool(2, "Other weather", "listCities, getAlerts"),
		"again":   restTool(1, "Weather", "getForecast,getAlerts"), // the same tool under a second key
		"ui":      {ID: 3, Name: "Forecast UI", ToolType: models.ToolTypeClient, AvailableOperations: "getForecast"},
	}
	assert.Equal(t, map[string]string{
		"weather_getAlerts":       "Weather/getAlerts",
		"other-weather_getAlerts": "Other weather/getAlerts",
		"listCities":              "Other weather/listCities",
		"weather_getForecast":     "Weather/getForecast",
		"forecast-ui_getForecast": "Forecast UI/getForecast",
	}, exposedSummary(tools))

	// A prefixed name never takes a plain one, and two tools whose slugs
	// make the same prefixed name still get distinct names.
	clash := map[string]models.Tool{
		"a":     restTool(1, "A", "op"),
		"b":     {ID: 2, Name: "B", Slug: "a", ToolType: models.ToolTypeREST, AvailableOperations: "op"},
		"plain": restTool(3, "Plain", "a_op"),
	}
	got := exposedSummary(clash)
	require.Len(t, got, 3)
	assert.Equal(t, "Plain/a_op", got["a_op"])

	// Names need not be unique: two tools called the same are both offered.
	sameName := exposedOperations(map[string]models.Tool{
		"1": restTool(1, "Twin", "op"),
		"2": restTool(2, "Twin", "op"),
	})
	require.Len(t, sameName, 2)
	ids := map[uint]bool{}
	for name, o := range sameName {
		assert.Regexp(t, validFunctionName, name)
		ids[o.tool.ID] = true
	}
	assert.Equal(t, map[uint]bool{1: true, 2: true}, ids)

	// Long names are cut to the vendors' limit and stay distinct.
	long := strings.Repeat("x", 70)
	names := exposedSummary(map[string]models.Tool{
		"1": restTool(1, "First tool", long+"/op?"),
		"2": restTool(2, "Second tool", long+"/op?"),
	})
	require.Len(t, names, 2)
	for name := range names {
		assert.Regexp(t, validFunctionName, name)
	}
}

// Two tools sharing an operation name each get their own calls, whichever
// order they joined the chat in, and neither is dropped: before, dispatch
// reached either of them (TAS-91, E5).
func TestSharedOperationReachesItsOwnTool(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	svc := services.NewService(db)
	owner := &models.User{Email: "shared-op@test.com", Name: "Shared op", IsAdmin: true}
	require.NoError(t, owner.Create(db))

	var hitsA, hitsB atomic.Int32
	var lastRequestID atomic.Value
	upstream := func(hits *atomic.Int32) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			lastRequestID.Store(r.Header.Get("X-Request-Id"))
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	spec := func(url string) string {
		return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"%s"}],`+
			`"paths":{"/x":{"post":{"operationId":"sendData","parameters":[{"name":"X-Request-Id","in":"header","schema":{"type":"string"}}],`+
			`"responses":{"200":{"description":"OK"}}}}}}`, url)))
	}
	mk := func(name, url string) *models.Tool {
		created, err := svc.CreateTool(name, "d", models.ToolTypeREST, spec(url), 0, "", "")
		require.NoError(t, err)
		require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", created.ID).
			Updates(map[string]any{"available_operations": "sendData", "allow_internal_host": true}).Error)
		loaded, err := svc.GetToolByID(created.ID)
		require.NoError(t, err)
		return loaded
	}
	toolA := mk("Tenant A", upstream(&hitsA).URL)
	toolB := mk("Tenant B", upstream(&hitsB).URL)

	newSession := func(t *testing.T, defaults []*models.Tool) *ChatSession {
		uid, sid := owner.ID, "shared-op-"+t.Name()
		chatRef := &models.Chat{ID: 1, Name: "Chat", LLMSettings: &models.LLMSettings{ModelName: "dummy"},
			LLM: &models.LLM{Name: "Dummy LLM", Vendor: models.MOCK_VENDOR}, DefaultTools: defaults}
		cs, err := NewChatSession(chatRef, ChatMessage, db, svc, nil, &uid, &sid)
		require.NoError(t, err)
		require.NoError(t, cs.initSession())
		return cs
	}
	add := func(t *testing.T, cs *ChatSession, tool *models.Tool) {
		c := *tool
		require.NoError(t, DecodeToolSpec(&c))
		require.NoError(t, cs.AddTool(c.Name, c))
	}
	call := func(cs *ChatSession, name string) string {
		// The declared header shows the call used the operation's real id:
		// under the offered name it would not be found in the spec.
		args := `{"headers":{"X-Request-Id":"` + name + `"}}`
		result := &llms.MessageContent{Role: llms.ChatMessageTypeTool}
		cs.handleToolCalls(context.Background(), &llms.ContentChoice{ToolCalls: []llms.ToolCall{{
			ID: "call_" + name, Type: "function", FunctionCall: &llms.FunctionCall{Name: name, Arguments: args},
		}}}, &llms.MessageContent{Role: llms.ChatMessageTypeAI}, result)
		require.Len(t, result.Parts, 1)
		return result.Parts[0].(llms.ToolCallResponse).Content
	}
	check := func(t *testing.T, cs *ChatSession) {
		defs, err := cs.prepareTools()
		require.NoError(t, err)
		var names []string
		for _, d := range defs {
			names = append(names, d.Function.Name)
		}
		sort.Strings(names)
		require.Equal(t, []string{"tenant-a_sendData", "tenant-b_sendData"}, names, "both tools offered")

		a0, b0 := hitsA.Load(), hitsB.Load()
		assert.NotContains(t, call(cs, "tenant-a_sendData"), "ERROR")
		assert.Equal(t, []int32{a0 + 1, b0}, []int32{hitsA.Load(), hitsB.Load()})
		assert.Equal(t, "tenant-a_sendData", lastRequestID.Load())
		assert.NotContains(t, call(cs, "tenant-b_sendData"), "ERROR")
		assert.Equal(t, []int32{a0 + 1, b0 + 1}, []int32{hitsA.Load(), hitsB.Load()})
		assert.Equal(t, "tenant-b_sendData", lastRequestID.Load())

		// A name from an older turn that no longer resolves is not found.
		assert.Contains(t, call(cs, "sendData"), "tool not found: sendData")
		assert.Equal(t, []int32{a0 + 1, b0 + 1}, []int32{hitsA.Load(), hitsB.Load()})
	}

	t.Run("A then B", func(t *testing.T) {
		cs := newSession(t, nil)
		add(t, cs, toolA)
		add(t, cs, toolB)
		check(t, cs)
	})
	t.Run("B then A", func(t *testing.T) {
		cs := newSession(t, nil)
		add(t, cs, toolB)
		add(t, cs, toolA)
		check(t, cs)
	})
	t.Run("defaults", func(t *testing.T) {
		cs := newSession(t, []*models.Tool{{ID: toolA.ID}, {ID: toolB.ID}})
		require.NoError(t, cs.handleDefaults())
		require.Len(t, cs.CurrentTools(), 2, "no default tool dropped")
		check(t, cs)
	})
	t.Run("alone it keeps its name", func(t *testing.T) {
		cs := newSession(t, nil)
		add(t, cs, toolA)
		a0 := hitsA.Load()
		call(cs, "sendData")
		assert.Equal(t, a0+1, hitsA.Load())
	})
}
