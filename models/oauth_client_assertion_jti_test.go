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

	// Expired records are deleted on the next consume.
	later := now.Add(2 * time.Minute)
	require.NoError(t, ConsumeClientAssertionJTI(db, "https://a.example.com/c", "j2", later.Add(time.Minute), later))
	var n int64
	require.NoError(t, db.Model(&OAuthClientAssertionJTI{}).Count(&n).Error)
	require.EqualValues(t, 1, n)
}
