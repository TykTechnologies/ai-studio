//go:build enterprise
// +build enterprise

package projectse2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// A used-up budget that switches to a cheaper model does so on a Microgateway
// too: the cheaper model serves, at its price, until the hard limit refuses.
func TestE2E_BudgetDowngrade(t *testing.T) {
	const cheap = "gpt-4o-mini"
	var mu sync.Mutex
	var asked []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		asked = append(asked, req.Model)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"` + req.Model + `",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}`))
	}))
	t.Cleanup(upstream.Close)
	last := func() (string, int) {
		mu.Lock()
		defer mu.Unlock()
		if len(asked) == 0 {
			return "", 0
		}
		return asked[len(asked)-1], len(asked)
	}

	s := startStudio(t, studioDB(t))
	llm, app, key := agentOnLLM(t, s, "downgrade", models.OPENAI, upstream.URL+"/v1", model, "support")
	require.NoError(t, s.db.Create(&models.ModelPrice{ModelName: cheap, Vendor: string(models.OPENAI), CPT: 0.001, CPIT: 0.001, Currency: "USD"}).Error)
	// A request costs $0.10 with the model asked for and $0.01 with the cheaper one.
	require.NoError(t, s.db.Model(app).Update("monthly_budget", 0.15).Error)
	limit := 0.225
	_, err := s.svc.UpdateBudgetBehaviour(context.Background(), models.BudgetScopeApp, app.ID, func(b *models.BudgetBehaviour) {
		b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: cheap, HardLimit: &limit}
	})
	require.NoError(t, err)
	path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"

	run := func(e *hubEdge) (served []string) {
		t.Helper()
		budgets := e.sc.BudgetService.(*services.DatabaseBudgetService)
		spent := func() float64 {
			of, _, _ := budgets.CheckBudgetStatus(app.ID, nil, 0)
			return of
		}
		for range 12 {
			before := spent()
			code, body := e.post(t, key, path, chat())
			if code == http.StatusForbidden {
				assert.Contains(t, body, "budget")
				return served
			}
			require.Equal(t, http.StatusOK, code, body)
			m, _ := last()
			served = append(served, m)
			assert.Contains(t, body, `"model":"`+m+`"`)
			require.Eventually(t, func() bool { return spent() > before }, 10*time.Second, 10*time.Millisecond, "its spend is recorded after the answer")
		}
		t.Fatalf("never refused: %v", served)
		return nil
	}

	newer := startHubEdge(t, "edge-downgrade", s.addr)
	s.push(t, newer.id)
	p, old := budgetSync(t, s)
	newer.applyBudgetSync(t, p)
	assert.Equal(t, []string{model, model, cheap, cheap, cheap}, run(newer))
	_, before := last()
	code, _ := newer.post(t, key, path, chat())
	assert.Equal(t, http.StatusForbidden, code)
	_, after := last()
	assert.Equal(t, before, after, "a refused request does not reach the vendor")

	var row models.EdgeInstance
	require.NoError(t, s.db.First(&row, "edge_id = ?", newer.id).Error)
	assert.True(t, row.HasCapability(models.EdgeCapabilityBudgetDowngrade))

	// An edge from before the switch reads none of the new fields: it refuses from the
	// amount on, and never asks for the cheaper model.
	older := startHubEdge(t, "edge-before-downgrade", s.addr)
	s.push(t, older.id)
	older.applyBudgetSync(t, old)
	assert.Equal(t, []string{model, model}, run(older))
}
