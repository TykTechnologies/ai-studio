package models

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The target's API shape names who put it up for approval (vhgj.220), so
// the UI can withhold Approve from that user: the user who re-pended it, or
// the creator for a target saved before submitted_by_user_id existed.
func TestWebhookTargetResponse_SubmittedByUserID(t *testing.T) {
	for _, tc := range []struct {
		name               string
		creator, submitter uint
		want               uint
	}{
		{"re-pended by another user", 1, 7, 7},
		{"created and submitted by the same user", 3, 3, 3},
		{"saved before the column existed", 4, 0, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := &WebhookTarget{ID: "t", CreatedByUserID: tc.creator, SubmittedByUserID: tc.submitter}
			raw, err := json.Marshal(target.ToResponse())
			require.NoError(t, err)
			var got map[string]any
			require.NoError(t, json.Unmarshal(raw, &got))
			assert.EqualValues(t, tc.want, got["submitted_by_user_id"])
		})
	}
}
