package agenttrace

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// failingProcessor writes content wherever a processor can, then panics.
type failingProcessor struct{}

func (failingProcessor) Process(ev *Event) {
	ev.Parts[0] = PayloadPart{Part: rawCanary, ContentState: StateFull, MediaType: rawCanary, Bytes: 1, Data: []byte(rawCanary)}
	ev.Parts = append(ev.Parts, PayloadPart{Part: PartResponse, ContentState: StateFull, Data: []byte(rawCanary)})
	ev.Attributes["gen_ai.prompt"] = rawCanary
	ev.Attributes["some.new.attribute"] = rawCanary
	panic(rawCanary)
}

// A caller that recovers a processor's panic has an event with its metadata as it
// was and no content, also when it then encodes the event.
func TestProcessContent_PanicLeavesNoContent(t *testing.T) {
	SetContentProcessor(failingProcessor{})
	t.Cleanup(func() { SetContentProcessor(nil) })
	ev := &Event{
		ToolName: "search", ErrorType: "timeout", ErrorMessage: rawCanary,
		Attributes: map[string]string{"http.request.method": "POST", "tyk.error.body": rawCanary},
		Parts: []PayloadPart{{Part: PartRequest, ContentState: StateFull, MediaType: "text/plain", Bytes: 5,
			Truncated: true, RedactionCount: 3, Fingerprint: Fingerprint{1}, Data: []byte(rawCanary)}},
		Raw:           []RawPart{{Part: PartResponse, MediaType: "application/json", Bytes: 99, Data: []byte(rawCanary)}},
		GatewayEvents: []GatewayEvent{{Type: GatewayEventAttempt, Detail: rawCanary}},
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		ProcessContent(ev)
	}()

	want := []PayloadPart{
		{Part: PartRequest, ContentState: StateDropped, MediaType: "text/plain", Bytes: 5, Truncated: true, RedactionCount: 3},
		{Part: PartResponse, ContentState: StateDropped, MediaType: "application/json", Bytes: 99},
	}
	if !reflect.DeepEqual(ev.Parts, want) {
		t.Errorf("parts = %+v", ev.Parts)
	}
	if !reflect.DeepEqual(ev.Attributes, map[string]string{"http.request.method": "POST"}) {
		t.Errorf("attributes = %v", ev.Attributes)
	}
	if ev.ToolName != "search" || ev.ErrorType != "timeout" || ev.Raw != nil || len(ev.GatewayEvents) != 1 {
		t.Errorf("event = %+v", ev)
	}
	if out := fmt.Sprintf("%+v", *ev); strings.Contains(out, rawCanary) {
		t.Errorf("content left in the event: %s", out)
	}
	ev.SetIdempotencyKey(SourceEmbedded)
	blob, _, err := EncodeStaged(ev) // does not run the processor again
	if err != nil || strings.Contains(string(blob), rawCanary) {
		t.Errorf("staged: %q, %v", blob, err)
	}
}
