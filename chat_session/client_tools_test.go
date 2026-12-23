package chat_session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptedModel answers the first GenerateContent with a client tool call and
// every later one with plain text.
type scriptedModel struct {
	mu    sync.Mutex
	calls int
}

func (m *scriptedModel) GenerateContent(ctx context.Context, messages []llms.MessageContent, options ...llms.CallOption) (*llms.ContentResponse, error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mu.Unlock()
	if n == 1 {
		return &llms.ContentResponse{Choices: []*llms.ContentChoice{{
			Content: "Let me confirm.",
			ToolCalls: []llms.ToolCall{{ID: "call_1", Type: "function", FunctionCall: &llms.FunctionCall{
				Name: "ask-approval", Arguments: `{"action":"delete the report"}`,
			}}},
		}}}, nil
	}
	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: "Done, thanks for confirming."}}}, nil
}

func (m *scriptedModel) Call(ctx context.Context, prompt string, options ...llms.CallOption) (string, error) {
	return "title", nil
}

// setupSharedDB opens a named shared-cache in-memory SQLite database. The
// session goroutine writes on its own pooled connection, and a plain
// ":memory:" DSN would give it an empty database of its own.
func setupSharedDB(t *testing.T, name string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+name+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, models.InitModels(db))
	return db
}

func waitFor(t *testing.T, ch <-chan ChatEvent, kind string) ChatEvent {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Kind == EventError {
				t.Logf("error event: %s", ev.Data)
			}
			if ev.Kind == kind {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", kind)
		}
	}
}

func TestClientTools_ParkAndResume(t *testing.T) {
	db := setupSharedDB(t, "hitl1")
	svc := services.NewService(db)
	chat := &models.Chat{
		Name:          "HITL",
		LLM:           &models.LLM{Name: "Mock", Vendor: models.MOCK_VENDOR, PrivacyScore: 5, Active: true},
		LLMSettings:   &models.LLMSettings{ModelName: "dummy", MaxLength: 10000},
		SupportsTools: true,
	}
	require.NoError(t, chat.Create(db))
	user := uint(1)
	sessionID := "hitl-session"

	cs, err := NewChatSession(chat, ChatStream, db, svc, nil, &user, &sessionID)
	require.NoError(t, err)
	cs.SetOutputMode(OutputModeEvents)
	require.NoError(t, cs.Start())
	t.Cleanup(cs.Stop)

	model := &scriptedModel{}
	cs.setCaller(model)
	tool := models.Tool{
		ID: 7, Name: "Ask approval", Slug: "ask-approval", ToolType: models.ToolTypeClient,
		Description: "Ask the user to approve an action",
		OASSpec:     `{"parameters":{"type":"object","properties":{"action":{"type":"string"}}},"ui":{"kind":"approval"}}`,
	}
	cs.stateMu.Lock()
	cs.tools["ask-approval"] = tool
	cs.stateMu.Unlock()

	// The model sees the client tool as a function.
	defs, err := cs.prepareTools()
	require.NoError(t, err)
	require.Len(t, defs, 1)
	assert.Equal(t, "ask-approval", defs[0].Function.Name)

	infos := cs.ClientTools()
	require.Len(t, infos, 1)
	assert.Equal(t, "approval", infos[0].UI.Kind)

	// Turn 1: the model calls the client tool; the turn parks.
	events, unsub := cs.Subscribe("r1", 64)
	defer unsub()
	cs.Input() <- &models.UserMessage{Payload: "Please delete the report", RunID: "r1"}

	start := waitFor(t, events, EventToolCallStart)
	var sd ToolCallStartData
	require.NoError(t, json.Unmarshal(start.Data, &sd))
	assert.Equal(t, "call_1", sd.ToolCallID)
	assert.Equal(t, "ask-approval", sd.ToolName)

	fin := waitFor(t, events, EventFinish)
	var fd FinishData
	require.NoError(t, json.Unmarshal(fin.Data, &fd))
	assert.Equal(t, FinishToolCalls, fd.Reason)
	assert.True(t, cs.AwaitingClientTools())
	assert.Equal(t, []string{"call_1"}, cs.PendingClientCallIDs())

	rows, err := svc.GetCMessagesForSession(sessionID)
	require.NoError(t, err)
	// system prompt? none configured; human, ai text, ai tool-call request
	assert.Len(t, rows, 3)

	// Turn 2: the user answers; the model is called again with the result.
	events2, unsub2 := cs.Subscribe("r2", 64)
	defer unsub2()
	cs.Input() <- &models.UserMessage{RunID: "r2", ToolResults: []models.ToolResult{{ToolCallID: "call_1", Result: `{"approved":true}`}}}

	delta := waitFor(t, events2, EventTextDelta)
	var td TextDeltaData
	require.NoError(t, json.Unmarshal(delta.Data, &td))
	assert.Contains(t, td.Delta, "Done")

	fin2 := waitFor(t, events2, EventFinish)
	require.NoError(t, json.Unmarshal(fin2.Data, &fd))
	assert.Equal(t, FinishStop, fd.Reason)
	assert.False(t, cs.AwaitingClientTools())

	rows, err = svc.GetCMessagesForSession(sessionID)
	require.NoError(t, err)
	require.Len(t, rows, 5, "tool-response row and the follow-up reply were added")
	var last llms.MessageContent
	require.NoError(t, json.Unmarshal(rows[4].Content, &last))
	assert.Equal(t, llms.ChatMessageTypeAI, last.Role)
	var toolRow llms.MessageContent
	require.NoError(t, json.Unmarshal(rows[3].Content, &toolRow))
	assert.Equal(t, llms.ChatMessageTypeTool, toolRow.Role)
	resp, ok := toolRow.Parts[0].(llms.ToolCallResponse)
	require.True(t, ok)
	// Stored as a labelled envelope: the model sees user input, not a
	// trusted tool response.
	answer, isEnvelope := UnwrapClientAnswer(resp.Content)
	require.True(t, isEnvelope, resp.Content)
	assert.Equal(t, map[string]interface{}{"approved": true}, answer)
	assert.Contains(t, resp.Content, `"untrusted":true`)
}

func TestClientTools_AbandonedOnNextMessage(t *testing.T) {
	db := setupSharedDB(t, "hitl2")
	svc := services.NewService(db)
	chat := &models.Chat{
		Name:        "HITL2",
		LLM:         &models.LLM{Name: "Mock", Vendor: models.MOCK_VENDOR, PrivacyScore: 5, Active: true},
		LLMSettings: &models.LLMSettings{ModelName: "dummy", MaxLength: 10000},
	}
	require.NoError(t, chat.Create(db))
	user := uint(1)
	sessionID := "hitl-session-2"
	cs, err := NewChatSession(chat, ChatStream, db, svc, nil, &user, &sessionID)
	require.NoError(t, err)
	cs.SetOutputMode(OutputModeEvents)
	require.NoError(t, cs.Start())
	t.Cleanup(cs.Stop)
	cs.setCaller(&scriptedModel{})
	cs.stateMu.Lock()
	cs.tools["ask-approval"] = models.Tool{ID: 7, Name: "Ask approval", Slug: "ask-approval", ToolType: models.ToolTypeClient}
	cs.stateMu.Unlock()

	events, unsub := cs.Subscribe("r1", 64)
	defer unsub()
	cs.Input() <- &models.UserMessage{Payload: "go", RunID: "r1"}
	waitFor(t, events, EventFinish)
	require.True(t, cs.AwaitingClientTools())

	events2, unsub2 := cs.Subscribe("r2", 64)
	defer unsub2()
	cs.Input() <- &models.UserMessage{Payload: "never mind", RunID: "r2"}
	waitFor(t, events2, EventFinish)
	assert.False(t, cs.AwaitingClientTools())

	rows, err := svc.GetCMessagesForSession(sessionID)
	require.NoError(t, err)
	var toolRow llms.MessageContent
	require.NoError(t, json.Unmarshal(rows[3].Content, &toolRow))
	assert.Equal(t, llms.ChatMessageTypeTool, toolRow.Role, "the parked call was closed with an error result before the new turn")
	assert.Contains(t, toolRow.Parts[0].(llms.ToolCallResponse).Content, "did not respond")
}

// A tool picked in the chat window goes through DecodeToolSpec, like default
// tools. Client definitions are accepted base64-encoded (the API contract)
// and as raw JSON (how the built-in generative UI tool was first seeded);
// anything else still fails loudly.
func TestDecodeToolSpec(t *testing.T) {
	raw := `{"ui":{"kind":"present","title":"Generative UI"}}`

	t.Run("base64 client definition is decoded", func(t *testing.T) {
		tool := &models.Tool{ToolType: models.ToolTypeClient, OASSpec: base64.StdEncoding.EncodeToString([]byte(raw))}
		require.NoError(t, DecodeToolSpec(tool))
		assert.Equal(t, raw, tool.OASSpec)
	})

	t.Run("raw JSON client definition is kept", func(t *testing.T) {
		tool := &models.Tool{ToolType: models.ToolTypeClient, OASSpec: raw}
		require.NoError(t, DecodeToolSpec(tool))
		def, err := tool.ClientDefinition()
		require.NoError(t, err)
		assert.Equal(t, models.ClientToolKindPresent, def.UI.Kind)
	})

	t.Run("unreadable client definition fails", func(t *testing.T) {
		tool := &models.Tool{Name: "Ask", ToolType: models.ToolTypeClient, OASSpec: "{not json"}
		err := DecodeToolSpec(tool)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `client tool "Ask": invalid client tool definition`)
	})

	t.Run("REST spec must be base64", func(t *testing.T) {
		tool := &models.Tool{ToolType: models.ToolTypeREST, OASSpec: `{"openapi":"3.0.0"}`}
		assert.Error(t, DecodeToolSpec(tool))
		assert.Equal(t, `{"openapi":"3.0.0"}`, tool.OASSpec)
	})
}

// A default tool with a raw JSON client definition used to lose it: the
// base64 error was swallowed and the blanked spec fell back to an approval
// tool with no parameters, so generative UI never rendered.
func TestClientTools_DefaultToolKeepsRawDefinition(t *testing.T) {
	db := setupSharedDB(t, "hitl-default-raw")
	svc := services.NewService(db)
	owner := &models.User{Email: "raw@test.com", Name: "Raw", IsAdmin: true}
	require.NoError(t, owner.Create(db))
	_, err := models.GetOrCreateDefaultToolCatalogue(db)
	require.NoError(t, err)
	require.NoError(t, models.GetOrCreateDefaultClientTools(db))
	var present models.Tool
	require.NoError(t, db.Where("tool_type = ?", models.ToolTypeClient).First(&present).Error)
	raw := `{"parameters":null,"ui":{"kind":"present","title":"Generative UI"}}`
	require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", present.ID).UpdateColumn("oas_spec", raw).Error)

	chat := &models.Chat{
		Name:          "Raw default",
		LLM:           &models.LLM{Name: "Mock", Vendor: models.MOCK_VENDOR, PrivacyScore: 5},
		LLMSettings:   &models.LLMSettings{ModelName: "dummy", MaxLength: 10000},
		SupportsTools: true,
		DefaultTools:  []*models.Tool{&present},
	}
	require.NoError(t, chat.Create(db))
	sessionID := "hitl-default-raw-session"

	cs, err := NewChatSession(chat, ChatStream, db, svc, nil, &owner.ID, &sessionID)
	require.NoError(t, err)
	cs.SetOutputMode(OutputModeEvents)
	require.NoError(t, cs.Start())
	t.Cleanup(cs.Stop)

	infos := cs.ClientTools()
	require.Len(t, infos, 1)
	assert.Equal(t, models.PresentToolOperation, infos[0].Name)
	assert.Equal(t, models.ClientToolKindPresent, infos[0].UI.Kind)
	assert.Contains(t, infos[0].Schema["properties"], "component")
}

// A default tool whose spec cannot be decoded is left out; the chat room
// still starts with the tools that are sound.
func TestDefaultToolWithUndecodableSpecIsLeftOut(t *testing.T) {
	db := setupSharedDB(t, "default-tool-bad-spec")
	svc := services.NewService(db)
	owner := &models.User{Email: "badspec@test.com", Name: "Bad spec", IsAdmin: true}
	require.NoError(t, owner.Create(db))
	catalogue, err := models.GetOrCreateDefaultToolCatalogue(db)
	require.NoError(t, err)
	require.NoError(t, models.GetOrCreateDefaultClientTools(db))
	var present models.Tool
	require.NoError(t, db.Where("tool_type = ?", models.ToolTypeClient).First(&present).Error)

	broken := models.Tool{Name: "Broken REST", ToolType: models.ToolTypeREST, OASSpec: `{"openapi":"3.0.0"}`, Active: true}
	require.NoError(t, broken.Create(db))
	require.NoError(t, catalogue.AddTool(db, &broken))

	chat := &models.Chat{
		Name:          "Bad default",
		LLM:           &models.LLM{Name: "Mock", Vendor: models.MOCK_VENDOR, PrivacyScore: 5},
		LLMSettings:   &models.LLMSettings{ModelName: "dummy", MaxLength: 10000},
		SupportsTools: true,
		DefaultTools:  []*models.Tool{&broken, &present},
	}
	require.NoError(t, chat.Create(db))
	sessionID := "default-tool-bad-spec-session"

	cs, err := NewChatSession(chat, ChatStream, db, svc, nil, &owner.ID, &sessionID)
	require.NoError(t, err)
	cs.SetOutputMode(OutputModeEvents)
	require.NoError(t, cs.Start())
	t.Cleanup(cs.Stop)

	attached := cs.CurrentTools()
	require.Len(t, attached, 1)
	assert.Contains(t, attached, present.Name)
	assert.NotContains(t, attached, broken.Name)
}

// Turning an LLM's "Allow internal host" off reaches a session that is already
// open: the next turn is refused, with no restart. An unchanged LLM keeps the
// session's client, and a deactivated one fails the turn.
func TestUseCaller_InternalHostRevokedInOpenSession(t *testing.T) {
	netguardtest.BlockInternal(t)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`))
	}))
	defer upstream.Close()

	db := setupSharedDB(t, "caller-refresh")
	chat := &models.Chat{
		Name: "Refresh",
		LLM: &models.LLM{Name: "Internal", Vendor: models.OPENAI, APIKey: "k", APIEndpoint: upstream.URL,
			PrivacyScore: 5, Active: true, AllowInternalHost: true},
		LLMSettings: &models.LLMSettings{ModelName: "gpt-4o", MaxLength: 10000},
	}
	require.NoError(t, chat.Create(db))
	require.NotZero(t, chat.LLM.ID)
	cs := &ChatSession{db: db, chatRef: chat}
	original, err := cs.fetchDriver(nil)
	require.NoError(t, err)
	cs.setCaller(original)
	turn := func() (llms.Model, error) {
		caller, release, err := cs.useCaller()
		if err != nil {
			return nil, err
		}
		defer release()
		_, err = caller.GenerateContent(context.Background(), []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "hello")})
		return caller, err
	}

	caller, err := turn()
	require.NoError(t, err, "the switch on allows the internal endpoint")
	assert.Same(t, original, caller, "an unchanged LLM keeps the session's client")
	require.EqualValues(t, 1, hits.Load())

	time.Sleep(5 * time.Millisecond)
	require.NoError(t, db.Model(&models.LLM{}).Where("id = ?", chat.LLM.ID).Update("allow_internal_host", false).Error)
	_, err = turn()
	require.Error(t, err, "the next turn after the switch is turned off is refused")
	assert.EqualValues(t, 1, hits.Load(), "the refused turn never reaches the internal endpoint")

	time.Sleep(5 * time.Millisecond)
	require.NoError(t, db.Model(&models.LLM{}).Where("id = ?", chat.LLM.ID).Update("active", false).Error)
	_, _, err = cs.useCaller()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer available")
}
