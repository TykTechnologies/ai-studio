package projectse2e

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// An unknown agent seen by a Microgateway is listed on the hub as
// discovered; made a custom type and pushed, the edge detects it, with its
// version, on /llm/ and /ai/. A version under the floor is flagged and
// served.
func TestE2E_CustomAgentType(t *testing.T) {
	db := studioDB(t)
	s := startStudio(t, db)
	require.NoError(t, analytics.Migrate(db))

	llm := &models.LLM{Name: "Custom Agents", Vendor: models.OPENAI, Active: true, APIEndpoint: newUpstream(t).URL + "/v1", APIKey: "upstream-key", DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, db.Create(llm).Error)
	const key = "custom-agents-e2e-key"
	cred := &models.Credential{KeyID: "custom-agents-key-id", Secret: key, Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "custom-agents", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, db.Create(app).Error)

	e := startHubEdge(t, "edge-custom-agents", s.addr)
	s.push(t, e.id)
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))
	// The hub and the edge share this process and its analytics handler: the
	// edge's is in place for its requests, the hub's for the pulses.
	edgeHandler := analytics.GetHandler()
	hub := analytics.NewDatabaseHandler(context.Background(), db, analytics.WithAgentTypeCatalog())
	t.Cleanup(hub.Stop)
	t.Cleanup(analytics.ResetHandler)
	release := func() {
		t.Helper()
		analytics.SetHandler(hub)
		defer analytics.SetHandler(edgeHandler)
		pulses.release(t)
	}
	sent := 0
	post := func(path, ua string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, e.baseURL+path+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("User-Agent", ua)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		sent++
		require.Eventually(t, func() bool { return pulses.count() == sent }, 10*time.Second, 20*time.Millisecond)
	}

	post("/ai/", "acme-cli/1.0.0 (host-17)")
	release()
	require.Empty(t, hubRecords(t, s, app.ID, 1)[0].AgentTypeID, "its name is not its agent type")
	catalog := coresvc.NewAgentTypeService(db, s.svc.SystemEvents)
	require.Eventually(t, func() bool {
		found, err := catalog.Get("acme_cli")
		return err == nil && found.Status == models.AgentTypeStatusDiscovered && found.Name == "acme-cli" && found.LastSeenVersion == "1.0.0"
	}, 30*time.Second, 100*time.Millisecond)

	name, pattern, floor := "Acme", "acme-*", "1.5"
	_, err := catalog.Create("acme_cli", coresvc.AgentTypeInput{Name: &name, UserAgentPattern: &pattern, MinVersion: &floor}, 1)
	require.NoError(t, err)
	// The hub reads the floor once a minute, and at its start.
	hub.Stop()
	hub = analytics.NewDatabaseHandler(context.Background(), db, analytics.WithAgentTypeCatalog())
	t.Cleanup(hub.Stop)
	require.Eventually(t, func() bool { return s.edgeStatus(t, e.id) == models.EdgeSyncStatusPending }, 10*time.Second, 50*time.Millisecond,
		"the change marks the edge pending")
	s.push(t, e.id)
	t.Cleanup(func() { // the matcher is the process's
		_ = catalog.Delete("acme_cli", 1)
		s.push(t, e.id)
	})

	post("/llm/rest/", "acme-cli/1.6.0 (host-17)")
	post("/ai/", "acme-cli/1.4.0 (host-17)")
	release()
	recs := hubRecords(t, s, app.ID, 3)
	type rec struct {
		id, version, source string
		flag                models.AgentVersionFlag
	}
	var got []rec
	for _, r := range recs[1:] {
		got = append(got, rec{r.AgentTypeID, r.AgentTypeVersion, r.AgentTypeSource, r.AgentVersionFlag})
	}
	assert.Equal(t, []rec{{"acme_cli", "1.6.0", "detected", ""}, {"acme_cli", "1.4.0", "detected", models.AgentVersionBelowMin}}, got)
}
