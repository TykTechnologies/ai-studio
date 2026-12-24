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
	studiogrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	tas "github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

// tokenFor is a valid RS256 token issued at iat to client for the user
// subject, whose groups claim has groups.
func (p *revocationIDP) tokenFor(t *testing.T, client, subject string, iat time.Time, groups ...string) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(map[string]any{"iss": revocationIssuer, "aud": "api://gw", "tid": "t", "azp": client, "sub": subject,
		"groups": groups, "exp": time.Now().Add(time.Hour).Unix(), "iat": iat.Unix()})
	input := b64(h) + "." + b64(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, d[:])
	require.NoError(t, err)
	return "Bearer " + input + "." + b64(sig)
}

// TAS-84 znqr.312: a user's groups follow the newest token on the first
// request with it, with real edges and JWTs. A token without a group the
// user had narrows what the user may reach before the request is served,
// an older token gives nothing back, and one with a new group widens it.
// Another edge learns of each change by the push. While the control plane
// or its database is away, only tokens that change nothing are served.
func TestE2E_TokenUserGroups(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)

		// Each group reaches one LLM.
		llms, groups := map[string]uint{}, map[string]uint{}
		for _, name := range []string{"eng", "ops"} {
			llm := &models.LLM{Name: "llm-" + name, Vendor: models.OPENAI, PrivacyScore: 50, Active: true}
			require.NoError(t, a.db.Create(llm).Error)
			cat := &models.Catalogue{Name: "catalogue " + name, LLMs: []models.LLM{*llm}}
			require.NoError(t, a.db.Create(cat).Error)
			g := &models.Group{Name: name, Catalogues: []models.Catalogue{*cat}}
			require.NoError(t, a.db.Create(g).Error)
			llms[name], groups[name] = llm.ID, g.ID
		}
		studio.issuer.GroupsClaim, studio.issuer.GroupMapping = "groups", groups
		require.NoError(t, a.db.Save(studio.issuer).Error)
		agent, _ := studio.bind(t, "agent")
		require.NoError(t, a.db.Model(agent).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		alice := &models.User{Email: "alice@example.test", Name: "Alice"}
		require.NoError(t, a.db.Create(alice).Error)
		require.NoError(t, a.db.Create(&models.UserExternalIdentity{UserID: alice.ID, IssuerID: studio.issuer.ID, Subject: "alice",
			Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: studio.issuer.LinkKey()}).Error)

		svc := coresvc.NewService(a.db)
		svc.SetEventBus(a.server.GetEventBus())
		validator := tas.UserTokenValidatorOf(tas.NewService(tas.DepsFor(svc)))
		require.NotNil(t, validator)
		a.server.SetTokenUserResolver(svc, validator)

		fwd, fwd2 := newForwarder(t, a.addr), newForwarder(t, a.addr)
		one := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		two := startTokenEdge(t, "edge-2", filepath.Join(t.TempDir(), "edge-2.db"), fwd2)
		one.auth.SetTokenUserSyncer(one.client)
		two.auth.SetTokenUserSyncer(two.client)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")

		serve := func(e *tokenEdge, token string) error {
			auth, err := e.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
			if err == nil {
				assert.Equal(t, alice.ID, auth.ForUserID, "the agent acts for the user")
			}
			return err
		}
		// reach is what the edge lets alice reach, and stored what it has in
		// its database, right after, so that a restart keeps it.
		reach := func(e *tokenEdge) []uint {
			ent, _ := e.store.EntitlementsOf(alice.ID)
			if ent == nil {
				return nil // not pushed yet
			}
			return ent.LLMs
		}
		stored := func(e *tokenEdge) []uint {
			// Not with a second store: it would replace the agent lists of
			// the running edges, which are the process's, with the stored ones.
			var rows []database.TokenUserLink
			if err := e.db.Where("user_id = ?", alice.ID).Limit(1).Find(&rows).Error; !assert.NoError(t, err) || len(rows) == 0 {
				return nil
			}
			var ent delegation.Entitlements
			assert.NoError(t, json.Unmarshal([]byte(rows[0].Entitlements), &ent))
			return ent.LLMs
		}
		start := time.Now()
		at := func(ago time.Duration, g ...string) string {
			return idp.tokenFor(t, "agent", "alice", start.Add(-ago), g...)
		}

		both := at(3*time.Minute, "eng", "ops")
		require.Eventually(t, func() bool { return serve(one, both) == nil }, 5*time.Second, 20*time.Millisecond)
		assert.ElementsMatch(t, []uint{llms["eng"], llms["ops"]}, reach(one))
		pushed := func(want ...uint) {
			t.Helper()
			require.Eventually(t, func() bool { return assert.ObjectsAreEqual(want, reach(two)) }, 3*time.Second, 20*time.Millisecond, "the other edge learns of it by the push")
		}
		pushed(llms["eng"], llms["ops"])

		require.NoError(t, serve(one, at(2*time.Minute, "ops")))
		assert.Equal(t, []uint{llms["ops"]}, reach(one), "the removed group is gone with this very request")
		require.Eventually(t, func() bool { return assert.ObjectsAreEqual([]uint{llms["ops"]}, stored(one)) }, 3*time.Second, 20*time.Millisecond)
		pushed(llms["ops"])
		for _, e := range []*tokenEdge{one, two} {
			require.NoError(t, serve(e, both), "a token stays valid after the user's groups change")
			assert.Equal(t, []uint{llms["ops"]}, reach(e), "an older token gives nothing back")
		}

		require.NoError(t, serve(two, at(time.Minute, "eng")))
		assert.Equal(t, []uint{llms["eng"]}, reach(two), "the added group is there with this very request")

		// znqr.453: a token with a group that was given and removed again is
		// first used once a newer one was served elsewhere, without a
		// question. That one was reported, so the group does not come back.
		record := func() int64 {
			rec, err := models.FindUserTokenGroups(a.db, alice.ID)
			if err != nil || rec == nil {
				return 0
			}
			return rec.IssuedAt
		}
		require.Eventually(t, func() bool { return assert.ObjectsAreEqual([]uint{llms["eng"]}, reach(one)) }, 3*time.Second, 20*time.Millisecond)
		require.NoError(t, serve(one, at(30*time.Second, "eng")))
		require.Eventually(t, func() bool { return record() == start.Add(-30*time.Second).Unix() }, 5*time.Second, 20*time.Millisecond, "reported")
		require.NoError(t, serve(two, at(45*time.Second, "eng", "ops")))
		assert.Equal(t, []uint{llms["eng"]}, reach(two))
		var teams []uint
		require.NoError(t, a.db.Table("user_groups").Where("user_id = ?", alice.ID).Pluck("group_id", &teams).Error)
		assert.NotContains(t, teams, groups["ops"])

		current, narrower := at(0, "eng"), at(0, "none")
		require.NoError(t, serve(two, current))

		// An edge held by a headless control plane: a token that changes
		// nothing is served, one that does is not.
		headless := startReplica(t, sdb, "node-headless", func(c *studiogrpc.Config) { c.Headless = true })
		three := startTokenEdge(t, "edge-3", filepath.Join(t.TempDir(), "edge-3.db"), newForwarder(t, headless.addr))
		three.auth.SetTokenUserSyncer(three.client)
		waitOwner(t, a.db, "edge-3", "node-headless")
		require.Eventually(t, func() bool { return serve(three, current) == nil }, 5*time.Second, 20*time.Millisecond)
		err := serve(three, narrower)
		assert.ErrorIs(t, err, services.ErrTokenUserUnavailable)
		assert.ErrorContains(t, err, "headless control plane")
		assert.Equal(t, []uint{llms["eng"]}, reach(three))

		// Edge 2 loses the control plane; then the hub of edge 1 its database.
		fwd2.fail()
		unavailable := func(e *tokenEdge, what string) {
			t.Helper()
			assert.ErrorIs(t, serve(e, narrower), services.ErrTokenUserUnavailable, what)
			assert.NoError(t, serve(e, current), what+": a token that changes nothing is served")
			assert.Equal(t, []uint{llms["eng"]}, reach(e))
		}
		unavailable(two, "control plane away")
		require.Eventually(t, func() bool { return assert.ObjectsAreEqual([]uint{llms["eng"]}, reach(one)) }, 3*time.Second, 20*time.Millisecond)
		require.NoError(t, serve(one, current))
		const broken = "ALTER TABLE token_issuers RENAME TO token_issuers_away"
		require.NoError(t, a.db.Exec(broken).Error)
		unavailable(one, "the hub cannot read its database")
		require.NoError(t, a.db.Exec("ALTER TABLE token_issuers_away RENAME TO token_issuers").Error)
		require.NoError(t, serve(one, narrower), "the retry, once the hub can read again")
		assert.Empty(t, reach(one))
	})
}
