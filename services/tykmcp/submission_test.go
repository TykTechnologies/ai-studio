package tykmcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// How the proxy authenticates upstream, and with it the upstream's audience
// that it accepts, is an administrator's to set: a submission cannot.
func TestRegisterInputFromPayload_NoUpstreamIdentity(t *testing.T) {
	in := RegisterInputFromPayload(map[string]interface{}{
		"name": "Orders", "accepted_upstream_audiences": []interface{}{"api://up"},
		"upstream_identity": map[string]interface{}{"mode": "token_exchange", "token_exchange": map[string]interface{}{"audience": "api://up"}},
	})
	assert.Equal(t, "Orders", in.Name)
	assert.Nil(t, in.UpstreamIdentity)
	assert.Empty(t, in.AcceptedUpstreamAudiences)
}
