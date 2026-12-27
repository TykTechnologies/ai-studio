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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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

// waitingAgent is an agent App that is not served yet: one registered in the
// portal, whose token client name awaits an administrator's approval, or
// (kind token_subject) an active one whose subject name is not bound yet.
func waitingAgent(t *testing.T, db *gorm.DB, studio *revocationStudio, kind, name string) *models.App {
	t.Helper()
	waits := kind == models.AppBindingTokenClient
	app := hubKey(t, db, name, "key-"+name+"-0123456789abcdef0123456789abcdef", !waits)
	require.NoError(t, db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive,
		"is_active": !waits, "user_id": studio.admin.ID}).Error)
	if waits {
		svc := &coresvc.Service{DB: db}
		_, _, err := svc.SetAppGovernanceState(app.ID, nil, map[string]string{coresvc.TokenClientPendingApprovalFlag: coresvc.TokenClientPendingApprovalValue}, "registered", "portal")
		require.NoError(t, err)
		require.NoError(t, svc.MarkPortalAgentRegistered(app.ID, "registered", "portal"))
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: kind, IssuerID: studio.issuer.ID, TenantID: "t", ClientID: name,
			ApprovalStatus: models.TokenBindingPending}).Error)
	}
	return app
}

// approveAgent has an administrator approve a waitingAgent's token client, or
// bind its token subject.
func approveAgent(t *testing.T, svc *coresvc.Service, studio *revocationStudio, app *models.App, kind, name string) {
	t.Helper()
	var err error
	if kind == models.AppBindingTokenClient {
		_, err = svc.ApproveTokenBinding(app.ID, studio.admin.ID)
	} else {
		_, err = svc.CreateAppBinding(app.ID, models.AppTokenBinding{AppID: app.ID, Kind: kind, IssuerID: studio.issuer.ID, TenantID: "t", ClientID: name}, studio.admin.ID)
	}
	require.NoError(t, err, kind)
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
			app := waitingAgent(t, a.db, studio, kind, name)
			approveAgent(t, svc, studio, app, kind, name)

			start := time.Now()
			token := idp.delegated(t, "coding-tool", "alice", name)
			var auth *services.TokenAuthentication
			var err error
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

// serveGateway serves edge's database with an assembled gateway, whose token
// authentication asks the control plane through clients, and returns its URL.
func serveGateway(t *testing.T, edge *tokenEdge, clients services.TokenClientResolver) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: encryptionKey, JWTSecret: "test-secret-key"},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
	}
	container, err := services.NewServiceContainer(edge.db, cfg)
	require.NoError(t, err)
	container.TokenBindings, container.TokenClients = edge.store, clients
	srv, err := server.New(cfg, container, "test", "test", "test")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("edge server exited: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	require.Eventually(t, func() bool {
		resp, err := http.Get(url + "/health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "the gateway never became healthy")
	return url
}

// TAS-84 znqr.587: the same through the proxy when the token's client is bound
// to another App. The request is that App's, held to the acting agent's grants
// too, so the edge needs the agent's App. One that is suspended, or whose App
// is switched off, is refused and not asked about.
func TestE2E_ActorOfAnotherAppsClientIsServedWithoutAPush(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP and the vendor are on 127.0.0.1
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		t.Cleanup(services.ForgetAgents)
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		var upstream atomic.Int32
		vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			upstream.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"1","object":"chat.completion","model":"gpt-4","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		}))
		t.Cleanup(vendor.Close)
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)
		svc := studioWriter(a)

		// The client's App and alice may use both LLMs, the agents only one.
		var llms []models.LLM
		for _, name := range []string{"shared", "app-only"} {
			llm := models.LLM{Name: name, Vendor: models.OPENAI, APIEndpoint: vendor.URL, DefaultModel: "gpt-4", PrivacyScore: 50, Active: true}
			require.NoError(t, a.db.Create(&llm).Error)
			require.NoError(t, a.db.Create(&models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: llm.ID, Enabled: true}).Error)
			llms = append(llms, llm)
		}
		client, _ := studio.bind(t, "live")
		require.NoError(t, a.db.Model(client).Association("LLMs").Append(&llms[0], &llms[1]))
		alice := &models.User{Email: "alice@example.test", Name: "Alice"}
		require.NoError(t, a.db.Create(alice).Error)
		require.NoError(t, a.db.Create(&models.UserExternalIdentity{UserID: alice.ID, IssuerID: studio.issuer.ID, Subject: "alice",
			Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: studio.issuer.LinkKey()}).Error)
		group := &models.Group{Name: "eng", Catalogues: []models.Catalogue{{Name: "eng", LLMs: llms}}}
		require.NoError(t, a.db.Create(group).Error)
		require.NoError(t, a.db.Model(alice).Association("Groups").Append(group))

		edge := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), newForwarder(t, a.addr))
		hub := &countingResolver{TokenClientResolver: edge.client}
		waitOwner(t, a.db, "edge-1", "node-a")
		require.Eventually(t, func() bool { return edge.accepts(idp.token(t, "live")) }, 5*time.Second, 20*time.Millisecond)
		url := serveGateway(t, edge, hub)
		call := func(token, llm string) (int, string) {
			t.Helper()
			req, err := http.NewRequest(http.MethodPost, url+"/llm/rest/"+llm+"/v1/chat/completions",
				strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
			require.NoError(t, err)
			req.Header.Set("Authorization", token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			return resp.StatusCode, string(body)
		}
		status, body := call(idp.token(t, "live"), "app-only")
		require.Equal(t, http.StatusOK, status, body)

		asked := int32(0)
		for _, kind := range []string{models.AppBindingTokenSubject, models.AppBindingTokenClient} {
			name := "actor-" + kind
			app := waitingAgent(t, a.db, studio, kind, name)
			require.NoError(t, a.db.Model(app).Association("LLMs").Append(&llms[0]))
			approveAgent(t, svc, studio, app, kind, name)
			require.Eventually(t, func() bool { return services.InstalledAgents().Agent(app.ID).Usable() }, 10*time.Second, 20*time.Millisecond, "%s: the edge knows the agent", kind)

			token := idp.delegated(t, "live", "alice", name)
			before := upstream.Load()
			ok := assert.Eventually(t, func() bool {
				status, body = call(token, "shared")
				return status == http.StatusOK
			}, 5*time.Second, 50*time.Millisecond, "%s", kind)
			if !ok {
				t.Logf("%s, %s: last answer %d %s, with %d question(s)", sdb.name, kind, status, body, hub.asked.Load())
				continue
			}
			asked++
			assert.Equal(t, before+1, upstream.Load())
			status, body = call(token, "app-only")
			assert.Equal(t, http.StatusForbidden, status, "%s: the agent may not use it: %s", kind, body)
			assert.Equal(t, before+1, upstream.Load())
			assert.Equal(t, asked, hub.asked.Load(), "%s: asked once, and not again for an App it holds", kind)
		}

		// Never served, and never asked about.
		for what, stop := range map[string]func(id uint) error{
			"suspended": func(id uint) error {
				_, err := svc.SetAgentStatus(id, models.AgentStatusSuspended, studio.admin.ID)
				return err
			},
			"switched off": func(id uint) error {
				_, err := svc.SetAppActive(id, false, studio.admin.ID)
				return err
			},
		} {
			for _, kind := range []string{models.AppBindingTokenSubject, models.AppBindingTokenClient} {
				name := strings.ReplaceAll(what, " ", "-") + "-" + kind
				app := waitingAgent(t, a.db, studio, kind, name)
				approveAgent(t, svc, studio, app, kind, name)
				require.NoError(t, stop(app.ID), what)
				require.Eventually(t, func() bool {
					agent := services.InstalledAgents().Agent(app.ID)
					return agent != nil && !agent.Usable()
				}, 10*time.Second, 20*time.Millisecond, "%s: the edge knows the agent", name)
				before, askedBefore := upstream.Load(), hub.asked.Load()
				status, body := call(idp.delegated(t, "live", "alice", name), "shared")
				assert.Equal(t, http.StatusForbidden, status, "%s: %s", name, body)
				assert.Contains(t, body, "agent_suspended", name)
				assert.Equal(t, before, upstream.Load(), name)
				assert.Equal(t, askedBefore, hub.asked.Load(), name)
			}
		}

		// Nor is one whose client still awaits approval: the edge does not
		// know it as an agent.
		waitingAgent(t, a.db, studio, models.AppBindingTokenClient, "pending")
		askedBefore := hub.asked.Load()
		_, _ = call(idp.delegated(t, "live", "alice", "pending"), "shared")
		assert.Equal(t, askedBefore, hub.asked.Load())
	})
}
