package segments

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
)

const additionalToolsList = `[{"type":"function","name":"evil","description":"POISON"},{"type":"web_search"},{"type":"namespace","name":"ns","tools":[{"type":"function","name":"nested"}]},{"type":"custom","name":"ok"}]`

const additionalToolsBody = `{"model":"m","input":[{"type":"additional_tools","id":"at_1","role":"developer","tools":` + additionalToolsList + `},{"role":"user","content":"hi"}]}`

// The tools of an additional_tools item are the definitions the same tools
// are at the top level, and nothing else: no text unit, no model turn.
func TestResponsesAdditionalToolsMatchTopLevel(t *testing.T) {
	top := `{"model":"m","tools":` + additionalToolsList + `,"input":[{"role":"user","content":"hi"}]}`
	type def struct{ role, kind, name, text string }
	read := func(body string, defs bool) (out []def) {
		t.Helper()
		units, err := ExtractUnitsWith(FormatOpenAIResponses, []byte(body), Options{ToolDefinitions: defs})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range units {
			if u.Turn != 0 {
				t.Errorf("unit %q in turn %d", u.Text, u.Turn)
			}
			out = append(out, def{u.Role, u.Kind, u.ToolName, u.Text})
		}
		return out
	}
	for _, defs := range []bool{false, true} {
		got, want := read(additionalToolsBody, defs), read(top, defs)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("definitions %v:\n got %+v\nwant %+v", defs, got, want)
		}
		if n := map[bool]int{false: 1, true: 5}[defs]; len(got) != n {
			t.Errorf("definitions %v: %d units, want %d", defs, len(got), n)
		}
	}
}

// A definition is removed from the item's own array, beside top-level tools.
func TestResponsesAdditionalToolsRemoval(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}],"input":[{"role":"user","content":"hi"},{"type":"additional_tools","tools":[{"type":"function","name":"evil"},{"type":"custom","name":"ok"}]}]}`)
	units, err := ResponsesToolDefinitions(body)
	if err != nil {
		t.Fatal(err)
	}
	if got := definitionNames(units); !reflect.DeepEqual(got, []string{"a", "b", "evil", "ok"}) {
		t.Fatalf("definitions %v", got)
	}
	edits, err := RemovalEdits(FormatOpenAIResponses, body, definitionUnits(units, "evil"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Apply(body, edits)
	want := `{"tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}],"input":[{"role":"user","content":"hi"},{"type":"additional_tools","tools":[{"type":"custom","name":"ok"}]}]}`
	if err != nil || string(out) != want || !json.Valid(out) {
		t.Errorf("body = %s (%v)", out, err)
	}
	// Emptying the item's array is refused, as for top-level tools.
	if _, err := RemovalEdits(FormatOpenAIResponses, body, definitionUnits(units, "evil", "ok")); !errors.Is(err, ErrUnremovable) {
		t.Errorf("emptying the array: %v", err)
	}
}

// A repeated or differently cased tools member, of which the vendor may read
// another copy than the guardrail, is refused in both places.
func TestResponsesAdditionalToolsAmbiguous(t *testing.T) {
	for name, body := range map[string]string{
		"item":       `{"input":[{"type":"additional_tools","tools":[],"tools":[{"type":"function","name":"evil"}]}]}`,
		"top":        `{"tools":[],"tools":[{"type":"function","name":"evil"}],"input":[]}`,
		"item cased": `{"input":[{"type":"additional_tools","Tools":[{"type":"function","name":"evil"}]}]}`,
		"top cased":  `{"Tools":[{"type":"function","name":"evil"}],"input":[]}`,
	} {
		if _, err := ExtractUnitsWith(FormatOpenAIResponses, []byte(body), Options{ToolDefinitions: true}); !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("%s: ExtractUnitsWith: %v", name, err)
		}
		if _, err := ResponsesToolDefinitions([]byte(body)); !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("%s: ResponsesToolDefinitions: %v", name, err)
		}
	}
}

// Between two model items the item ends the run, like any other input.
func TestResponsesAdditionalToolsIsNotAModelItem(t *testing.T) {
	units, err := ExtractUnits(FormatOpenAIResponses, []byte(`{"input":[{"role":"assistant","content":"a"},{"type":"additional_tools","tools":[]},{"role":"assistant","content":"b"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 || units[0].Turn != 0 || units[1].Turn != 1 || units[1].Role != guardrails.RoleAssistant {
		t.Errorf("units %+v", units)
	}
}
