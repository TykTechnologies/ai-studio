package agenttrace

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

type failingProcessor struct{ fail func() }

func (f failingProcessor) Process(ev *Event) {
	ev.Parts[0].Data = []byte(rawCanary)
	ev.Parts = append(ev.Parts, PayloadPart{Part: PartResponse, ContentState: StateFull, Data: []byte(rawCanary)})
	f.fail()
}

// A processor that panics leaves an event with its metadata and no content, and
// an error that names the panic's type and place but not its value.
func TestProcessContent_Panic(t *testing.T) {
	t.Cleanup(func() { SetContentProcessor(nil) })
	var none []string
	for _, tc := range []struct {
		want, at string
		fail     func()
	}{
		{"string", "", func() { panic(rawCanary) }},
		{"*fmt.wrapError", "", func() { panic(fmt.Errorf("%s: %w", rawCanary, errors.ErrUnsupported)) }},
		{"runtime.boundsError", "", func() { _ = none[len(none)] }},
		{"string", "strings.Repeat:", func() { _ = strings.Repeat(rawCanary, len(none)-1) }}, // in a library
	} {
		want, fail := tc.want, tc.fail
		SetContentProcessor(failingProcessor{fail})
		ev := &Event{
			ToolName: "search", ErrorType: "timeout", ErrorMessage: rawCanary,
			Parts:         []PayloadPart{{Part: PartRequest, ContentState: StateFull, Bytes: 5, Data: []byte("first")}},
			Raw:           []RawPart{{Part: PartResponse, MediaType: "application/json", Bytes: 99, Data: []byte(rawCanary)}},
			GatewayEvents: []GatewayEvent{{Type: GatewayEventAttempt, Detail: rawCanary}},
		}
		err := ProcessContent(ev)
		var p *PanicError
		if !errors.As(err, &p) || p.Type != want || !strings.Contains(p.At, "TestProcessContent_Panic") {
			t.Fatalf("%s: err = %v", want, err)
		}
		if !strings.HasPrefix(p.At, tc.at) {
			t.Fatalf("%s: place = %s", want, p.At)
		}
		if strings.Contains(err.Error(), rawCanary) {
			t.Fatalf("%s: content in the error", want)
		}
		if ev.ToolName != "search" || ev.ErrorType != "timeout" || ev.ErrorMessage != "" || ev.Raw != nil || ev.GatewayEvents[0].Detail != "" {
			t.Fatalf("%s: event = %+v", want, ev)
		}
		if len(ev.Parts) != 2 || ev.Parts[0].Bytes != 5 || ev.Parts[1].Bytes != 99 {
			t.Fatalf("%s: parts = %+v", want, ev.Parts)
		}
		for _, part := range ev.Parts {
			if part.Data != nil || part.ContentState != StateDropped {
				t.Fatalf("%s: part = %+v", want, part)
			}
		}
		if err := ProcessContent(ev); err != nil {
			t.Fatalf("%s: processed twice: %v", want, err)
		}
	}
}
