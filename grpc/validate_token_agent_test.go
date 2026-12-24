package grpc

import (
	"regexp"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ValidateToken answers agent_suspended for the key of a suspended or
// revoked agent App, on or off, once the presented secret matched it
// (TAS-84 znqr.135); anything else is answered as before.
func TestControlServer_ValidateToken_SuspendedAgentKey(t *testing.T) {
	server, db := setupTestServer(t, nil)

	ids := map[string]uint{}
	agent := func(secret, namespace, status string, keyActive bool) {
		t.Helper()
		cred := &models.Credential{KeyID: "kid-" + secret, Secret: secret, Active: true}
		require.NoError(t, db.Create(cred).Error)
		app := &models.App{Name: "agent " + secret, IsActive: true, CredentialID: cred.ID, Namespace: namespace, Kind: models.AppKindAgent}
		require.NoError(t, db.Create(app).Error)
		ids[secret] = app.ID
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
		resp := validate(token)
		assert.Equal(t, AgentSuspendedMessage, resp.ErrorMessage, token)
		assert.EqualValues(t, ids[token], resp.AppId, "%s: the edge learns whose refusal it is", token)
	}
	// Not the agent's own matched key: answered as an unknown key, so the
	// answer tells nothing about other keys or namespaces.
	for _, token := range []string{"active-key-off", "other-namespace", "suspended-key-of", "no-such-key"} {
		resp := validate(token)
		assert.Equal(t, "Invalid token", resp.ErrorMessage, token)
		assert.Zero(t, resp.AppId, token)
	}
}

// The suspended-key answer reads the credential without its secret column,
// so nothing is decrypted to give it (TAS-84 znqr.154), and a soft-deleted
// credential or agent App is answered as an unknown key.
func TestControlServer_ValidateToken_SuspendedAgentKeyReadsNoSecret(t *testing.T) {
	// The callback is registered before the server starts: its background
	// services (BudgetSyncService) query the same DB, and registering or
	// removing a gorm callback while it runs is a data race (nob0). The DB
	// is this test's own, so the callback is never removed.
	t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
	db := setupTestDB(t)
	var mu sync.Mutex
	var credentialReads []string
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:credential_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "credentials" {
			mu.Lock()
			credentialReads = append(credentialReads, tx.Statement.SQL.String())
			mu.Unlock()
		}
	}))
	server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: testAuthToken, MaxConcurrentStreams: 100}, db)
	require.NoError(t, err)
	t.Cleanup(server.Stop)

	agent := func(secret string) (*models.Credential, *models.App) {
		t.Helper()
		cred := &models.Credential{KeyID: "kid-" + secret, Secret: secret, Active: true}
		require.NoError(t, db.Create(cred).Error)
		app := &models.App{Name: "agent " + secret, IsActive: true, CredentialID: cred.ID, Kind: models.AppKindAgent}
		require.NoError(t, db.Create(app).Error)
		require.NoError(t, db.Model(app).UpdateColumn("agent_status", models.AgentStatusSuspended).Error)
		require.NoError(t, db.Model(cred).UpdateColumn("active", false).Error)
		return cred, app
	}
	agent("suspended-agent-key")
	goneCred, _ := agent("deleted-credential-key")
	_, goneApp := agent("deleted-app-key")
	require.NoError(t, db.Delete(goneCred).Error)
	require.NoError(t, db.Delete(goneApp).Error)

	mu.Lock()
	credentialReads = nil // the seeding's reads
	mu.Unlock()

	validate := func(token string) string {
		t.Helper()
		resp, err := server.ValidateToken(requestCtx("test"), &pb.TokenValidationRequest{Token: token, EdgeId: "edge-001", EdgeNamespace: "test"})
		require.NoError(t, err)
		require.False(t, resp.Valid, token)
		return resp.ErrorMessage
	}
	assert.Equal(t, AgentSuspendedMessage, validate("suspended-agent-key"))
	mu.Lock()
	reads := append([]string(nil), credentialReads...)
	mu.Unlock()
	require.NotEmpty(t, reads)
	secretColumn := regexp.MustCompile("(?i)[`\"\\s.,(]secret[`\"\\s,)]|\\*")
	for _, q := range reads {
		assert.NotRegexp(t, secretColumn, q+" ", "the secret column is not read: %s", q)
	}

	assert.Equal(t, "Invalid token", validate("deleted-credential-key"), "a soft-deleted credential")
	assert.Equal(t, "Invalid token", validate("deleted-app-key"), "a soft-deleted agent App")
}
