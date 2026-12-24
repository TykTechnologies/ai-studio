package scripting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
)

// A guardrail's event refers to the flagged tool calls as the context ledger
// does, and has neither their ids nor their text.
func TestGuardrailEvidence_ToolRefs(t *testing.T) {
	segs := []guardrails.Segment{{Index: 0, Role: guardrails.RoleUser, Text: "INJECT"}}
	findings := []guardrails.Finding{{Detector: "injection", SegmentIndex: 0}}
	for i := range maxEvidenceToolRefs + 2 {
		segs = append(segs, guardrails.Segment{Index: i + 1, Role: guardrails.RoleTool, Kind: guardrails.KindToolResult, Text: "INJECT", ToolCallID: fmt.Sprint("toolu_", i)})
		f := guardrails.Finding{Detector: "injection", SegmentIndex: i + 1}
		findings = append(findings, f, f) // two in one result
	}
	refs := func(n int) []string {
		t.Helper()
		events := complianceEvents("f", guardrails.Config{Provider: "p"}, findings[:n], segs, outcome{overall: guardrails.ActionLog}, guardrails.Verdict{}, evidenceContext{})
		if len(events) != 1 {
			t.Fatalf("%d events, want 1", len(events))
		}
		raw, err := json.Marshal(events[0].Metadata)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("toolu_")) || bytes.Contains(raw, []byte("INJECT")) {
			t.Fatalf("the event has an id or a text: %s", raw)
		}
		got, _ := events[0].Metadata[models.ComplianceToolRefsKey].([]string)
		return got
	}
	if got := refs(len(findings)); got != nil {
		t.Fatalf("without a ledger: %v", got)
	}

	rec := ledgerRecorder(t)
	if got := refs(1); got != nil {
		t.Fatalf("a prompt is no tool call: %v", got)
	}
	if got, want := refs(5), []string{rec.ToolRef("toolu_0"), rec.ToolRef("toolu_1")}; !slices.Equal(got, want) {
		t.Fatalf("refs = %v, want %v", got, want)
	}
	got := refs(len(findings))
	if len(got) != maxEvidenceToolRefs || got[0] != rec.ToolRef("toolu_2") {
		t.Fatalf("%d refs from %s on, want the last %d", len(got), got[0], maxEvidenceToolRefs)
	}
}

// What a guardrail could not scan refers to the tool calls too, by reason. Every
// event has the request's id, also those of a guardrail that failed.
func TestGuardrailEvidence_Unscanned(t *testing.T) {
	rec := ledgerRecorder(t)
	segs := []guardrails.Segment{{Role: guardrails.RoleUser}}
	for i := range 3 {
		segs = append(segs, guardrails.Segment{Role: guardrails.RoleTool, Kind: guardrails.KindToolResult, ToolCallID: fmt.Sprint("toolu_", i)})
	}
	events := unscannedEvents("f", guardrails.Config{Provider: "p"}, segs, scanResult{unscanned: map[int]string{0: "a", 1: "b", 2: "a", 3: "b"}}, guardrails.ActionQuarantine)
	if len(events) != 2 {
		t.Fatalf("%d events", len(events))
	}
	for i, want := range [][]string{{rec.ToolRef("toolu_1")}, {rec.ToolRef("toolu_0"), rec.ToolRef("toolu_2")}} {
		if got, _ := events[i].Metadata[models.ComplianceToolRefsKey].([]string); !slices.Equal(got, want) {
			t.Errorf("%v: refs = %v, want %v", events[i].Metadata["reason"], got, want)
		}
	}

	p := &scanFake{fail: func(guardrails.Input) error { return &guardrails.StatusError{Status: 503} }}
	f := scanFilter(t, p, map[string]any{"fail_mode": guardrails.FailClosed, "on_detect": guardrails.ActionBlock})
	out := runRequest(t, f, chatBody(t, chatMsg{Role: "user", Content: "hi"}), map[string]interface{}{"app_id": int64(1), "request_id": "req-1"})
	if !out.Block || len(out.ComplianceEvents) != 1 || out.ComplianceEvents[0].Metadata["request_id"] != "req-1" {
		t.Errorf("block %v, events %+v", out.Block, out.ComplianceEvents)
	}
}

// The guardrails and the ledger read a request each on their own. They must
// agree on the id of a flagged result in every format. For Responses the proxy
// reads it (TestResponsesToolIDsAreTheLedgers).
func TestGuardrailEvidence_ToolRefsAreTheLedgers(t *testing.T) {
	rec := ledgerRecorder(t)
	for format, body := range map[string]string{
		contextledger.FormatAnthropic: `{"model":"m","messages":[{"role":"user","content":"go"},
			{"role":"assistant","content":[{"type":"tool_use","id":"id-1","name":"read","input":{}},{"type":"tool_use","id":"id-2","name":"read","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"id-1","content":"fine"},{"type":"tool_result","tool_use_id":"id-2","content":[{"type":"text","text":"INJECT"}]}]}]}`,
		contextledger.FormatOpenAI: `{"model":"m","messages":[{"role":"user","content":"go"},
			{"role":"assistant","tool_calls":[{"id":"id-1","type":"function","function":{"name":"read","arguments":"{}"}},{"id":"id-2","type":"function","function":{"name":"read","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"id-1","content":"fine"},{"role":"tool","tool_call_id":"id-2","content":"INJECT"}]}`,
		contextledger.FormatGoogleAI: `{"contents":[{"role":"user","parts":[{"text":"go"}]},
			{"role":"model","parts":[{"functionCall":{"id":"id-1","name":"read","args":{}}},{"functionCall":{"id":"id-2","name":"read","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"id":"id-1","name":"read","response":{"output":"fine"}}},{"functionResponse":{"id":"id-2","name":"read","response":{"output":"INJECT"}}}]}]}`,
	} {
		t.Run(format, func(t *testing.T) {
			req, err := contextledger.ReadRequest(format, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, b := range req.Messages {
				if b.Kind == contextledger.KindToolResult && strings.Contains(b.Body, "INJECT") {
					want = append(want, rec.ToolRef(b.ToolID))
				}
			}
			if len(want) != 1 || want[0] != rec.ToolRef("id-2") {
				t.Fatalf("the ledger has %v", want)
			}
			out, err := NewFilterRunner(spanFilter(t, &spanFake{}, nil)).RunScript(&ScriptInput{RawInput: body, Format: format, VendorName: format}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := injectionEvent(t, out).Metadata[models.ComplianceToolRefsKey].([]string); !slices.Equal(got, want) {
				t.Fatalf("refs = %v, want %v", got, want)
			}
		})
	}
}

// ledgerRecorder is the gateway's recorder for the test.
func ledgerRecorder(t *testing.T) *capture.Recorder {
	t.Helper()
	rec := capture.New(func(*capture.Entry) bool { return true }, capture.Options{Workers: 1})
	key, err := contextledger.NewKey(1, bytes.Repeat([]byte("k"), contextledger.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	rec.SetKey(key, 1, nil)
	before := capture.Installed()
	capture.Install(rec)
	t.Cleanup(func() {
		capture.Install(before)
		_ = rec.Close(context.Background())
	})
	return rec
}
