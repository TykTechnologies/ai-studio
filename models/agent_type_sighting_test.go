package models_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

func TestDiscoveredAgentTypeID(t *testing.T) {
	assert.Equal(t, "acme_agent_x", models.DiscoveredAgentTypeID("Acme-Agent.x"))
	assert.Equal(t, strings.Repeat("a", 64), models.DiscoveredAgentTypeID(strings.Repeat("a", 100)))
	for name, want := range map[string]string{
		"_acme": "acme", "acme-": "acme", "--acme.cli__": "acme_cli", "a": "a", "_7_": "7",
		strings.Repeat("a", 63) + "-b": strings.Repeat("a", 63), // cut at the '-'
		"":                             "", "_": "", "-.-": "", "é": "",
	} {
		assert.Equal(t, want, models.DiscoveredAgentTypeID(name), "%q", name)
	}
}

func sighting(name, version string, n int64, at time.Time) models.AgentTypeSighting {
	return models.AgentTypeSighting{ID: models.DiscoveredAgentTypeID(name), Name: name, Version: version, Requests: n, FirstSeen: at, LastSeen: at}
}

func discovered(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("status = ?", models.AgentTypeStatusDiscovered).Count(&n).Error)
	return n
}

func TestRecordAgentTypeSightings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureAgentTypes(db))
		now := time.Now().UTC().Truncate(time.Millisecond)
		get := func(id string) (r models.CatalogAgentType) {
			t.Helper()
			require.NoError(t, db.Where("id = ?", id).Take(&r).Error)
			return r
		}
		record := func(s ...models.AgentTypeSighting) {
			t.Helper()
			notListed, unrecorded, err := models.RecordAgentTypeSightings(db, s, now)
			require.NoError(t, err)
			assert.Empty(t, notListed)
			assert.Empty(t, unrecorded)
		}
		before := get(models.AgentTypeCodex)
		known := func(id, v string, n int64, at time.Time) models.AgentTypeSighting {
			return models.AgentTypeSighting{ID: id, Known: true, Version: v, Requests: n, FirstSeen: at, LastSeen: at}
		}
		record(known(models.AgentTypeCodex, "0.179.0", 3, now), known("gone", "1.0", 1, now), sighting("acme-agent", "1.2.0", 2, now))
		// Late records move first_seen_at back, never last_seen_at.
		record(known(models.AgentTypeCodex, "0.200.0", 1, now.Add(-time.Hour)), sighting("acme-agent", "", 5, now.Add(time.Minute)))

		codex := get(models.AgentTypeCodex)
		assert.EqualValues(t, 4, codex.RequestCount)
		assert.Equal(t, "0.179.0", codex.LastSeenVersion, "the latest call, not the highest version")
		assert.WithinDuration(t, now.Add(-time.Hour), *codex.FirstSeenAt, time.Millisecond)
		assert.WithinDuration(t, now, *codex.LastSeenAt, time.Millisecond)
		assert.True(t, before.UpdatedAt.Equal(codex.UpdatedAt), "updated_at is when an admin changed it")

		acme := get("acme_agent")
		assert.Equal(t, models.AgentTypeStatusDiscovered, acme.Status)
		assert.Equal(t, "acme-agent", acme.Name)
		assert.EqualValues(t, 7, acme.RequestCount)
		assert.Equal(t, "1.2.0", acme.LastSeenVersion)
		assert.EqualValues(t, 1, discovered(t, db), "an id only a verified or detected source gives is not discovered")

		// A header name that maps to a listed type is no sighting of it.
		record(sighting("claude-code", "9.9.9", 4, now))
		assert.Zero(t, get(models.AgentTypeClaudeCode).RequestCount)
	})
}

func TestRecordAgentTypeSightings_Limit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureAgentTypes(db))
		now := time.Now().UTC()
		old := now.Add(-models.DiscoveredAgentTypeRetention - time.Hour)
		// Old built-in and custom types never make room.
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("1 = 1").Update("last_seen_at", old).Error)
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "mine", Kind: models.AgentTypeKindCodingAgent, Name: "Mine", Status: models.AgentTypeStatusCustom, LastSeenAt: &old}).Error)

		var fill []models.AgentTypeSighting
		for i := range models.MaxDiscoveredAgentTypes {
			at := now
			if i < 3 {
				at = old.Add(time.Duration(i) * time.Minute)
			}
			fill = append(fill, sighting(fmt.Sprintf("agent-%03d", i), "1.0", 1, at))
		}
		notListed, _, err := models.RecordAgentTypeSightings(db, fill, now)
		require.NoError(t, err)
		require.Empty(t, notListed)
		require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: "agent_000", PackID: "p", PackVersion: "1"}).Error)

		// Two stale ones may go; the one with a policy pack stays.
		notListed, _, err = models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{
			sighting("new-c", "", 1, now), sighting("new-a", "", 1, now), sighting("new-b", "", 1, now)}, now)
		require.NoError(t, err)
		assert.Equal(t, []string{"new_c"}, notListed)
		assert.EqualValues(t, models.MaxDiscoveredAgentTypes, discovered(t, db))
		var ids []string
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id IN ?", []string{"agent_000", "agent_001", "agent_002", "agent_003", "new_a", "new_b", "new_c", "mine", "codex"}).Order("id").Pluck("id", &ids).Error)
		assert.Equal(t, []string{"agent_000", "agent_003", "codex", "mine", "new_a", "new_b"}, ids)

		// A listed one is still counted while the list is full.
		_, _, err = models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{sighting("agent-003", "", 1, now)}, now)
		require.NoError(t, err)
		var n int64
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "agent_003").Pluck("request_count", &n).Error)
		assert.EqualValues(t, 2, n)
	})
}

// Clients make up names. However many there are, recording them costs the same
// few statements, none of which names them all.
func TestRecordAgentTypeSightings_Statements_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureAgentTypes(db))
		now := time.Now().UTC()
		names := func(prefix string, n int) (s []models.AgentTypeSighting) {
			for i := range n {
				s = append(s, sighting(fmt.Sprintf("%s-%04d", prefix, i), "1.0", 1, now))
			}
			return s
		}
		var statements, params int
		count := func(tx *gorm.DB) {
			statements++
			params = max(params, len(tx.Statement.Vars))
		}
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("count", count))
		require.NoError(t, db.Callback().Create().After("gorm:create").Register("count", count))
		require.NoError(t, db.Callback().Update().After("gorm:update").Register("count", count))
		require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("count", count))
		require.NoError(t, db.Callback().Raw().After("gorm:raw").Register("count", count))
		record := func(s []models.AgentTypeSighting) (notListed []string) {
			t.Helper()
			statements, params = 0, 0
			notListed, _, err := models.RecordAgentTypeSightings(db, s, now)
			require.NoError(t, err)
			return notListed
		}

		// There is room for some of them.
		all := names("listed", 1000)
		assert.Len(t, record(all), 1000-models.MaxDiscoveredAgentTypes)
		assert.LessOrEqual(t, statements, 6)
		assert.EqualValues(t, models.MaxDiscoveredAgentTypes, discovered(t, db))

		// The list is full.
		assert.Len(t, record(names("new", 1)), 1)
		one := statements
		assert.Len(t, record(names("new", 1000)), 1000)
		assert.Equal(t, one, statements)
		assert.LessOrEqual(t, statements, 5)
		assert.Less(t, params, 10)

		// Every listed type is seen again, one of them under both kinds of key.
		again := append(all[:models.MaxDiscoveredAgentTypes:models.MaxDiscoveredAgentTypes], names("new", 1000)...)
		again = append(again, models.AgentTypeSighting{ID: all[0].ID, Known: true, Version: "2.0", Requests: 5, FirstSeen: now, LastSeen: now.Add(time.Second)})
		assert.Len(t, record(again), 1000)
		assert.LessOrEqual(t, statements, 7)
		var rows []models.CatalogAgentType
		require.NoError(t, db.Where("status = ?", models.AgentTypeStatusDiscovered).Order("id").Find(&rows).Error)
		require.Len(t, rows, models.MaxDiscoveredAgentTypes)
		for i, r := range rows {
			want := "2 1.0"
			if i == 0 {
				want = "7 2.0"
			}
			assert.Equal(t, want, fmt.Sprint(r.RequestCount, " ", r.LastSeenVersion), r.ID)
			assert.Equal(t, all[i].Name, r.Name)
		}
	})
}

// Replicas that see the same and different new names at once keep the limit
// and lose no count.
func TestRecordAgentTypeSightings_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("SQLite has one writer")
		}
		now := time.Now().UTC()
		var wg sync.WaitGroup
		for w := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := []models.AgentTypeSighting{sighting("shared", "", 1, now)}
				for i := range 50 {
					s = append(s, sighting(fmt.Sprintf("w%d-%d", w, i), "", 1, now))
				}
				_, _, err := models.RecordAgentTypeSightings(db, s, now)
				assert.NoError(t, err)
			}()
		}
		wg.Wait()
		assert.EqualValues(t, models.MaxDiscoveredAgentTypes, discovered(t, db))
		var n int64
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "shared").Pluck("request_count", &n).Error)
		assert.EqualValues(t, 6, n)
	})
}

func TestRecordAgentTypeSightings_ReturnsWhatFailed(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.Migrator().DropTable(&models.CatalogAgentType{}))
	in := []models.AgentTypeSighting{sighting("a", "", 1, time.Now())}
	_, unrecorded, err := models.RecordAgentTypeSightings(db, in, time.Now())
	require.Error(t, err)
	assert.Equal(t, in, unrecorded)
}

// A stale type that gets a policy pack while room is made stays: either the
// assignment holds the row, or it committed before the row was locked.
func TestRecordAgentTypeSightings_AssignedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("SQLite has one writer")
		}
		now := time.Now().UTC()
		var fill []models.AgentTypeSighting
		for i := range models.MaxDiscoveredAgentTypes {
			at := now
			if i == 0 {
				at = now.Add(-2 * models.DiscoveredAgentTypeRetention)
			}
			fill = append(fill, sighting(fmt.Sprintf("agent-%03d", i), "", 1, at))
		}
		_, _, err := models.RecordAgentTypeSightings(db, fill, now)
		require.NoError(t, err)
		record := func() ([]string, error) {
			notListed, _, err := models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{sighting("new", "", 1, now)}, now)
			return notListed, err
		}
		stays := func() {
			t.Helper()
			var n int64
			require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "agent_000").Count(&n).Error)
			assert.EqualValues(t, 1, n)
		}

		assign := func(tx *gorm.DB) {
			t.Helper()
			var row models.CatalogAgentType
			require.NoError(t, tx.Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("id = ?", "agent_000").Take(&row).Error)
			require.NoError(t, tx.Create(&models.AgentPolicyAssignment{AgentType: "agent_000", PackID: "p", PackVersion: "1"}).Error)
		}
		tx := db.Begin()
		defer tx.Rollback()
		assign(tx)
		require.NoError(t, pgtest.Within(t, 10*time.Second, "making room", func() error {
			notListed, err := record()
			assert.Equal(t, []string{"new"}, notListed)
			return err
		}), "it does not wait for the assignment")
		require.NoError(t, tx.Rollback().Error)
		stays()

		// The assignment commits after the ids were chosen, before the DELETE.
		done := false
		require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("assign", func(d *gorm.DB) {
			if d.Statement.Table != "agent_types" || done {
				return
			}
			done = true
			require.NoError(t, db.Session(&gorm.Session{NewDB: true}).
				Create(&models.AgentPolicyAssignment{AgentType: "agent_000", PackID: "p", PackVersion: "1"}).Error)
		}))
		notListed, err := record()
		require.NoError(t, err)
		assert.True(t, done)
		assert.Equal(t, []string{"new"}, notListed)
		stays()
	})
}

// When only the new names could not be written, the listed types are not
// returned: they would count twice.
func TestRecordAgentTypeSightings_ReturnsOnlyWhatIsMissing(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	now := time.Now().UTC()
	fail := true
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail", func(tx *gorm.DB) {
		if rows, ok := tx.Statement.Dest.(*[]models.CatalogAgentType); ok && fail && (*rows)[0].Status == models.AgentTypeStatusDiscovered {
			_ = tx.AddError(errors.New("no"))
		}
	}))
	codex := models.AgentTypeSighting{ID: models.AgentTypeCodex, Known: true, Requests: 3, FirstSeen: now, LastSeen: now}
	fresh := sighting("new", "", 1, now)
	_, unrecorded, err := models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{codex, fresh}, now)
	require.Error(t, err)
	assert.Equal(t, []models.AgentTypeSighting{fresh}, unrecorded)
	fail = false
	_, _, err = models.RecordAgentTypeSightings(db, unrecorded, now)
	require.NoError(t, err)
	var n int64
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", models.AgentTypeCodex).Pluck("request_count", &n).Error)
	assert.EqualValues(t, 3, n)
	assert.EqualValues(t, 1, discovered(t, db))
}

// Stale types go only for a name there is no room for.
func TestRecordAgentTypeSightings_DropsNoMoreThanNeeded_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		old := now.Add(-2 * models.DiscoveredAgentTypeRetention)
		var fill []models.AgentTypeSighting
		for i := range models.MaxDiscoveredAgentTypes - 2 {
			at := now
			if i < 10 {
				at = old
			}
			fill = append(fill, sighting(fmt.Sprintf("agent-%03d", i), "", 1, at))
		}
		_, _, err := models.RecordAgentTypeSightings(db, fill, now)
		require.NoError(t, err)
		stale := func() (n int64) {
			t.Helper()
			require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("last_seen_at < ?", now.Add(-models.DiscoveredAgentTypeRetention)).Count(&n).Error)
			return n
		}
		require.EqualValues(t, 10, stale())
		notListed, _, err := models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{
			sighting("new-a", "", 1, now), sighting("new-b", "", 1, now), sighting("new-c", "", 1, now)}, now)
		require.NoError(t, err)
		assert.Empty(t, notListed)
		assert.EqualValues(t, 9, stale(), "two had room")
		assert.EqualValues(t, models.MaxDiscoveredAgentTypes, discovered(t, db))
	})
}

// A type an admin deletes while a sighting of it is recorded does not come
// back.
func TestRecordAgentTypeSightings_DeletedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("SQLite has one writer")
		}
		now := time.Now().UTC()
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: "mine", Kind: models.AgentTypeKindCodingAgent, Name: "Mine", Status: models.AgentTypeStatusCustom}).Error)
		// Deleted, by someone else, between the read of its row and the write.
		// With the row locked the delete has to wait for the write.
		deleted, started := make(chan error, 1), false
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("delete", func(tx *gorm.DB) {
			if tx.Statement.Table != "agent_types" || started {
				return
			}
			started = true
			go func() {
				deleted <- db.Session(&gorm.Session{NewDB: true}).Delete(&models.CatalogAgentType{ID: "mine"}).Error
			}()
			select {
			case err := <-deleted:
				deleted <- err
			case <-time.After(300 * time.Millisecond):
			}
		}))
		_, _, err := models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{
			{ID: "mine", Known: true, Requests: 1, FirstSeen: now, LastSeen: now}}, now)
		require.NoError(t, err)
		require.True(t, started)
		require.NoError(t, <-deleted)
		var n int64
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "mine").Count(&n).Error)
		assert.Zero(t, n)
	})
}

// A type made custom between the first read and the lock no longer counts calls
// that only name it; calls of the known type count.
func TestRecordAgentTypeSightings_PromotedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("SQLite has one writer")
		}
		now := time.Now().UTC()
		for _, id := range []string{"mine", "other"} {
			require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id, Status: models.AgentTypeStatusDiscovered}).Error)
		}
		promoted := false
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("promote", func(tx *gorm.DB) {
			if _, locks := tx.Statement.Clauses["FOR"]; !locks || promoted {
				return
			}
			promoted = true
			require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Model(&models.CatalogAgentType{}).Where("id IN ?", []string{"mine", "other"}).
				Update("status", models.AgentTypeStatusCustom).Error)
		}))
		_, _, err := models.RecordAgentTypeSightings(db, []models.AgentTypeSighting{
			sighting("mine", "1.0", 5, now), {ID: "mine", Known: true, Requests: 2, FirstSeen: now, LastSeen: now}, sighting("other", "1.0", 3, now)}, now)
		require.NoError(t, err)
		require.True(t, promoted)
		var counts []int64
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id IN ?", []string{"mine", "other"}).Order("id").Pluck("request_count", &counts).Error)
		assert.Equal(t, []int64{2, 0}, counts)
	})
}

func TestPurgeDiscoveredAgentTypes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		old, recent := now.Add(-models.DiscoveredAgentTypeRetention-time.Hour), now.Add(-models.DiscoveredAgentTypeRetention+time.Hour)
		for id, row := range map[string]struct {
			status models.AgentTypeStatus
			seen   time.Time
		}{
			"old_a": {models.AgentTypeStatusDiscovered, old}, "old_b": {models.AgentTypeStatusDiscovered, old},
			"packed": {models.AgentTypeStatusDiscovered, old}, "recent": {models.AgentTypeStatusDiscovered, recent},
			"custom": {models.AgentTypeStatusCustom, old}, "built_in": {models.AgentTypeStatusBuiltin, old},
		} {
			require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id, Status: row.status, LastSeenAt: &row.seen}).Error)
		}
		require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: "packed", PackID: "p", PackVersion: "1"}).Error)
		n, err := models.PurgeDiscoveredAgentTypes(db, now)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		var ids []string
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id IN ?", []string{"old_a", "old_b", "packed", "recent", "custom", "built_in"}).Order("id").Pluck("id", &ids).Error)
		assert.Equal(t, []string{"built_in", "custom", "packed", "recent"}, ids)
	})
}
