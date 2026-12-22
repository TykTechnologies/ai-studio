//go:build enterprise

package proxy

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Script filters cost no provider call, and still see what arrived of an
// answer whose client left in the middle of it.
func TestStreamHangUp_ScriptFiltersSeeWhatArrived(t *testing.T) {
	t.Parallel()
	// The last run has no chunk of its own, and the whole text.
	script := &models.Filter{Name: "script", ResponseFilter: true, Script: []byte(`text := import("text")
events := []
if input.raw_input == "" && text.contains(input.current_buffer, "FORBIDDEN") { events = [{event_type: "script.saw", severity: "info", description: "saw it"}] }
output := {block: false, message: "", payload: "", compliance_events: events}`)}
	cutShort(t, clientLeaves, "FORBIDDEN", http.StatusBadRequest, []string{"script.saw", "guardrail.forbidden"}, 1, networkResponseGuardrail(), script)
}
