package models_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var usageDay = time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)

// A column of usage_daily that isn't listed would be left out of the summaries
// or of the reports.
func TestUsageColumns_All(t *testing.T) {
	listed := []string{"day", "dimension_hash", "first_at", "last_at"}
	listed = append(listed, models.UsageDimensionColumns...)
	for _, sum := range models.UsageSums {
		listed = append(listed, sum.Column)
	}
	columns, err := pgtest.OpenSQLite(t).Migrator().ColumnTypes(&models.UsageDaily{})
	require.NoError(t, err)
	var stored []string
	for _, c := range columns {
		stored = append(stored, c.Name())
	}
	assert.ElementsMatch(t, stored, listed)
}

func countSQL(t *testing.T, q *gorm.DB) string {
	t.Helper()
	return q.ToSQL(func(tx *gorm.DB) *gorm.DB {
		var n int64
		return tx.Select("COUNT(*)").Find(&n)
	})
}

// Without sealed days in its range, a report queries what it did before.
func TestNothingSealed_SameSQL_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		from, to := usageDay, usageDay.AddDate(0, 0, 7)
		check := func(what string) {
			t.Helper()
			src, err := models.ReadUsage(db, from, to)
			require.NoError(t, err)
			assert.False(t, src.Sealed, what)
			assert.Equal(t, "COUNT(*)", src.Requests())
			want := db.Model(&models.LLMChatRecord{}).Where("time_stamp >= ? AND time_stamp < ?", from, to)
			if e == pgtest.SQLite { // only the condition differs
				want = db.Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", from, to))
			}
			assert.Equal(t, countSQL(t, want), countSQL(t, src.Query), what)
		}
		check("nothing sealed")
		all, err := models.ReadUsage(db, time.Time{}, time.Time{})
		require.NoError(t, err)
		assert.Equal(t, countSQL(t, db.Model(&models.LLMChatRecord{})), countSQL(t, all.Query))

		require.NoError(t, db.Create(&models.UsageDailyState{Day: from.AddDate(0, 0, -1), SealedAt: to}).Error)
		check("the day before is sealed")

		require.NoError(t, db.Create(&models.UsageDailyState{Day: from, SealedAt: to}).Error)
		src, err := models.ReadUsage(db, from, to)
		require.NoError(t, err)
		assert.True(t, src.Sealed)
	})
}

// A range selects exactly its rows on SQLite, whatever zone they were written
// in; on Postgres the condition is the plain one.
func TestTimeRange_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		east, west := time.FixedZone("", 13*3600), time.FixedZone("", -10*3600)
		var records []models.LLMChatRecord
		var times []time.Time
		for _, h := range []int{-25, -13, -6, -1, 0, 1, 6, 12, 23, 24, 25, 37} {
			for _, zone := range []*time.Location{time.UTC, east, west} {
				at := usageDay.Add(time.Duration(h)*time.Hour + 5*time.Millisecond)
				times = append(times, at)
				records = append(records, models.LLMChatRecord{TimeStamp: at.In(zone)})
			}
		}
		require.NoError(t, db.Create(&records).Error)
		next := usageDay.AddDate(0, 0, 1)
		for name, r := range map[string][2]time.Time{
			"a day":                 {usageDay, next},
			"a day, given in +13":   {usageDay.In(east), next.In(east)},
			"part of a day":         {usageDay.Add(time.Hour + 5*time.Millisecond), usageDay.Add(12*time.Hour + 5*time.Millisecond)},
			"from":                  {usageDay, {}},
			"to":                    {{}, next},
			"a day without records": {usageDay.AddDate(0, 1, 0), next.AddDate(0, 1, 0)},
		} {
			want := 0
			for _, at := range times {
				if !at.Before(r[0]) && (r[1].IsZero() || at.Before(r[1])) {
					want++
				}
			}
			var got int64
			require.NoError(t, db.Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", r[0], r[1])).Count(&got).Error)
			assert.EqualValues(t, want, got, name)
		}
		if e == pgtest.Postgres {
			r := models.TimeRange(db, "time_stamp", usageDay, next)
			assert.Equal(t, "time_stamp >= ? AND time_stamp < ?", r.SQL)
			assert.Equal(t, []any{usageDay, next}, r.Vars)
		}
		var all, open int64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&all).Error)
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", time.Time{}, time.Time{})).Count(&open).Error)
		assert.NotZero(t, all)
		assert.Equal(t, all, open, "open on both sides")
	})
}

// Around midnight, where SQLite rounds to the millisecond, a row is in the range
// of the day UTCDaySQL puts it on, and in no other.
func TestTimeRange_DayOfTheRow(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	for _, offset := range []int{0, 13, -10} {
		for _, d := range []time.Duration{-time.Millisecond, -600 * time.Microsecond, -400 * time.Microsecond, -1, 0, 1, 600 * time.Microsecond} {
			at := usageDay.Add(d).In(time.FixedZone("", offset*3600))
			require.NoError(t, db.Create(&models.LLMChatRecord{TimeStamp: at}).Error)
		}
	}
	for _, day := range []time.Time{usageDay.AddDate(0, 0, -1), usageDay} {
		var want, got []uint
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where(models.UTCDaySQL(db)+" = ?", day.Format(time.DateOnly)).Order("id").Pluck("id", &want).Error)
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", day, day.AddDate(0, 0, 1))).Order("id").Pluck("id", &got).Error)
		assert.NotEmpty(t, want)
		assert.Equal(t, want, got, day)
	}
}

// A filter set too early must not be lost: the report would show other people's
// usage.
func TestReadUsage_HandleWithConditions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := t.Context()
		tx := db.Begin()
		t.Cleanup(func() { tx.Rollback() })
		mine := db.Where("app_id = ?", 7)
		scope := func(q *gorm.DB) *gorm.DB { return q.Where("app_id = 7") }
		for name, h := range map[string]*gorm.DB{
			"Where":              mine,
			"Where, WithContext": mine.WithContext(ctx),
			"Where, Session":     mine.Session(&gorm.Session{}),
			"Where, Begin":       tx.Where("user_id = 5"),
			"Not":                db.Not("app_id = 8"),
			"Scopes":             db.Scopes(scope),
			"Scopes, Session":    db.WithContext(ctx).Scopes(scope).Session(&gorm.Session{}),
			"Joins":              db.Joins("JOIN apps ON apps.id = llm_chat_records.app_id AND apps.id = 7"),
			"Table":              db.Table("(SELECT * FROM llm_chat_records WHERE app_id = 7) AS llm_chat_records"),
			"Limit":              db.Limit(1),
		} {
			for range 2 { // the check leaves the handle as it is
				_, err := models.ReadUsage(h, usageDay, time.Time{})
				assert.ErrorIs(t, err, models.ErrNotBare, name)
			}
		}
		for name, h := range map[string]*gorm.DB{
			"plain":                 db,
			"WithContext":           db.WithContext(ctx),
			"Session":               db.Session(&gorm.Session{}),
			"Session, WithContext":  db.Session(&gorm.Session{PrepareStmt: true}).WithContext(ctx),
			"Begin":                 tx.WithContext(ctx),
			"Debug":                 db.Debug(),
			"conditions taken off":  mine.Session(&gorm.Session{NewDB: true}),
			"settings but no query": db.Set("some:setting", true),
		} {
			src, err := models.ReadUsage(h, usageDay, time.Time{})
			if assert.NoError(t, err, name) {
				var n int64
				assert.NoError(t, src.Query.Where("app_id = ?", 7).Count(&n).Error, name)
			}
		}
	})
}

// A report over sealed and other days. It reads the last sealed day before the
// rows, so another day can be sealed in between.
func TestReadUsage_Combined_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		app, hash := uint(7), 0
		summary := func(day time.Time, requests int64) {
			t.Helper()
			hash++
			require.NoError(t, db.Create(&models.UsageDaily{
				Day: day, DimensionHash: string(rune('a' + hash)), UsageDimensions: models.UsageDimensions{AppID: &app},
				Requests: requests, AnsweredRequests: 1, PromptCost: 5, FirstAt: day.Add(time.Hour), LastAt: day.Add(10 * time.Hour),
			}).Error)
			require.NoError(t, db.Create(&models.UsageDailyState{Day: day, SealedAt: day}).Error)
		}
		day := func(n int) time.Time { return usageDay.AddDate(0, 0, n) }
		summary(day(0), 10)
		summary(day(1), 100)
		// One of a sealed day that isn't deleted yet, and two others.
		require.NoError(t, db.Create(&[]models.LLMChatRecord{
			{AppID: app, TimeStamp: day(1).Add(time.Hour)},
			{AppID: app, TimeStamp: day(2).Add(time.Hour), Choices: 1, RequestedModel: "m"},
			{AppID: app, TimeStamp: day(3).Add(time.Hour)},
		}).Error)

		read := func(from, to time.Time) models.UsageRows {
			t.Helper()
			src, err := models.ReadUsage(db, from, to)
			require.NoError(t, err)
			return src
		}
		requests := func(src models.UsageRows) (n int64) {
			t.Helper()
			require.NoError(t, src.Query.Select(src.Requests()+" AS n").Where("llm_chat_records.app_id = ?", app).Scan(&n).Error)
			return n
		}
		for _, c := range []struct {
			from, to time.Time
			want     int64
		}{
			{time.Time{}, time.Time{}, 112},
			{day(0), day(1), 10},
			{day(1), day(3), 101},
			{day(1), time.Time{}, 102},
			{time.Time{}, day(1), 10},
			{day(-5), day(0), 0},
			{day(2), day(4), 2},
			// A summary is where its last record is.
			{day(0).Add(5 * time.Hour), day(1), 10},
			{day(0).Add(11 * time.Hour), day(1), 0},
			{day(0), day(1).Add(5 * time.Hour), 10},
			{day(0), day(1).Add(11 * time.Hour), 110},
		} {
			assert.Equal(t, c.want, requests(read(c.from, c.to)), "%s to %s", c.from, c.to)
		}

		// The summaries are kept for good: a report on an old range must not
		// read those of every day since.
		assert.Regexp(t, `day <= ['"]`+day(1).Format(time.DateOnly), countSQL(t, read(day(0), day(1).Add(time.Hour)).Query))

		src := read(day(0), day(4))
		var got struct {
			Answered, Unpriced, Models int64
			PromptCost                 float64
		}
		require.NoError(t, src.Query.Select("SUM(answered_requests) AS answered, SUM(CASE WHEN prompt_cost IS NULL THEN 1 ELSE 0 END) AS unpriced, "+
			"COUNT(requested_model) AS models, SUM(prompt_cost) AS prompt_cost").Scan(&got).Error)
		assert.Equal(t, []int64{3, 2, 2}, []int64{got.Answered, got.Unpriced, got.Models})
		assert.InDelta(t, 10, got.PromptCost, 1e-9)

		summary(day(2), 1)
		assert.EqualValues(t, 112, requests(src), "a day sealed since is still read from its records")
		assert.EqualValues(t, 112, requests(read(day(0), day(4))))
	})
}

// Postgres applies a condition within both parts of the combination, where it can
// use their indexes, only on a column that has the same type in both.
func TestReadUsage_SameColumnTypes_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 1)
	typeOf := func(table, sql string) (name string) {
		t.Helper()
		// The join gives a row of NULLs, which have the type of their column.
		require.NoError(t, db.Raw("SELECT pg_typeof("+sql+")::text FROM (SELECT 1) AS one LEFT JOIN "+table+" ON false").Scan(&name).Error)
		require.NotEmpty(t, name)
		return name
	}
	columns := models.UsageColumnSQL(db)
	require.Contains(t, columns, "request_kind")
	var differ []string
	for name, sql := range columns {
		record, summary := typeOf("llm_chat_records", sql[0]), typeOf("usage_daily", sql[1])
		if record == "unknown" || summary == "unknown" {
			continue // a bare NULL, which takes the type of the other part
		}
		if record != summary {
			differ = append(differ, name)
		}
	}
	// Counted from the constant 1, an integer. Reports only sum them.
	assert.ElementsMatch(t, []string{"requests", "answered_requests"}, differ)
}
