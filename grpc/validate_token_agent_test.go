package grpc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// ValidateToken answers agent_suspended for the key of a suspended or
// revoked agent App, on or off, once the presented secret matched it
// (TAS-84 znqr.135); anything else is answered as before.
func TestControlServer_ValidateToken_SuspendedAgentKey(t *testing.T) {
	server, db := setupTestServer(t, nil)

	agent := func(secret, namespace, status string, keyActive bool) {
		t.Helper()
		cred := &models.Credential{KeyID: "kid-" + secret, Secret: secret, Active: true}
		require.NoError(t, db.Create(cred).Error)
		app := &models.App{Name: "agent " + secret, IsActive: true, CredentialID: cred.ID, Namespace: namespace, Kind: models.AppKindAgent}
		require.NoError(t, db.Create(app).Error)
		require.NoError(t, db.Model(app).UpdateColumn("agent_status", status).Error)
		if !keyActive {
			require.NoError(t, db.Model(cred).UpdateColumn("active", false).Error)
		}
	}
	agent("suspended-key-off", "", models.AgentStatusSuspended, false)
	agent("suspended-key-on", "", models.AgentStatusSuspended, true)
	agent("revoked-key-off", "", models.AgentStatusRevoked, false)
	agent("active-key-off", "", models.AgentStatusActive, false)
	agent("other-namespace", "elsewhere", models.AgentStatusSuspended, false)

	validate := func(token string) *pb.TokenValidationResponse {
		t.Helper()
		resp, err := server.ValidateToken(requestCtx("test"), &pb.TokenValidationRequest{Token: token, EdgeId: "edge-001", EdgeNamespace: "test"})
		require.NoError(t, err)
		require.False(t, resp.Valid, token)
		return resp
	}
	for _, token := range []string{"suspended-key-off", "suspended-key-on", "revoked-key-off"} {
		assert.Equal(t, AgentSuspendedMessage, validate(token).ErrorMessage, token)
	}
	// Not the agent's own matched key: answered as an unknown key, so the
	// answer tells nothing about other keys or namespaces.
	for _, token := range []string{"active-key-off", "other-namespace", "suspended-key-of", "no-such-key"} {
		assert.Equal(t, "Invalid token", validate(token).ErrorMessage, token)
	}
}
