package plugins

import "testing"

// A guardrail's judge call and a classifier's keep their interaction type on the way to the hub;
// everything else an edge records is proxy traffic.
func TestPulseInteractionType(t *testing.T) {
	for in, want := range map[string]string{"guardrail_judge": "guardrail_judge", "context_classifier": "context_classifier", "": "proxy", "proxy": "proxy", "chat": "proxy"} {
		if got := pulseInteractionType(in); got != want {
			t.Errorf("pulseInteractionType(%q) = %q, want %q", in, got, want)
		}
	}
}
