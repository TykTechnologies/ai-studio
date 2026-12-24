package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSortableOrder(t *testing.T) {
	for in, want := range map[string]string{
		"":              "profiles.id ASC",
		"-id":           "profiles.id DESC",
		"name":          "profiles.name ASC, profiles.id ASC",
		"-profile_type": "profiles.action_type DESC, profiles.id ASC",
		"provider_type": "profiles.selected_provider_type ASC, profiles.id ASC",
	} {
		got, err := ProfileSortable.Order(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"-", "--id", "name DESC", "name,id", "profiles.id", "(SELECT 1)", "id; DROP TABLE users", "Name", "action_type", "provider_config"} {
		_, err := ProfileSortable.Order(in)
		assert.ErrorIs(t, err, ErrInvalidSort, in)
	}
	_, err := UserSortable.Order("password")
	assert.ErrorContains(t, err, "sort must be one of account_type, auth_source, created_at")
}

// The lists refuse a sort outside their whitelist before they query.
func TestListsRefuseUnlistedSort(t *testing.T) {
	db := setupTestDB(t)
	bad := "(CASE WHEN 1=1 THEN name ELSE id END)"
	var groups Groups
	_, _, err := groups.GetAll(db, 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidSort)
	_, _, err = groups.SearchByTerm(db, "a", 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidSort)
	var users Users
	_, _, err = users.QueryUsers(db, UserQueryParams{PageSize: 10, PageNumber: 1, Sort: bad})
	assert.ErrorIs(t, err, ErrInvalidSort)
	var profiles Profiles
	_, _, err = profiles.GetAll(db, 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidSort)

	// A group's members still page, by users.id across the join.
	g := &Group{Name: "g"}
	require.NoError(t, db.Create(g).Error)
	u := &User{Name: "u", Email: "u@example.com"}
	require.NoError(t, db.Create(u).Error)
	require.NoError(t, db.Model(g).Association("Users").Append(u))
	total, _, err := users.GetGroupUsersPaginated(db, g.ID, 10, 1, false)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
}
