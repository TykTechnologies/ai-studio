package ledger

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// pay sets what the last call cost: its list price, times a factor.
func (g *gateway) pay(times float64) {
	r := &g.rows.records[len(g.rows.records)-1]
	r.Cost = times * 10000 * (float64(r.PromptTokens)*testPrice.CPIT + float64(r.CacheReadPromptTokens)*testPrice.CacheReadPT +
		float64(r.CacheWritePromptTokens)*testPrice.CacheWritePT + float64(r.ResponseTokens)*testPrice.CPT)
}

func define(names ...string) (tools []obj) {
	for _, n := range names {
		tools = append(tools, obj{"name": n})
	}
	return tools
}

func TestMCPTools(t *testing.T) {
	g := newGateway(t)
	// A namespace, and servers the vendor connects to.
	g.tools = append(define("Read", "mcp__jira", "mcp__jira/search", "mcp__jira/edit", "mcp__wiki", "mcp__wiki/page"), obj{"type": "mcp"}, obj{"type": "mcp_toolset"})
	g.call(user("go"), toolCall("t1", "mcp__jira/search"))
	g.pay(1)
	// Its own rows are there, but not those of the call it builds on.
	g.call(user("go"), toolCall("t1", "mcp__jira/search"), toolResult("t1", "x"), assistant("a"))
	g.call(user("go"), toolCall("t1", "mcp__jira/search"), toolResult("t1", "x"), assistant("a"), user("b"), toolCall("t2", "mcp__wiki/page"))
	g.lost[2] = true

	called := map[string]bool{}
	var cost int64
	for _, m := range rawLedger(g.arrived()).mcpTools(nil) {
		called[m.Name] = m.Called
		for _, u := range m.Defs {
			cost += u.CostNanos
		}
	}
	assert.Equal(t, map[string]bool{"mcp__jira": true, "mcp__jira/search": true, "mcp__jira/edit": false,
		"mcp__wiki": true, "mcp__wiki/page": true}, called, "a call that is not covered counts too")
	assert.Positive(t, cost)

	use := func(c contextledger.CategoryID, tool string) models.LedgerUsage {
		return models.LedgerUsage{CategoryID: c, Tool: tool, LedgerAmounts: models.LedgerAmounts{CostNanos: 1}}
	}
	rows := []models.LedgerUsage{use(contextledger.CategoryMCPToolDefs, "jira"), use(contextledger.CategoryMCPToolDefs, "wiki"),
		use(contextledger.CategoryMCPToolDefs, "mcp"), use(contextledger.CategoryMCPToolDefs, "toolset"),
		use(contextledger.CategoryToolCall, "jira"), use(contextledger.CategoryMCPToolDefs, models.LedgerOtherTools)}
	servers, known := mcpServers(rows)
	assert.True(t, known)
	require.Len(t, servers, 2)
	assert.Equal(t, []bool{true, false}, []bool{servers[0].Called, servers[1].Called})
	_, known = mcpServers(append(rows, use(contextledger.CategoryToolCall, models.LedgerOtherTools)))
	assert.False(t, known, "wiki may be among the others")
}
