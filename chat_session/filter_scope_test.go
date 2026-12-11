package chat_session

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// Every chat filter path runs its scripts with the chat's LLM as the request
// LLM, and a tool filter also with the tool's privacy score as a floor, so
// tyk.llm cannot send chat or tool data to a lower-privacy LLM (E-M1).
func TestChatFilters_ScopeCarriesChatLLM(t *testing.T) {
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	var seen []engine.ScriptScope
	engine.Register(func(_ []byte, in *engine.ScriptInput, _ services.ServiceInterface) (*engine.ScriptOutput, error) {
		if in.Scope == nil {
			t.Error("script ran without a scope")
		} else {
			seen = append(seen, *in.Scope)
		}
		return &engine.ScriptOutput{}, nil
	})

	svc := services.NewService(setupTestDB(t))
	reqFilter := &models.Filter{ID: 1, Kind: models.FilterKindScript, Script: []byte("req")}
	respFilter := &models.Filter{ID: 2, Kind: models.FilterKindScript, Script: []byte("resp"), ResponseFilter: true}
	cs := &ChatSession{
		id:      "s1",
		service: svc,
		filters: []*models.Filter{reqFilter, respFilter},
		files:   map[string]string{"a.txt": "file text"},
		chatRef: &models.Chat{ID: 3, LLM: &models.LLM{ID: 20}, LLMSettings: &models.LLMSettings{ModelName: "m"}},
	}
	expect := func(path string, want engine.ScriptScope) {
		t.Helper()
		if len(seen) == 0 {
			t.Fatalf("%s: no script ran", path)
		}
		got := seen[len(seen)-1]
		if got.RequestLLMID != want.RequestLLMID || got.MinPrivacyScore != want.MinPrivacyScore {
			t.Errorf("%s: scope = %+v, want request LLM %d and floor %d", path, got, want.RequestLLMID, want.MinPrivacyScore)
		}
		seen = nil
	}

	if _, stop := cs.runRequestFilters(context.Background(), "hi", filterPass{role: llms.ChatMessageTypeHuman}); stop != nil {
		t.Fatalf("request filters stopped: %+v", stop)
	}
	expect("request filter", engine.ScriptScope{RequestLLMID: 20})

	if _, ok := cs.scanFiles([]string{"a.txt"}); !ok {
		t.Fatal("file scan failed")
	}
	expect("file reference filter", engine.ScriptScope{RequestLLMID: 20})

	if _, _, err := ExecuteResponseFilters(context.Background(), cs.filters, svc, "answer", "openai", "m",
		false, false, 0, "", cs.id, 0, cs.chatRef.ID, cs.chatRef.LLM.ID); err != nil {
		t.Fatal(err)
	}
	expect("response filter", engine.ScriptScope{RequestLLMID: 20})

	id := scripting.ToolFilterIdentity{ToolID: 4, ToolName: "t", IsChat: true, PrivacyScore: 60, LLMID: 20}
	if _, block, err := scripting.RunToolInputFilters(context.Background(), []models.Filter{*reqFilter}, svc, scripting.ToolCallArgs{}, id); block != nil || err != nil {
		t.Fatalf("tool filter: block=%v err=%v", block, err)
	}
	expect("chat tool filter", engine.ScriptScope{RequestLLMID: 20, MinPrivacyScore: 60})

	id.LLMID = 0 // a REST or MCP tool call: the tool's score alone
	if _, block, err := scripting.RunToolInputFilters(context.Background(), []models.Filter{*reqFilter}, svc, scripting.ToolCallArgs{}, id); block != nil || err != nil {
		t.Fatalf("tool filter: block=%v err=%v", block, err)
	}
	expect("tool filter", engine.ScriptScope{MinPrivacyScore: 60})
}
