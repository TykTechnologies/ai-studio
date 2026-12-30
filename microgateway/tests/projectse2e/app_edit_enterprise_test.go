//go:build enterprise

package projectse2e

import (
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// An App edit reaches a connected edge without a push, within
// EDGE_TOKEN_CACHE_TTL, however the client signs in: with the App's key, an
// identity provider's token or a Workload Authorization Grant's. What the App
// points to is staged: an LLM created since the last push is not served.
func TestE2E_AppEditsNeedNoPush(t *testing.T) {
	const ttl = 2 * time.Second
	s := newWAGStudio(t)
	up := newUpstream(t)
	newLLM := func(name string) *models.LLM {
		l := &models.LLM{Name: name, Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "k", DefaultModel: model, AllowInternalHost: true}
		require.NoError(t, s.db.Create(l).Error)
		return l
	}
	first, second := newLLM("First"), newLLM("Second")
	platform := s.issuer(t, "platform")
	idp := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: agentIssuerURL, JWKSURI: s.idp.URL + "/keys",
		Audience: agentAudience, TenantClaim: "tid", ClientIDClaim: "azp", SubjectClaim: "sub", PermissionsClaim: "roles",
		CABundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.idp.Certificate().Raw})), Enabled: true}
	require.NoError(t, s.db.Create(idp).Error)
	for _, l := range []*models.LLM{first, second} {
		require.NoError(t, s.db.Create(&models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: l.ID, Enabled: true,
			IssuerIDs: []uint{idp.ID}, AllowAppKeys: true}).Error)
	}

	edit := func(id, llm uint, budget *float64) {
		t.Helper()
		a, err := s.svc.GetAppByID(id)
		require.NoError(t, err)
		_, err = s.svc.UpdateApp(id, a.Name, a.Description, a.UserID, nil, []uint{llm}, nil, budget, a.BudgetStartDate, nil)
		require.NoError(t, err)
	}
	keyed, err := s.svc.CreateApp("Keyed", "", s.admin.ID, nil, []uint{first.ID}, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, s.svc.ActivateAppCredential(keyed.ID))
	keyed, err = s.svc.GetAppByID(keyed.ID)
	require.NoError(t, err)
	agent, err := s.svc.CreateApp("IdP agent", "", s.admin.ID, nil, []uint{first.ID}, nil, nil, nil, nil, coresvc.WithAgent(coresvc.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(s.svc, agent.ID))
	require.NoError(t, s.db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenClient, IssuerID: idp.ID,
		TenantID: "tenant-1", ClientID: "idp-client", ApprovalStatus: models.TokenBindingApproved}).Error)
	wag := s.approved(t, platform, "agent-1", "llm")

	clients := []struct {
		name, token string
		app         uint
	}{
		{"App key", keyed.Credential.Secret, keyed.ID},
		{"identity provider token", s.idp.token(t, "idp-client"), agent.ID},
		{"WAG token", wag.token, wag.app},
	}
	edit(wag.app, first.ID, nil)

	e := startHubEdge(t, "edge-app-edits", s.addr, func(c *config.Config) { c.HubSpoke.TokenCacheTTL = ttl })
	s.push(t, e.id)
	call := func(token string, l *models.LLM) int {
		code, _ := e.post(t, token, "/llm/rest/"+models.LLMRouteSlug(l.Name)+"/v1/chat/completions", chat())
		return code
	}
	becomes := func(status int, token string, l *models.LLM, msg string) {
		t.Helper()
		assert.Eventually(t, func() bool { return call(token, l) == status }, 5*ttl, 50*time.Millisecond, msg)
	}
	for _, c := range clients {
		becomes(http.StatusOK, c.token, first, c.name)
		require.Equal(t, http.StatusForbidden, call(c.token, second), c.name)
	}
	require.Eventually(t, func() bool { return s.edgeStatus(t, e.id) == models.EdgeSyncStatusInSync }, 10*time.Second, 50*time.Millisecond)

	for _, c := range clients {
		edit(c.app, second.ID, nil)
	}
	for _, c := range clients {
		becomes(http.StatusForbidden, c.token, first, c.name+": the removed LLM")
		becomes(http.StatusOK, c.token, second, c.name+": the added LLM")
	}

	unpushed := newLLM("Unpushed")
	for _, c := range clients {
		edit(c.app, unpushed.ID, nil)
	}
	for _, c := range clients {
		becomes(http.StatusForbidden, c.token, second, c.name+": removed, for an LLM the edge does not have")
		assert.NotEqual(t, http.StatusOK, call(c.token, unpushed), c.name+": the LLM waits for a push")
	}

	// A budget below what the App has spent, and then its reset.
	small := 0.15 // a request costs $0.10, and each App has had several
	for _, c := range clients {
		edit(c.app, second.ID, &small)
	}
	for _, c := range clients {
		assert.Eventually(t, func() bool {
			_, body := e.post(t, c.token, "/llm/rest/"+models.LLMRouteSlug(second.Name)+"/v1/chat/completions", chat())
			return strings.Contains(body, `"budget_exceeded"`)
		}, 5*ttl, 50*time.Millisecond, c.name+": its budget is spent")
		// The reset starts a period at the current second; spend is
		// counted from there.
		time.Sleep(time.Second)
		require.NoError(t, s.svc.ResetAppBudget(c.app))
		becomes(http.StatusOK, c.token, second, c.name+": its budget was reset")
	}

	// Studio goes away: tokens go on working with the Apps the edge holds.
	for _, c := range clients {
		edit(c.app, second.ID, nil)
	}
	time.Sleep(2 * ttl)
	for _, c := range clients {
		becomes(http.StatusOK, c.token, second, c.name)
	}
	s.stop()
	time.Sleep(ttl)
	for _, c := range clients[1:] {
		assert.Equal(t, http.StatusOK, call(c.token, second), c.name+", without Studio")
	}
}
