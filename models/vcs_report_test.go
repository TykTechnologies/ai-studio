package models_test

import (
	"encoding/hex"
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

		// It counts for at least seven days after the session's last call, without a
		// write for each call.
		const life, kept = models.VCSReportLife, 7 * 24 * time.Hour
		expires := func() (at time.Time) {
			t.Helper()
			require.NoError(t, db.Model(&models.VCSReport{}).Where("session_id = 'a'").Pluck("expires_at", &at).Error)
			return at.UTC()
		}
		for _, c := range []struct{ call, want time.Duration }{
			{0, life}, {life - kept, life}, {life - kept + time.Hour, life - kept + time.Hour + life},
		} {
			assert.Len(t, read(now.Add(c.call), key(1, 2, "a")), 1)
			assert.Equal(t, now.Add(c.want), expires(), c.call)
			assert.GreaterOrEqual(t, expires().Sub(now.Add(c.call)), kept)
		}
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

// Erasing a session deletes what was reported for it: under the ids it has in its
// trace, for every user, as the trace has their calls too, and under the one its usage
// records have, for the user they name. Other reports stay.
func TestPurgeAgentTraceSession_VCSReports_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		now := time.Now().UTC().Truncate(time.Second)
		key := func(app, user uint, session string) models.SessionKey {
			return models.SessionKey{AppID: app, UserID: user, SessionID: session}
		}
		erased := []models.SessionKey{
			key(1, 2, "s-1"), key(1, 2, "declared"), key(1, 3, "declared"), // the ids in the trace
			key(1, 2, "own"), key(1, 2, "older"), // those of the calls
		}
		kept := []models.SessionKey{
			key(1, 3, "own"), // another user's session of the same name, not in the trace
			key(1, 2, "other"), key(9, 2, "s-1"), key(9, 2, "declared"), key(9, 2, "own"),
		}
		all := append(append([]models.SessionKey{}, erased...), kept...)
		for _, k := range all {
			require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: k.AppID, UserID: k.UserID, SessionID: k.SessionID,
				Type: "git", Repository: "https://github.com/acme/shop"}, now))
		}
		for id, external := range map[string]string{"s-1": "declared", "s-2": "other", "s-3": ""} {
			require.NoError(t, db.Create(&models.AgentTraceSession{ID: id, AppID: 1, ExternalID: external, Source: "declared", Status: "closed",
				StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		}
		for _, span := range []string{"span-one", "span-old", "span-app"} {
			require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: 1, SpanID: []byte(span), TraceID: []byte("0123456789abcdef"), SessionID: "s-1",
				Kind: "llm.inference", Status: "ok", StartTime: now}).Error)
		}
		call := func(span string, k models.SessionKey) *models.LLMChatRecord {
			rec := &models.LLMChatRecord{AppID: k.AppID, TimeStamp: now}
			rec.SessionID = k.SessionID
			if k.UserID != 0 {
				rec.IdentityUserID = &k.UserID
			}
			if span != "" {
				rec.TraceSpanID = hex.EncodeToString([]byte(span))
			}
			require.NoError(t, db.Create(rec).Error)
			return rec
		}
		call("span-one", key(1, 2, "own"))
		older := call("", key(1, 2, "older")) // from before usage records had the span
		require.NoError(t, db.Model(older).Update("request_id", "request-1").Error)
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, TimeStamp: now, RequestID: "request-1", TraceSpanID: hex.EncodeToString([]byte("span-old"))}).Error)
		call("span-app", key(1, 0, "other")) // nobody signed in
		call("", key(1, 3, "own"))           // without a trace
		left := func() (out []models.SessionKey) {
			t.Helper()
			require.NoError(t, db.Model(&models.VCSReport{}).Find(&out).Error)
			return out
		}

		_, err := models.PurgeAgentTraceSession(db, 1, "s-3")
		require.NoError(t, err)
		assert.ElementsMatch(t, all, left(), "nothing was reported for s-3")

		_, err = models.PurgeAgentTraceSession(db, 1, "s-1")
		require.NoError(t, err)
		assert.ElementsMatch(t, kept, left())
	})
}

// Looking at a report gives the same answer as storing a call, and does not make it
// last longer.
func TestPeekVCSReports_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.VCSReport{}))
		now := time.Now().UTC().Truncate(time.Second)
		mine, other := models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}, models.SessionKey{AppID: 1, UserID: 3, SessionID: "s"}
		for k, repository := range map[models.SessionKey]string{mine: "https://github.com/acme/shop", other: "https://github.com/acme/site"} {
			require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: k.AppID, UserID: k.UserID, SessionID: k.SessionID,
				Type: "git", Repository: repository, Revision: "a1"}, now))
		}
		ends := now.Add(models.VCSReportLife)
		for at, want := range map[time.Time]int{now: 1, ends.Add(-time.Hour): 1, ends: 0} {
			got, err := models.PeekVCSReports(db, []models.SessionKey{mine, {AppID: 1, UserID: 4, SessionID: "s"}}, at)
			require.NoError(t, err)
			require.Len(t, got, want)
			if want == 1 {
				assert.Equal(t, "https://github.com/acme/shop", got[mine].Repository)
				assert.Equal(t, "a1", got[mine].Revision)
			}
		}
		var expires []time.Time
		require.NoError(t, db.Model(&models.VCSReport{}).Pluck("expires_at", &expires).Error)
		for _, at := range expires {
			assert.True(t, ends.Equal(at), at)
		}
	})
}
