//go:build enterprise

package cluster

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// delegated is a valid RS256 token that client got for the user subject, with
// actor acting for them.
func (p *revocationIDP) delegated(t *testing.T, client, subject, actor string) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(map[string]any{"iss": revocationIssuer, "aud": "api://gw", "tid": "t", "azp": client, "sub": subject,
		"act": map[string]any{"sub": actor}, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()})
	input := b64(h) + "." + b64(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, d[:])
	require.NoError(t, err)
	return "Bearer " + input + "." + b64(sig)
}

// TAS-84 znqr.587: an agent approved after the edge's last configuration push
// serves a delegated token that names it as the actor, also when the token's
// client is bound to no App, without a push: the edge gets the agent's App
// from the control plane, which it asks once.
func TestE2E_ActorOfAnUnboundClientIsServedWithoutAPush(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		t.Cleanup(services.ForgetAgents)
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)
		svc := studioWriter(a)
		live, _ := studio.bind(t, "live") // shows that the edge validates tokens
		alice := &models.User{Email: "alice@example.test", Name: "Alice"}
		require.NoError(t, a.db.Create(alice).Error)
		require.NoError(t, a.db.Create(&models.UserExternalIdentity{UserID: alice.ID, IssuerID: studio.issuer.ID, Subject: "alice",
			Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: studio.issuer.LinkKey()}).Error)

		edge := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), newForwarder(t, a.addr))
		hub := &countingResolver{TokenClientResolver: edge.client}
		edge.auth.SetTokenClientResolver(hub)
		waitOwner(t, a.db, "edge-1", "node-a")
		require.Eventually(t, func() bool { return edge.accepts(idp.token(t, "live")) }, 5*time.Second, 20*time.Millisecond)
		require.Zero(t, hub.asked.Load(), "App %d came with the configuration", live.ID)

		for i, kind := range []string{models.AppBindingTokenSubject, models.AppBindingTokenClient} {
			name := "actor-" + kind
			// The client awaits an administrator's approval; the subject is
			// one they add to an agent that is active.
			waits := kind == models.AppBindingTokenClient
			app := hubKey(t, a.db, name, "key-"+name+"-0123456789abcdef0123456789abcdef", !waits)
			require.NoError(t, a.db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive,
				"is_active": !waits, "user_id": studio.admin.ID}).Error)
			binding := models.AppTokenBinding{AppID: app.ID, Kind: kind, IssuerID: studio.issuer.ID, TenantID: "t", ClientID: name}
			var err error
			if waits {
				_, _, err = svc.SetAppGovernanceState(app.ID, nil, map[string]string{coresvc.TokenClientPendingApprovalFlag: coresvc.TokenClientPendingApprovalValue}, "registered", "portal")
				require.NoError(t, err)
				require.NoError(t, svc.MarkPortalAgentRegistered(app.ID, "registered", "portal"))
				binding.ApprovalStatus = models.TokenBindingPending
				require.NoError(t, a.db.Create(&binding).Error)
				_, err = svc.ApproveTokenBinding(app.ID, studio.admin.ID)
			} else {
				_, err = svc.CreateAppBinding(app.ID, binding, studio.admin.ID)
			}
			require.NoError(t, err, kind)

			start := time.Now()
			token := idp.delegated(t, "coding-tool", "alice", name)
			var auth *services.TokenAuthentication
			served := assert.Eventually(t, func() bool {
				auth, err = edge.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
				return err == nil
			}, 10*time.Second, 20*time.Millisecond, "%s", kind)
			if !served {
				t.Logf("%s: last answer: %v", kind, err)
				continue
			}
			t.Logf("%s, %s: served %s after the approval, with %d question(s)", sdb.name, kind, time.Since(start).Round(time.Millisecond), hub.asked.Load())
			assert.Equal(t, app.ID, auth.AppID, "as the agent's App")
			assert.Equal(t, alice.ID, auth.ForUserID, "for the user")
			assert.Zero(t, auth.UserID, "never the user's own access")
			var held database.App
			require.NoError(t, edge.db.First(&held, app.ID).Error)
			require.True(t, edge.accepts(token))
			assert.EqualValues(t, i+1, hub.asked.Load(), "%s: asked once, and not again for an App it holds", kind)
		}
	})
}
