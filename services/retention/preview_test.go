package retention

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func preview(t *testing.T, s *Service, dataset models.RetentionDataset, days int) Preview {
	t.Helper()
	p, err := s.Preview(context.Background(), dataset, days)
	require.NoError(t, err)
	require.NotNil(t, p.Records, dataset)
	return p
}

// An administrator decides by the preview, so it has the records that the purge
// deletes, no more and no fewer, also of those that it treats in a special way.
func TestPreview_SameAsPurge_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		all := func(dataset models.RetentionDataset) (n int64) {
			t.Helper()
			require.NoError(t, db.Table(string(dataset)).Count(&n).Error)
			return n
		}
		set := func(table models.RetentionDataset, column string, value any, id uint) {
			t.Helper()
			require.NoError(t, db.Exec("UPDATE "+string(table)+" SET "+column+" = ? WHERE id = ?", value, id).Error)
		}

		// A sealed day, with a record that came after the seal.
		old(t, db, ago(60), 3)
		set(chats, "created_at", nil, 3)
		purge(t, s)
		require.EqualValues(t, 1, all(chats))
		old(t, db, ago(60), 2) // 4, 5: late
		set(chats, "created_at", nil, 5)

		old(t, db, ago(50), 8) // 6 to 13
		set(chats, "created_at", nil, 6)
		set(chats, "created_at", time.Now().UTC().Add(time.Hour), 7) // a clock that was ahead
		set(chats, "deleted_at", ago(49), 8)
		set(chats, "time_stamp", nil, 9)
		set(chats, "time_stamp", ago(36).Add(-time.Millisecond).In(time.FixedZone("", 13*3600)), 10)
		set(chats, "time_stamp", ago(36).In(time.FixedZone("", -10*3600)), 11) // the boundary
		set(chats, "created_at", ago(1), 12)                                   // reported late
		old(t, db, ago(10), 2)
		for _, dataset := range []models.RetentionDataset{logs, compliance} {
			for range 7 {
				storeEvent(t, db, dataset, ago(50), ago(50))
			}
			set(dataset, "created_at", nil, 1)
			set(dataset, "created_at", ago(1), 2) // reported late
			set(dataset, "deleted_at", ago(49), 3)
			set(dataset, "time_stamp", nil, 4)
			set(dataset, "time_stamp", ago(36), 5) // the boundary
		}
		if !isPostgres(db) {
			set(chats, "time_stamp", "2020-13-45 00:00:00", 13)
			set(logs, "time_stamp", "unknown", 6)
		}

		want, before := map[models.RetentionDataset]int64{}, map[models.RetentionDataset]int64{}
		for _, dataset := range models.RetentionDatasets {
			p := preview(t, s, dataset, 36)
			assert.True(t, ago(36).Equal(p.Cutoff), "%s", p.Cutoff)
			assert.False(t, p.More)
			assert.False(t, p.UpTo)
			require.NotNil(t, p.Oldest)
			oldest := ago(50)
			if dataset == chats {
				oldest = ago(60).Add(time.Hour)
			}
			assert.True(t, oldest.Equal(*p.Oldest), "%s: %s", dataset, p.Oldest)
			want[dataset], before[dataset] = *p.Records, all(dataset)
			assert.Positive(t, want[dataset])
			keep(db, dataset, ptr(36))
		}
		for range 2 {
			purge(t, s)
		}
		for _, dataset := range models.RetentionDatasets {
			assert.Equal(t, want[dataset], before[dataset]-all(dataset), dataset)
			p := preview(t, s, dataset, 36)
			assert.Zero(t, *p.Records, "%s: again", dataset)
			assert.Nil(t, p.Oldest)
		}
	})
}

// The chat records of a day that needs a repair are counted, and the preview says
// that they can stay.
func TestPreview_DayNeedsRepair_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		old(t, db, ago(60), 3)
		seal(t, s, ago(60))
		sealedAgo(t, db, time.Hour)
		require.NoError(t, db.Exec("UPDATE usage_daily_state SET records = 4").Error)
		p := preview(t, s, chats, 36)
		assert.EqualValues(t, 3, *p.Records)
		assert.True(t, p.UpTo)
		purge(t, s)
		assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}), "they stay")
		assert.True(t, preview(t, s, chats, 36).UpTo)
		require.NoError(t, db.Exec("UPDATE usage_daily_state SET records = 3").Error)
		purge(t, s)
		p = preview(t, s, chats, 36)
		assert.Zero(t, *p.Records)
		assert.False(t, p.UpTo)
	})
}

// Only an import can store a time of -infinity. Such an event is deleted; such a
// chat record makes the run of its data set fail. The status can still be read, and
// doesn't say how many days are left, as nobody knows.
func TestPreview_WithoutDate_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	s, _ := purger(t, db, nil)
	keep(db, logs, ptr(40))
	storeEvent(t, db, logs, ago(50), ago(50))
	storeEvent(t, db, logs, ago(50), ago(50))
	require.NoError(t, db.Exec("UPDATE proxy_logs SET time_stamp = '-infinity' WHERE id = 1").Error)
	p := preview(t, s, logs, 40)
	assert.EqualValues(t, 2, *p.Records)
	assert.True(t, ago(50).Equal(*p.Oldest))

	old(t, db, ago(50), 1)
	require.NoError(t, db.Exec("UPDATE llm_chat_records SET time_stamp = '-infinity'").Error)
	runs := purge(t, s)
	assert.Equal(t, models.RetentionFailed, runs[len(runs)-1].Outcome)
	got := status(t, s)
	assert.Equal(t, models.RetentionIdle, got.State, "the pass itself went on")
	assert.Nil(t, got.Totals)
}

func TestPreview_Limits_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, _ := purger(t, db, nil)
		for range 5 {
			storeEvent(t, db, logs, ago(50), ago(50))
		}
		_, err := s.Preview(ctx, logs, 35)
		require.ErrorIs(t, err, ErrInvalid)
		assert.ErrorContains(t, err, string(PerformanceRollups))
		_, err = s.Preview(ctx, logs, maxDays+1)
		require.ErrorIs(t, err, ErrInvalid)
		_, err = s.Preview(ctx, "users", 90)
		require.ErrorIs(t, err, ErrInvalid)

		s.previewCount = 5
		p := preview(t, s, logs, 36)
		assert.EqualValues(t, 5, *p.Records)
		assert.False(t, p.More)
		s.previewCount = 4
		p = preview(t, s, logs, 36)
		assert.EqualValues(t, 4, *p.Records)
		assert.True(t, p.More)
		assert.Len(t, p.Warnings, 3)
		assert.Len(t, preview(t, s, logs, lastSeenDays+1).Warnings, 2, "those of the period")

		// Too slow: the page gets the rest.
		s.previewTime = time.Nanosecond
		p, err = s.Preview(ctx, logs, 36)
		require.NoError(t, err)
		assert.Nil(t, p.Records)
		assert.True(t, ago(36).Equal(p.Cutoff))

		// Too slow only for whether some can stay: then the number would say too much.
		old(t, db, ago(50), 2)
		seal(t, s, ago(50))
		s.previewCount, s.previewTime = 1, 2*time.Second
		asked := false
		require.NoError(t, db.Callback().Row().Before("*").Register("test:slow", func(tx *gorm.DB) {
			if slices.Equal(tx.Statement.Selects, []string{"1"}) {
				asked = true
				<-tx.Statement.Context.Done()
				_ = tx.AddError(tx.Statement.Context.Err())
			}
		}))
		p, err = s.Preview(ctx, chats, 36)
		require.NoError(t, err)
		assert.True(t, asked)
		assert.Nil(t, p.Records)
		assert.False(t, p.More)
		require.NoError(t, db.Callback().Row().Remove("test:slow"))

		// Too slow only for the date: the number is there.
		s.previewCount = 5
		asked = false
		require.NoError(t, db.Callback().Row().Before("*").Register("test:slow", func(tx *gorm.DB) {
			if slices.Equal(tx.Statement.Selects, []string{"time_stamp"}) {
				asked = true
				<-tx.Statement.Context.Done()
				_ = tx.AddError(tx.Statement.Context.Err())
			}
		}))
		p, err = s.Preview(ctx, logs, 36)
		require.NoError(t, err)
		assert.True(t, asked)
		assert.EqualValues(t, 5, *p.Records)
		assert.Nil(t, p.Oldest)
		require.NoError(t, db.Callback().Row().Remove("test:slow"))

		gone, cancel := context.WithCancel(ctx)
		cancel()
		_, err = s.Preview(gone, logs, 36)
		require.Error(t, err)
		assert.EqualValues(t, 5, count(t, db, &models.ProxyLog{}))
	})
}
