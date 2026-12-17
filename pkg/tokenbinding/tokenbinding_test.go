package tokenbinding

import (
	"testing"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHash(t *testing.T) {
	a := Table{{1, "t", "c1"}: 10, {2, "", "c2"}: 20}
	b := FromProto([]*pb.TokenBinding{{IssuerId: 2, ClientId: "c2", AppId: 20}, {IssuerId: 1, TenantId: "t", ClientId: "c1", AppId: 10}})
	assert.Equal(t, a.Hash(), b.Hash(), "order does not matter")
	assert.Len(t, a.Hash(), 64)
	assert.NotEqual(t, Table{}.Hash(), a.Hash())

	// Field boundaries are part of the hash.
	assert.NotEqual(t, Table{{1, "ab", "c"}: 1}.Hash(), Table{{1, "a", "bc"}: 1}.Hash())
	assert.NotEqual(t, Table{{1, "t", "c"}: 1}.Hash(), Table{{1, "t", "c"}: 2}.Hash(), "the App counts")
}

func TestDeltaAndApply(t *testing.T) {
	old := Table{{1, "t", "keep"}: 1, {1, "t", "move"}: 2, {1, "t", "gone"}: 3}
	updated := Table{{1, "t", "keep"}: 1, {1, "t", "move"}: 4, {2, "", "new"}: 5}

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
	got, err = Apply(Table{{9, "", "x"}: 9}, "whatever", Full(updated))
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

	table := Table{{1, "t", "c"}: 1}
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
	} {
		assert.NotEqual(t, h, UserLinksHash([]*pb.TokenUserLink{changed, b, c}), name)
	}
	assert.Equal(t, []*pb.TokenUserLink{a, b, c}, UserLinks([]*pb.TokenUserLink{c, b, nil, a}))
}
