package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGroupOwners(t *testing.T) {
	db := setupTestDB(t)
	group := &Group{Name: "Team A"}
	require.NoError(t, group.Create(db))
	other := &Group{Name: "Team B"}
	require.NoError(t, other.Create(db))
	var users []*User
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		u := &User{Email: email, Name: email}
		require.NoError(t, u.Create(db))
		users = append(users, u)
	}
	a, b, c := users[0], users[1], users[2]
	require.NoError(t, group.AddUser(db, a))
	require.NoError(t, group.AddUser(db, b))
	require.NoError(t, other.AddUser(db, c))

	owners := func(g *Group) []uint {
		ids, err := GroupOwnerIDs(db, g.ID)
		require.NoError(t, err)
		return ids
	}
	assert.Empty(t, owners(group))

	err := SetGroupOwners(db, group.ID, []uint{a.ID, c.ID})
	assert.ErrorIs(t, err, ErrGroupOwnerNotMember, "c is a member of another team only")
	assert.Empty(t, owners(group))

	require.NoError(t, SetGroupOwners(db, group.ID, []uint{b.ID, a.ID, a.ID}))
	assert.Equal(t, []uint{a.ID, b.ID}, owners(group))
	require.NoError(t, SetGroupOwners(db, other.ID, []uint{c.ID}))

	// Removing a member removes their ownership, and only theirs.
	require.NoError(t, group.RemoveUser(db, b))
	assert.Equal(t, []uint{a.ID}, owners(group))
	assert.Equal(t, []uint{c.ID}, owners(other))

	// So does replacing the members, from either side.
	require.NoError(t, group.AddUser(db, b))
	require.NoError(t, SetGroupOwners(db, group.ID, []uint{a.ID, b.ID}))
	require.NoError(t, group.ReplaceAssociation(db, "Users", []User{*b}))
	assert.Equal(t, []uint{b.ID}, owners(group))
	require.NoError(t, b.ReplaceGroupAssociation(db, []Group{*other}))
	assert.Empty(t, owners(group))
	require.NoError(t, SetGroupOwners(db, other.ID, []uint{b.ID, c.ID}))
	require.NoError(t, b.DeleteGroupAssociation(db))
	assert.Equal(t, []uint{c.ID}, owners(other))

	require.NoError(t, SetGroupOwners(db, other.ID, nil))
	assert.Empty(t, owners(other))

	// Clearing a team's associations clears its owners.
	require.NoError(t, SetGroupOwners(db, other.ID, []uint{c.ID}))
	require.NoError(t, other.ClearAssociations(db))
	assert.Empty(t, owners(other))
}
