package models_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// An edge token is edg_<id>_<secret>, stored only as its lookup hash, found
// only whole and only while not revoked; its last use is recorded at most
// every few minutes.
func TestEdgeToken_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		token, row, err := models.NewEdgeToken(db, "global", "edge a", 7)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(token, "edg_"+row.ID+"_"))
		assert.Equal(t, models.DefaultNamespace, row.Namespace, "stored canonical")
		assert.Equal(t, secrets.LookupHash(token), row.TokenHash)
		assert.NotContains(t, row.TokenHash, token)
		assert.Equal(t, "edg_"+row.ID, row.Prefix)

		got, err := models.LookupEdgeToken(db, token)
		require.NoError(t, err)
		assert.Equal(t, row.ID, got.ID)

		other, _, err := models.NewEdgeToken(db, "team-a", "edge b", 7)
		require.NoError(t, err)
		otherID := strings.Split(other, "_")[1]
		// The last hex digit changed (never to itself: the secret is random).
		last := byte('0')
		if token[len(token)-1] == '0' {
			last = '1'
		}
		for name, bad := range map[string]string{
			"wrong secret":       token[:len(token)-1] + string(last),
			"another token's id": "edg_" + otherID + token[len("edg_")+len(row.ID):],
			"no prefix":          strings.TrimPrefix(token, "edg_"),
			"no id":              "edg_",
		} {
			_, err := models.LookupEdgeToken(db, bad)
			assert.ErrorIs(t, err, models.ErrEdgeTokenInvalid, name)
		}

		require.NoError(t, models.TouchEdgeToken(db, row.ID))
		var used models.EdgeToken
		require.NoError(t, db.First(&used, "id = ?", row.ID).Error)
		require.NotNil(t, used.LastUsedAt)
		first := *used.LastUsedAt
		require.NoError(t, models.TouchEdgeToken(db, row.ID))
		require.NoError(t, db.First(&used, "id = ?", row.ID).Error)
		assert.True(t, used.LastUsedAt.Equal(first), "not rewritten within the interval")

		live, err := models.EdgeTokenLive(db, row.ID)
		require.NoError(t, err)
		assert.True(t, live)
		now := time.Now()
		require.NoError(t, db.Model(&models.EdgeToken{}).Where("id = ?", row.ID).Update("revoked_at", &now).Error)
		_, err = models.LookupEdgeToken(db, token)
		assert.ErrorIs(t, err, models.ErrEdgeTokenInvalid, "revoked")
		live, err = models.EdgeTokenLive(db, row.ID)
		require.NoError(t, err)
		assert.False(t, live)
	})
}
