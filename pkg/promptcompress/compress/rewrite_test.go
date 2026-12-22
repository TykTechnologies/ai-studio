package compress

import "testing"

// A rewrite that failed its post-check is an error, so a projection counts
// the turn as failed instead of as compressed; every other outcome is a body.
func TestRewritten(t *testing.T) {
	body := []byte(`{}`)
	if out, err := rewritten(body, Report{Outcome: OutcomeRejected, Reason: ReasonPostCheck}); err == nil || out != nil {
		t.Errorf("rejected: got %q, %v", out, err)
	}
	for _, o := range []Outcome{OutcomeCompressed, OutcomeUnchanged, OutcomeSkipped} {
		if out, err := rewritten(body, Report{Outcome: o}); err != nil || string(out) != string(body) {
			t.Errorf("%s: got %q, %v", o, out, err)
		}
	}
}
