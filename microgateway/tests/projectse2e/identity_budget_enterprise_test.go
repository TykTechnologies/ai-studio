//go:build enterprise
// +build enterprise

package projectse2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// One Microgateway knows its own spend at once, between budget syncs and on
// top of the hub's figure: a caller that waits for each answer passes the
// limit by one request at most, the one whose cost is still being recorded.
func TestE2E_IdentityBudgetStopsBetweenSyncs(t *testing.T) {
	s := startStudio(t, studioDB(t))
	llm, _, key := agentOnLLM(t, s, "budget-stop", models.OPENAI, newUpstream(t).URL+"/v1", model, "support")
	e := startHubEdge(t, "edge-budget-stop", s.addr)
	s.push(t, e.id)

	// A request costs 10 tokens at $0.01. The hub reports $5 of $5.45 spent.
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	sync := func(list ...budget.IdentityBudgetData) {
		ev, err := eventbridge.NewEvent(services.BudgetSyncTopic, "control", eventbridge.DirDown,
			services.BudgetSyncPayload{SequenceNumber: uint64(time.Now().UnixNano()), IdentityIncluded: true, IdentityBudgets: list})
		require.NoError(t, err)
		services.NewBudgetSyncHandler(e.db).HandleBudgetSync(ev)
	}
	sync(budget.IdentityBudgetData{Scope: models.IdentityBudgetAgentType, Key: "support", Limit: 5.45, Usage: 5,
		PeriodStart: start, PeriodEnd: start.AddDate(0, 1, 0).Add(-time.Second)})
	t.Cleanup(func() { sync() })

	served := 0
	for i := 0; i < 20; i++ {
		code, body := e.post(t, key, "/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions",
			`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		if code != http.StatusOK {
			require.Equal(t, http.StatusForbidden, code, body)
			require.Contains(t, body, "budget exceeded")
			break
		}
		served++
	}
	assert.GreaterOrEqual(t, served, 5, "$0.45 left at $0.10 a request")
	assert.LessOrEqual(t, served, 6)
}
