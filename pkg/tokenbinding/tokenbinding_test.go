package tokenbinding

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestHash(t *testing.T) {
	a := Table{{1, "t", "c1"}: {AppID: 10}, {2, "", "c2"}: {AppID: 20}}
	b := FromProto([]*pb.TokenBinding{{IssuerId: 2, ClientId: "c2", AppId: 20}, {IssuerId: 1, TenantId: "t", ClientId: "c1", AppId: 10}})
	assert.Equal(t, a.Hash(), b.Hash(), "order does not matter")
	assert.Len(t, a.Hash(), 64)
	assert.NotEqual(t, Table{}.Hash(), a.Hash())

	// Field boundaries are part of the hash.
	assert.NotEqual(t, Table{{1, "ab", "c"}: {AppID: 1}}.Hash(), Table{{1, "a", "bc"}: {AppID: 1}}.Hash())
	assert.NotEqual(t, Table{{1, "t", "c"}: {AppID: 1}}.Hash(), Table{{1, "t", "c"}: {AppID: 2}}.Hash(), "the App counts")
}

func TestDeltaAndApply(t *testing.T) {
	old := Table{{1, "t", "keep"}: {AppID: 1}, {1, "t", "move"}: {AppID: 2}, {1, "t", "gone"}: {AppID: 3}}
	updated := Table{{1, "t", "keep"}: {AppID: 1}, {1, "t", "move"}: {AppID: 4}, {2, "", "new"}: {AppID: 5}}

	d := Delta(old, old.Hash(), updated)
	assert.False(t, d.Full)
	assert.Equal(t, old.Hash(), d.BaseHash)
	assert.Equal(t, updated.Hash(), d.Hash)
	assert.Len(t, d.Bindings, 2, "changed and added only")
	require.Len(t, d.Removed, 1)
	assert.Equal(t, "gone", d.Removed[0].ClientId)

	got, err := Apply(old, old.Hash(), d)
	require.NoError(t, err)
	assert.Equal(t, updated, got)
	assert.Len(t, old, 3, "the current table is not changed")

	// Onto another table: the full table is needed.
	_, err = Apply(updated, updated.Hash(), d)
	assert.ErrorIs(t, err, ErrNeedFull)
	// A delta whose result does not have its hash.
	bad := Delta(old, old.Hash(), updated)
	bad.Hash = Table{}.Hash()
	_, err = Apply(old, old.Hash(), bad)
	assert.ErrorIs(t, err, ErrNeedFull)

	// A full table replaces whatever is there.
	got, err = Apply(Table{{9, "", "x"}: {AppID: 9}}, "whatever", Full(updated))
	require.NoError(t, err)
	assert.Equal(t, updated, got)
	corrupt := Full(updated)
	corrupt.Hash = old.Hash()
	_, err = Apply(nil, "", corrupt)
	assert.Error(t, err)
}

// A nil message is refused and nil entries are skipped, without a panic.
// (Visor on #1256)
func TestNilEntries(t *testing.T) {
	_, err := Apply(Table{}, Table{}.Hash(), nil)
	assert.Error(t, err)

	table := Table{{1, "t", "c"}: {AppID: 1}}
	full := Full(table)
	full.Bindings = append(full.Bindings, nil)
	got, err := Apply(nil, "", full)
	require.NoError(t, err)
	assert.Equal(t, table, got)

	d := Delta(table, table.Hash(), Table{})
	d.Removed = append(d.Removed, nil)
	d.Bindings = append(d.Bindings, nil)
	got, err = Apply(table, table.Hash(), d)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The suspended agent list is sorted without repeats, and its hash does
// not depend on the order; the empty list has a hash of its own (TAS-124).
func TestAgentStatusHash(t *testing.T) {
	assert.Equal(t, []uint32{1, 3, 7}, AgentStatus([]uint32{7, 1, 3, 7, 1}))
	assert.Equal(t, AgentStatusHash([]uint32{3, 1}), AgentStatusHash([]uint32{1, 3, 3}))
	assert.NotEqual(t, AgentStatusHash([]uint32{1}), AgentStatusHash([]uint32{1, 3}))
	assert.NotEmpty(t, AgentStatusHash(nil))
	assert.NotEqual(t, AgentStatusHash(nil), AgentStatusHash([]uint32{0}))
}

// Both sides hash the SPIFFE bindings the same in any order, nil entries do
// not count and both fields do (TAS-84 znqr.401).
func TestSPIFFEBindingsHash(t *testing.T) {
	a, b := &pb.SPIFFEBinding{SpiffeId: "spiffe://example.org/a", AppId: 2}, &pb.SPIFFEBinding{SpiffeId: "spiffe://example.org/b", AppId: 1}
	h := SPIFFEBindingsHash([]*pb.SPIFFEBinding{a, b})
	assert.Equal(t, h, SPIFFEBindingsHash([]*pb.SPIFFEBinding{b, nil, a}))
	assert.Equal(t, []*pb.SPIFFEBinding{a, b}, SPIFFEBindings([]*pb.SPIFFEBinding{b, nil, a}))
	for name, other := range map[string][]*pb.SPIFFEBinding{
		"one less":     {a},
		"ID":           {a, {SpiffeId: "spiffe://example.org/c", AppId: 1}},
		"App":          {a, {SpiffeId: b.SpiffeId, AppId: 3}},
		"none":         nil,
		"Apps swapped": {{SpiffeId: a.SpiffeId, AppId: 1}, {SpiffeId: b.SpiffeId, AppId: 2}},
	} {
		assert.NotEqual(t, h, SPIFFEBindingsHash(other), name)
	}
	assert.Equal(t, "none", SPIFFEBindingsHash(nil))
	assert.Equal(t, "none", SPIFFEBindingsHash([]*pb.SPIFFEBinding{nil}))
}

// Both sides hash the user links the same in any order; nil entries and a
// repeated subject do not count, and every field does.
func TestUserLinksHash(t *testing.T) {
	a := &pb.TokenUserLink{IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1}
	b := &pb.TokenUserLink{IssuerId: 1, IssuerKey: "k", Subject: "bob", UserId: 43}
	c := &pb.TokenUserLink{IssuerId: 2, IssuerKey: "k2", Subject: "alice", UserId: 44}
	h := UserLinksHash([]*pb.TokenUserLink{a, b, c})
	assert.Equal(t, h, UserLinksHash([]*pb.TokenUserLink{c, nil, b, a, a}))
	assert.NotEmpty(t, UserLinksHash(nil))
	assert.NotEqual(t, UserLinksHash(nil), h)
	for name, changed := range map[string]*pb.TokenUserLink{
		"key":     {IssuerId: 1, IssuerKey: "other", Subject: "alice", UserId: 42, DefaultProjectId: 1},
		"user":    {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 99, DefaultProjectId: 1},
		"project": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 2},
		"member":  {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1, HasMemberApp: true},
		// A user without a project, App or entitlement: nothing else changes.
		"disabled": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1, Disabled: true},
		"unrestricted": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{Unrestricted: true}},
		"llms": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1}}},
		"datasources": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{DatasourceIds: []uint32{1}}},
		"tools": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{ToolIds: []uint32{1}}},
		"model routers": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{ModelRouterIds: []uint32{1}}},
		"semantic routers": {IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1,
			Entitlements: &pb.UserEntitlements{SemanticRouterIds: []uint32{1}}},
	} {
		assert.NotEqual(t, h, UserLinksHash([]*pb.TokenUserLink{changed, b, c}), name)
	}
	assert.Equal(t, []*pb.TokenUserLink{a, b, c}, UserLinks([]*pb.TokenUserLink{c, b, nil, a}))
}

// A link's entitlements convert both ways, normalized; none entitle to
// nothing, and the same entitlements in another order hash the same.
func TestUserLinkEntitlements(t *testing.T) {
	e := Entitlements(&pb.UserEntitlements{LlmIds: []uint32{3, 1, 3}, ToolIds: []uint32{7}})
	assert.Equal(t, []uint{1, 3}, e.LLMs)
	assert.Equal(t, &pb.UserEntitlements{LlmIds: []uint32{1, 3}, ToolIds: []uint32{7}}, EntitlementsPB(e))
	assert.False(t, Entitlements(nil).HasLLM(1))
	assert.False(t, Entitlements(nil).Unrestricted)
	assert.Nil(t, EntitlementsPB(nil))
	a := &pb.TokenUserLink{IssuerId: 1, Subject: "alice", Entitlements: &pb.UserEntitlements{LlmIds: []uint32{2, 1}}}
	b := &pb.TokenUserLink{IssuerId: 1, Subject: "alice", Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}}}
	assert.Equal(t, UserLinksHash([]*pb.TokenUserLink{a}), UserLinksHash([]*pb.TokenUserLink{b}))
}

// MCP servers are the preview's only: the edges serve none, so they never
// travel on a token user link (an edge is never sent another namespace's
// MCP server IDs).
func TestEntitlementsPBCarriesNoMCPServers(t *testing.T) {
	with := EntitlementsPB(&delegation.Entitlements{LLMs: []uint{1}, MCPServers: []uint{7, 8}})
	without := EntitlementsPB(&delegation.Entitlements{LLMs: []uint{1}})
	assert.True(t, proto.Equal(without, with))
}

// Which subjects an agent may assert is part of the hash: an edge that
// missed the change of it fetches the agents again.
func TestAgentsHash_SubjectAssertion(t *testing.T) {
	hash := func(may bool, pattern string) string {
		return AgentsHash([]*pb.AgentAppConfig{{AppId: 1, Status: "active", MayAssertSubject: may, AssertSubjectPattern: pattern}})
	}
	base := hash(true, "*@acme.com")
	if base != hash(true, "*@acme.com") {
		t.Error("the same agents have the same hash")
	}
	if base == hash(false, "*@acme.com") {
		t.Error("a permission taken away changes the hash")
	}
	if base == hash(true, "bob") || base == hash(true, "") {
		t.Error("another pattern changes the hash")
	}
}
