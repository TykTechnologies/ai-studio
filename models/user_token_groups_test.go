package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func testRecordUserTokenGroups(t *testing.T, db *gorm.DB) {
	const user = 987654321
	require.NoError(t, DeleteUserTokenGroups(db, user))
	t.Cleanup(func() { _ = DeleteUserTokenGroups(db, user) })
	record := func(issuer uint, at int64, groups ...uint) bool {
		t.Helper()
		ok, err := RecordUserTokenGroups(db, UserTokenGroups{UserID: user, IssuerID: issuer, Groups: groups, IssuedAt: at})
		require.NoError(t, err)
		return ok
	}
	held := func() *UserTokenGroups {
		t.Helper()
		g, err := FindUserTokenGroups(db, user)
		require.NoError(t, err)
		return g
	}
	assert.Nil(t, held())
	assert.False(t, held().Same(1, nil))

	assert.True(t, record(1, 100, 5, 6))
	assert.True(t, held().Same(1, []uint{5, 6}))
	assert.False(t, held().Same(2, []uint{5, 6}))
	assert.False(t, record(1, 99, 5), "older")
	assert.True(t, held().Same(1, []uint{5, 6}))
	assert.True(t, record(2, 100), "as old")
	assert.True(t, held().Same(2, []uint{}))

	assert.True(t, record(2, 100, 5, 6))
	g := held()
	advance := func(g *UserTokenGroups, at int64) bool {
		t.Helper()
		ok, err := AdvanceUserTokenGroups(db, g, at)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, advance(g, 200))
	assert.Equal(t, int64(200), held().IssuedAt)
	assert.True(t, held().Same(2, []uint{5, 6}))
	assert.False(t, advance(g, 300))
	assert.Equal(t, int64(200), held().IssuedAt, "the record has moved since")
	assert.False(t, advance(held(), 150))
	assert.Equal(t, int64(200), held().IssuedAt, "never back")
	g = held()
	assert.True(t, record(2, 200, 5))
	assert.False(t, advance(g, 300))
	assert.Equal(t, int64(200), held().IssuedAt, "the user has other groups since")

	now := time.Now().Unix()
	require.NoError(t, clearUserTokenGroups(db, user))
	g = held()
	assert.False(t, g.Same(0, []uint{}), "another sign-in's groups are no token's")
	assert.InDelta(t, now-30, g.IssuedAt, 5)
	assert.True(t, record(1, now+1000, 5))
	require.NoError(t, clearUserTokenGroups(db, user))
	assert.Equal(t, now+1000, held().IssuedAt, "never moved back")

	require.NoError(t, DeleteUserTokenGroups(db, user))
	require.NoError(t, clearUserTokenGroups(db, user))
	assert.InDelta(t, now-30, held().IssuedAt, 5, "noted for a user without a record too")
	assert.False(t, record(1, now-300, 5))
}

func TestRecordUserTokenGroups(t *testing.T) { testRecordUserTokenGroups(t, setupTestDB(t)) }
func TestRecordUserTokenGroups_Postgres(t *testing.T) {
	testRecordUserTokenGroups(t, setupPostgreSQLTestDB(t))
}
