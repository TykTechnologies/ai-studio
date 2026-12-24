package models

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestConsumeClientAssertionJTI(t *testing.T) {
	db := setupTestDB(t)
	require.NoError(t, db.AutoMigrate(&OAuthClientAssertionJTI{}))
	now := time.Now()

	require.NoError(t, ConsumeClientAssertionJTI(db, "https://a.example.com/c", "j1", now.Add(time.Minute), now))
	require.ErrorIs(t, ConsumeClientAssertionJTI(db, "https://a.example.com/c", "j1", now.Add(time.Minute), now), ErrAssertionReplayed)
	// Another client may use the same jti.
	require.NoError(t, ConsumeClientAssertionJTI(db, "https://b.example.com/c", "j1", now.Add(time.Minute), now))

	// A record outlives its assertion by the grace: a replica whose clock
	// runs ahead does not free the jti for one whose clock does not.
	ahead := now.Add(assertionJTIGrace + 59*time.Second)
	require.NoError(t, ConsumeClientAssertionJTI(db, "https://c.example.com/c", "j1", ahead.Add(time.Minute), ahead))
	require.ErrorIs(t, ConsumeClientAssertionJTI(db, "https://a.example.com/c", "j1", now.Add(time.Minute), now), ErrAssertionReplayed)

	// Older records are deleted on the next consume.
	later := now.Add(3*time.Minute + assertionJTIGrace)
	require.NoError(t, db.Where("client_id = ?", "https://c.example.com/c").Delete(&OAuthClientAssertionJTI{}).Error)
	require.NoError(t, ConsumeClientAssertionJTI(db, "https://a.example.com/c", "j2", later.Add(time.Minute), later))
	var n int64
	require.NoError(t, db.Model(&OAuthClientAssertionJTI{}).Count(&n).Error)
	require.EqualValues(t, 1, n)
}
