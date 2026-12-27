package delegation

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEntitlements(t *testing.T) {
	e := (&Entitlements{LLMs: []uint{3, 1, 3}, Datasources: []uint{5}, Tools: []uint{7}, ModelRouters: []uint{9},
		SemanticRouters: []uint{11}, MCPServers: []uint{13}}).Normalize()
	assert.Equal(t, []uint{1, 3}, e.LLMs, "sorted, deduplicated")
	for k, id := range map[Kind]uint{KindLLM: 3, KindDatasource: 5, KindTool: 7, KindModelRouter: 9, KindSemanticRouter: 11, KindMCPServer: 13} {
		assert.True(t, e.Has(k, id), k)
		assert.False(t, e.Has(k, id+100), k)
	}
	assert.False(t, e.Has("other", 3), "an unknown kind")

	var none *Entitlements
	assert.False(t, none.HasLLM(1), "nil entitles to nothing")
	assert.False(t, (&Entitlements{}).HasTool(7), "the zero value entitles to nothing")
	assert.True(t, Unrestricted().Has(KindMCPServer, 99))

	var decoded Entitlements
	require.NoError(t, json.Unmarshal([]byte(`{"llms":[2]}`), &decoded))
	assert.False(t, decoded.Unrestricted, "a stored value without the flag is restricted")
}

func TestPreview(t *testing.T) {
	granted := []Resource{{KindLLM, 1, "Fast"}, {KindLLM, 2, "Big"}, {KindTool, 7, "Search"}}
	got := Preview(granted, (&Entitlements{LLMs: []uint{1}, Tools: []uint{7}}).Normalize())
	assert.Equal(t, []Permission{
		{Resource: granted[0], Entitled: true, Effective: true},
		{Resource: granted[1], Reason: ReasonNotEntitled},
		{Resource: granted[2], Entitled: true, Effective: true},
	}, got)
	for _, p := range Preview(granted, nil) {
		assert.False(t, p.Effective, "no entitlements: nothing")
	}
}

// An MCP server is not served by the gateway: it keeps its result for a user
// no edge resolves, but an agent that is not served does not reach it either.
func TestRefuse(t *testing.T) {
	granted := []Resource{{Kind: KindLLM, ID: 1}, {Kind: KindMCPServer, ID: 2}, {Kind: KindMCPServer, ID: 3}}
	e := (&Entitlements{LLMs: []uint{1}, MCPServers: []uint{2}}).Normalize()
	llm, mcp, other := granted[0], granted[1], granted[2]
	for reason, want := range map[string][]Permission{
		ReasonNotProvisioned: {
			{Resource: llm, Entitled: true, Reason: ReasonNotProvisioned},
			{Resource: mcp, Entitled: true, Effective: true},
			{Resource: other, Reason: ReasonNotEntitled},
		},
		ReasonAgentSuspended: {
			{Resource: llm, Entitled: true, Reason: ReasonAgentSuspended},
			{Resource: mcp, Entitled: true, Reason: ReasonAgentSuspended},
			{Resource: other, Reason: ReasonAgentSuspended},
		},
	} {
		got := Preview(granted, e)
		Refuse(got, reason)
		assert.Equal(t, want, got, reason)
	}
}

// Decoded entitlements are normalized, so the lookups find what an
// unsorted encoding lists.
func TestEntitlementsDecodeNormalized(t *testing.T) {
	var e Entitlements
	require.NoError(t, json.Unmarshal([]byte(`{"llms":[9,3,3,1],"tools":[5,2]}`), &e))
	assert.Equal(t, []uint{1, 3, 9}, e.LLMs)
	assert.True(t, e.HasLLM(1))
	assert.True(t, e.HasTool(2))
	assert.False(t, e.Unrestricted)
	require.Error(t, json.Unmarshal([]byte(`{"llms":"x"}`), &e))
}
