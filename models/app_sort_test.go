package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAppSortOrder(t *testing.T) {
	for in, want := range map[string]string{
		"": "apps.id ASC", "id": "apps.id ASC", "-id": "apps.id DESC", "-name": "apps.name DESC, apps.id ASC", "agent_type": "apps.agent_type ASC, apps.id ASC",
	} {
		got, err := AppSortOrder(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"-", "--id", "name DESC", "name,id", "apps.id", "(SELECT 1)", "id; DROP TABLE apps", "Name"} {
		_, err := AppSortOrder(in)
		assert.ErrorIs(t, err, ErrInvalidAppSort, in)
	}
}

// Every App list refuses a sort outside the whitelist before it queries,
// the filtered list (plugin SDK, over gRPC) included.
func TestAppListsRefuseUnlistedSort(t *testing.T) {
	db := setupTestDB(t)
	require.NoError(t, db.Create(&App{Name: "a"}).Error)
	bad := "(CASE WHEN 1=1 THEN name ELSE id END)"
	var apps Apps
	_, _, err := apps.ListWithPagination(db, 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidAppSort)
	_, _, err = apps.ListWithFilters(db, 10, 1, false, bad, "", nil, nil)
	assert.ErrorIs(t, err, ErrInvalidAppSort)
	_, _, err = apps.ListByUserID(db, 0, 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidAppSort)
	_, _, err = apps.Search(db, "a", 10, 1, false, bad)
	assert.ErrorIs(t, err, ErrInvalidAppSort)

	_, _, err = apps.ListWithFilters(db, 10, 1, false, "-created_at", "", nil, nil)
	require.NoError(t, err)
	assert.Len(t, apps, 1)
}
