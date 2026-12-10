package scripting

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// Each script filter runs with its own scope (E-M1): its ID and Workspace
// and the request's LLM, set from Go state, never from the script-visible
// input, and without changing the input the call site reuses for the next
// filter in the chain.
func TestScriptRunner_ScopeFromFilter(t *testing.T) {
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	var seen []*engine.ScriptScope
	engine.Register(func(_ []byte, in *engine.ScriptInput, _ services.ServiceInterface) (*engine.ScriptOutput, error) {
		seen = append(seen, in.Scope)
		return &engine.ScriptOutput{Payload: in.RawInput}, nil
	})

	in := &ScriptInput{RawInput: "hi", Context: map[string]interface{}{"llm_id": int64(9)}}
	a := &models.Filter{ID: 3, Kind: models.FilterKindScript, Script: []byte("a"), WorkspaceID: 7}
	b := &models.Filter{ID: 4, Kind: models.FilterKindScript, Script: []byte("b")}
	for _, f := range []*models.Filter{a, b} {
		if _, err := NewFilterRunner(f).RunScript(in, nil); err != nil {
			t.Fatal(err)
		}
	}
	if in.Scope != nil {
		t.Fatalf("the caller's input was scoped: %+v", in.Scope)
	}
	want := []engine.ScriptScope{
		{FilterID: 3, WorkspaceID: 7, RequestLLMID: 9},
		{FilterID: 4, WorkspaceID: 0, RequestLLMID: 9},
	}
	if len(seen) != 2 {
		t.Fatalf("ran %d times", len(seen))
	}
	for i, s := range seen {
		if s == nil || *s != want[i] {
			t.Errorf("run %d scope = %+v, want %+v", i, s, want[i])
		}
	}

	// A scope the caller set (the Test endpoint) is kept.
	set := &ScriptScope{FilterID: 1, WorkspaceID: 2, MinPrivacyScore: 50}
	if _, err := NewFilterRunner(a).RunScript(&ScriptInput{RawInput: "x", Scope: set}, nil); err != nil {
		t.Fatal(err)
	}
	if seen[2] != set {
		t.Errorf("caller scope replaced: %+v", seen[2])
	}
}
