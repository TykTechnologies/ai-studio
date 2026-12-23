//go:build enterprise

package proxy

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Script filters cost no provider call, and still see what arrived of an
// answer cut short. One that cannot run then is recorded.
func TestStreamHangUp_ScriptFiltersSeeWhatArrived(t *testing.T) {
	t.Parallel()
	// The last run has no chunk of its own, and the whole text.
	script := &models.Filter{Name: "script", ResponseFilter: true, Script: []byte(`text := import("text")
events := []
if input.raw_input == "" && text.contains(input.current_buffer, "FORBIDDEN") { events = [{event_type: "script.saw", severity: "info", description: "saw it"}] }
output := {block: false, message: "", payload: "", compliance_events: events}`)}
	broken := &models.Filter{Name: "broken", ResponseFilter: true, Script: []byte(`output := {block: false, message: "", payload: ""}
if input.raw_input == "" { output = 1 / 0 }`)}
	for how, status := range map[string]int{clientLeaves: http.StatusBadRequest, vendorBreaks: http.StatusBadGateway} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			cutShort(t, how, "FORBIDDEN", status, []string{"script.saw", "guardrail.forbidden"}, 1, networkResponseGuardrail(), script)
		})
		t.Run(how+", script fails", func(t *testing.T) {
			t.Parallel()
			cutShort(t, how, "FORBIDDEN", status, []string{"filter.error", "guardrail.forbidden"}, 1, networkResponseGuardrail(), broken)
		})
	}
}
