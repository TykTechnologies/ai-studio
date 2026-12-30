//go:build enterprise
// +build enterprise

package projectse2e

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	studiogrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// noBlocks is a hub budget service that blocks no App.
type noBlocks struct{}

func (noBlocks) EdgeBlocks() (map[uint]string, error) { return nil, nil }
func (noBlocks) AnalyzeApps([]uint)                   {}

// budgetSync is what the hub sends now, as an edge that knows log-only budgets
// reads it and as an older one does.
func budgetSync(t *testing.T, s *studio) (newer, older services.BudgetSyncPayload) {
	t.Helper()
	bus := eventbridge.NewBus()
	got := make(chan []byte, 1)
	sub := bus.Subscribe(services.BudgetSyncTopic, func(ev eventbridge.Event) {
		select {
		case got <- ev.Payload:
		default:
		}
	})
	defer bus.Unsubscribe(sub)
	hub := studiogrpc.NewBudgetSyncService(s.db, bus)
	hub.SetEdgeBudgetSource(noBlocks{})
	hub.Start()
	defer hub.Stop()
	var payload []byte
	select {
	case payload = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no budget sync")
	}
	require.NoError(t, json.Unmarshal(payload, &newer))
	require.NotNil(t, newer.Settings)
	require.NoError(t, json.Unmarshal(payload, &older))
	older.Settings, older.LogOnlyIdentityBudgets = nil, nil
	return newer, older
}

func (e *hubEdge) applyBudgetSync(t *testing.T, p services.BudgetSyncPayload) {
	t.Helper()
	ev, err := eventbridge.NewEvent(services.BudgetSyncTopic, "control", eventbridge.DirDown, p)
	require.NoError(t, err)
	services.NewBudgetSyncHandler(e.db).HandleBudgetSync(ev)
}

// An edge that predates log-only budgets does not enforce one, and applies a
// change of mode from its next configuration. An edge that knows them reports what the
// budget would have refused, which the hub counts, and follows a change of mode
// with the next budget sync.
func TestE2E_LogOnlyBudget(t *testing.T) {
	s := startStudio(t, studioDB(t))
	analytics.SetComplianceEventsStored(s.svc.CountLogOnlyBudgetHits)
	t.Cleanup(func() { analytics.SetComplianceEventsStored(nil) })
	llm, app, key := agentOnLLM(t, s, "log-only", models.OPENAI, newUpstream(t).URL+"/v1", model, "support")
	require.NoError(t, s.db.Model(app).Update("monthly_budget", 0.15).Error) // a request costs $0.10
	ctx := context.Background()
	setMode := func(mode string) {
		t.Helper()
		_, err := s.svc.UpdateBudgetBehaviour(ctx, models.BudgetScopeApp, app.ID, func(b *models.BudgetBehaviour) { b.Mode = mode })
		require.NoError(t, err)
	}
	setMode(models.BudgetModeLogOnly)

	path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
	served := func(e *hubEdge, why string) {
		t.Helper()
		for range 5 {
			code, body := e.post(t, key, path, chat())
			require.Equal(t, http.StatusOK, code, "%s: %s", why, body)
			time.Sleep(150 * time.Millisecond) // its spend is recorded after the answer
		}
	}
	refused := func(e *hubEdge, why string) {
		t.Helper()
		var body string
		require.Eventually(t, func() bool {
			var code int
			code, body = e.post(t, key, path, chat())
			return code == http.StatusForbidden
		}, 10*time.Second, 100*time.Millisecond, why)
		assert.Contains(t, body, "budget")
	}

	// One edge at a time: they share this process's analytics handler, which
	// records their spend.
	older := startHubEdge(t, "edge-older", s.addr)
	s.push(t, older.id)
	sync := func() {
		t.Helper()
		_, p := budgetSync(t, s)
		older.applyBudgetSync(t, p)
	}
	sync()
	served(older, "an older edge, log-only")
	setMode(models.BudgetModeEnforce)
	sync()
	served(older, "an older edge has no budget until its next configuration")
	s.push(t, older.id)
	sync()
	refused(older, "an older edge with its new configuration")
	setMode(models.BudgetModeLogOnly)
	sync()
	refused(older, "an older edge enforces until its next configuration")
	s.push(t, older.id)
	sync()
	served(older, "an older edge, log-only again")
	older.stop()

	newer := startHubEdge(t, "edge-log-only", s.addr)
	s.push(t, newer.id)
	var row models.EdgeInstance
	require.NoError(t, s.db.First(&row, "edge_id = ?", newer.id).Error)
	require.True(t, row.HasCapability(models.EdgeCapabilityLogOnlyBudgets))
	pulses := &heldPulses{edge: newer.client}
	newer.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, newer.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 1, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))
	sync = func() {
		t.Helper()
		p, _ := budgetSync(t, s)
		newer.applyBudgetSync(t, p)
	}
	sync()
	served(newer, "log-only")
	setMode(models.BudgetModeEnforce)
	sync()
	refused(newer, "enforced again with the budget sync")
	setMode(models.BudgetModeLogOnly)
	sync()
	served(newer, "log-only with the budget sync")

	// The first hit is sent at once.
	require.Eventually(t, func() bool {
		pulses.mu.Lock()
		defer pulses.mu.Unlock()
		for _, p := range pulses.held {
			if len(p.ComplianceEvents) > 0 {
				return true
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(ctx, s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	require.Eventually(t, func() bool {
		hits, err := s.svc.LogOnlyBudgetHits(ctx, models.BudgetScopeApp, app.ID)
		return err == nil && hits != nil && hits.Count == 1
	}, 10*time.Second, 50*time.Millisecond)
	var ev models.ComplianceEvent
	require.NoError(t, s.db.First(&ev, "event_type = ?", budget.LogOnlyEvent).Error)
	assert.Equal(t, app.ID, ev.AppID)
}
