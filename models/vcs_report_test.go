package models_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestVCSReports_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.VCSReport{}))
		now := time.Now().UTC().Truncate(time.Second)
		key := func(app, user uint, session string) models.SessionKey {
			return models.SessionKey{AppID: app, UserID: user, SessionID: session}
		}
		save := func(k models.SessionKey, repository, revision string, at time.Time) {
			t.Helper()
			require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: k.AppID, UserID: k.UserID, SessionID: k.SessionID, Type: "git", Repository: repository, Revision: revision}, at))
		}
		read := func(at time.Time, keys ...models.SessionKey) map[models.SessionKey]vcsref.Reference {
			t.Helper()
			out, err := models.SessionVCSReports(db, keys, at)
			require.NoError(t, err)
			return out
		}
		ref := func(repository, revision string) vcsref.Reference {
			return vcsref.Reference{Type: "git", Repository: repository, Revision: revision}
		}
		const shop, web = "https://github.com/acme/shop", "https://github.com/acme/web"

		// Of the App, user and session only, and the latest one.
		save(key(1, 2, "a"), shop, "r1", now)
		save(key(1, 2, "a"), web, "r2", now)
		save(key(1, 3, "b"), shop, "r3", now)
		assert.Equal(t, map[models.SessionKey]vcsref.Reference{key(1, 2, "a"): ref(web, "r2"), key(1, 3, "b"): ref(shop, "r3")},
			read(now, key(1, 2, "a"), key(1, 3, "b"), key(1, 2, "b"), key(1, 3, "a"), key(4, 2, "a")))
		assert.Empty(t, read(now))

		// It counts for a day after it came or was last needed.
		const life = models.VCSReportLife
		assert.Len(t, read(now.Add(life/2+time.Hour), key(1, 2, "a")), 1)
		assert.Len(t, read(now.Add(life+time.Hour), key(1, 2, "a"), key(1, 3, "b")), 1, "b was not needed")
		for _, want := range []int64{1, 0} {
			n, err := models.PruneVCSReports(db, now.Add(life+time.Hour), 1)
			require.NoError(t, err)
			assert.Equal(t, want, n)
		}
		var left []models.VCSReport
		require.NoError(t, db.Find(&left).Error)
		require.Len(t, left, 1)
		assert.Equal(t, "a", left[0].SessionID)

		// One without a repository removes only that of the session.
		save(key(1, 2, "c"), shop, "r", now)
		save(key(1, 2, "a"), "", "", now)
		save(key(1, 2, "none"), "", "", now)
		assert.Equal(t, map[models.SessionKey]vcsref.Reference{key(1, 2, "c"): ref(shop, "r")}, read(now, key(1, 2, "a"), key(1, 2, "c"), key(1, 2, "none")))

		// The user's oldest make room, not those of another user.
		var many []*models.VCSReport
		for i := range models.MaxVCSReports {
			many = append(many, &models.VCSReport{AppID: 1, UserID: 9, SessionID: fmt.Sprint(i), Type: "git", Repository: shop, ReceivedAt: now, ExpiresAt: now.Add(time.Duration(i) * time.Second)})
		}
		require.NoError(t, db.CreateInBatches(many, 100).Error)
		save(key(1, 9, "new"), shop, "", now)
		var n int64
		require.NoError(t, db.Model(&models.VCSReport{}).Where("user_id = 9").Count(&n).Error)
		assert.EqualValues(t, models.MaxVCSReports, n)
		require.NoError(t, db.Model(&models.VCSReport{}).Where("user_id = 9 AND session_id = '0'").Count(&n).Error)
		assert.Zero(t, n)
		assert.Len(t, read(now, key(1, 9, "new"), key(1, 2, "c")), 2)

		// A repository that cannot be stored is not named in the error.
		err := models.SaveVCSReport(db, models.VCSReport{AppID: 1, UserID: 2, SessionID: "c", Repository: "https://user:s3cret@a@example.com/x"}, now)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "s3cret")
		assert.Equal(t, map[models.SessionKey]vcsref.Reference{key(1, 2, "c"): ref(shop, "r")}, read(now, key(1, 2, "c")), "the one before stays")

		has, err := models.HasVCSReports(db, now)
		require.NoError(t, err)
		assert.True(t, has)
		has, err = models.HasVCSReports(db, now.Add(2*life))
		require.NoError(t, err)
		assert.False(t, has)
	})
}
