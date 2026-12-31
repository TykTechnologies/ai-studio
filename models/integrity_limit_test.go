package models_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const alertsPerDay = models.IntegrityAlertsPerDay

// flood is what a client that sends new versions all the time does, with either
// kind.
type flood struct {
	kind  models.IntegrityKind
	call  func(app uint, from, to int, at time.Time) *models.LedgerCallRows
	store func(tx *gorm.DB, calls []*models.LedgerCallRows, now time.Time) (models.IntegrityOpened, error)
	prune func(db *gorm.DB, now time.Time) (int64, error)
	table string
}

func numbered(n int) []byte {
	h := hash(77)
	h[0], h[1], h[2] = byte(n>>16), byte(n>>8), byte(n)
	return h
}

var floods = map[string]flood{
	"tool definitions": {
		kind: models.IntegrityToolDefinition,
		call: func(app uint, from, to int, at time.Time) *models.LedgerCallRows {
			c := toolCall(fmt.Sprint("app", app), 0, at)
			c.Call.AppID, c.Tools = app, nil
			for n := from; n < to; n++ {
				c.Tools = append(c.Tools, models.ToolSighting{Server: "docs", Tool: "search", HashVersion: 1, Hash: numbered(n), Flags: []string{contextledger.FlagTags}})
			}
			return c
		},
		store: models.StoreToolDefinitions, prune: models.PruneToolDefinitionPins, table: "tool_definition_pins",
	},
	"instruction files": {
		kind: models.IntegrityInstructionFile,
		call: func(app uint, from, to int, at time.Time) *models.LedgerCallRows {
			c := fileCall(fmt.Sprint("app", app), 0, at)
			c.Call.AppID, c.Files = app, nil
			for n := from; n < to; n++ {
				c.Files = append(c.Files, models.FileSighting{Name: "CLAUDE.md", HashVersion: 1, Hash: numbered(n), Flags: []string{contextledger.FlagTags}, Confidence: "high"})
			}
			return c
		},
		store: models.StoreInstructionFiles, prune: models.PruneInstructionFiles, table: "instruction_file_versions",
	},
}

// opened are the numbers of alerts of a models.IntegrityOpened.
type opened struct{ Alerts, TooMany int64 }

func (f flood) see(t *testing.T, db *gorm.DB, now time.Time, calls ...*models.LedgerCallRows) opened {
	t.Helper()
	var all models.IntegrityOpened
	require.NoError(t, db.Transaction(func(tx *gorm.DB) (err error) {
		all, err = f.store(tx, calls, now)
		return err
	}))
	return opened{int64(len(all.Alerts)), int64(len(all.TooMany))}
}

func (f flood) limit(t *testing.T, db *gorm.DB, app uint) (l models.IntegrityAlertLimit) {
	t.Helper()
	require.NoError(t, db.Where("kind = ? AND namespace = ? AND app_id = ?", f.kind, models.DefaultNamespace, app).First(&l).Error)
	return l
}

func count(t *testing.T, db *gorm.DB, table string) (n int64) {
	t.Helper()
	require.NoError(t, db.Table(table).Count(&n).Error)
	return n
}

func eachFlood(t *testing.T, test func(t *testing.T, db *gorm.DB, f flood)) {
	for name, f := range floods {
		t.Run(name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				migrateFiles(t, db)
				test(t, db, f)
			})
		})
	}
}

func TestIntegrityAlertLimit_Postgres(t *testing.T) {
	eachFlood(t, func(t *testing.T, db *gorm.DB, f flood) {
		noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-60 * time.Hour)
		assert.Equal(t, opened{alertsPerDay - 1, 0}, f.see(t, db, noon, f.call(1, 0, alertsPerDay-1, noon)))
		assert.Equal(t, opened{0, 0}, f.see(t, db, noon, f.call(1, 0, alertsPerDay-1, noon)), "seen again")
		l := f.limit(t, db, 1)
		assert.EqualValues(t, alertsPerDay-1, l.Opened)
		assert.Empty(t, l.Status)

		// Over the limit there is one alert that says so.
		at := noon.Add(time.Minute)
		assert.Equal(t, opened{1, 1}, f.see(t, db, at, f.call(1, alertsPerDay-1, alertsPerDay+10, at)))
		later := noon.Add(time.Hour)
		assert.Equal(t, opened{0, 0}, f.see(t, db, later, f.call(1, 0, alertsPerDay+20, later)))
		l = f.limit(t, db, 1)
		assert.Equal(t, models.IntegrityAlertOpen, l.Status)
		assert.EqualValues(t, 20, l.LeftOut, "each version once")
		assert.True(t, l.FirstAt.Equal(at), l.FirstAt)
		assert.True(t, l.LastAt.Equal(later), l.LastAt)
		assert.EqualValues(t, alertsPerDay, l.Opened)
		assert.EqualValues(t, alertsPerDay, count(t, db, "integrity_alerts"))
		assert.EqualValues(t, alertsPerDay+20, count(t, db, f.table), "the versions are recorded")

		// Another App, another namespace and the other kind have their own count.
		// A version that one of them has too gets its alert.
		assert.Equal(t, opened{3, 0}, f.see(t, db, later, f.call(2, alertsPerDay+19, alertsPerDay+22, later), f.call(1, alertsPerDay+19, alertsPerDay+20, later)))
		edge := "edge"
		c := f.call(1, 0, 3, later)
		c.Call.EdgeNamespace = &edge
		assert.Equal(t, opened{3, 0}, f.see(t, db, later, c))
		for _, other := range floods {
			if other.kind != f.kind {
				assert.Equal(t, opened{3, 0}, other.see(t, db, later, other.call(1, 0, 3, later)))
			}
		}

		// Closing it does not reset the count of the day.
		require.NoError(t, db.Model(&models.IntegrityAlertLimit{}).Where("status = ?", models.IntegrityAlertOpen).
			Updates(map[string]any{"status": models.IntegrityAlertClosed, "closed_by": 7, "closed_at": later}).Error)
		evening := noon.Add(11 * time.Hour)
		assert.Equal(t, opened{0, 0}, f.see(t, db, evening, f.call(1, alertsPerDay, alertsPerDay+30, evening)))
		assert.Equal(t, models.IntegrityAlertClosed, f.limit(t, db, 1).Status)

		// The next day has room again, also for what was left out. A replica whose
		// clock is behind does not open more.
		next := noon.Add(24 * time.Hour)
		assert.Equal(t, opened{27, 0}, f.see(t, db, next, f.call(1, alertsPerDay, alertsPerDay+30, next)), "three have App 2's")
		assert.Equal(t, models.IntegrityAlertClosed, f.limit(t, db, 1).Status)
		assert.Equal(t, opened{alertsPerDay - 27, 1}, f.see(t, db, next, f.call(1, 5000, 5000+alertsPerDay, next)))
		assert.Equal(t, opened{0, 0}, f.see(t, db, evening, f.call(1, 9000, 9001, evening)))
		l = f.limit(t, db, 1)
		assert.Equal(t, models.IntegrityAlertOpen, l.Status)
		assert.EqualValues(t, 27+1, l.LeftOut)
		assert.True(t, l.FirstAt.Equal(next), l.FirstAt)
		assert.True(t, l.LastAt.Equal(next), l.LastAt)
		assert.Zero(t, l.ClosedBy)
		assert.Nil(t, l.ClosedAt)
	})
}

// An open alert counts for its own tool or file name only, however the texts of
// others are put together.
func TestIntegrityAlertLimit_AlikeNames_Postgres(t *testing.T) {
	eachFlood(t, func(t *testing.T, db *gorm.DB, f flood) {
		now := time.Now().UTC()
		named := func(first, second string, n int) *models.LedgerCallRows {
			c := f.call(1, n, n+1, now)
			if len(c.Tools) > 0 {
				c.Tools[0].Server, c.Tools[0].Tool, c.Tools[0].Flags = first, second, nil
			} else {
				namespace := models.CanonicalNamespace(first)
				c.Call.EdgeNamespace, c.Files[0].Name = &namespace, second
			}
			return c
		}
		pairs := [][2]string{{"a", "bc"}, {"ab", "c"}, {"a1:b", "c"}, {"a", "b1:c"}, {"é", "x"}, {"", "a"}, {"a", ""}}
		for i, p := range pairs {
			f.see(t, db, now, named(p[0], p[1], 100+i))
		}
		require.NoError(t, db.Exec("UPDATE "+f.table+" SET status = ?, approved_at = ?", models.IntegrityApproved, now).Error)
		require.NoError(t, db.Exec("UPDATE integrity_alerts SET status = ?", models.IntegrityApproved).Error)
		namespaces := map[string]bool{}
		for _, p := range pairs { // each namespace has a limit of its own
			c := named(p[0], p[1], 0)
			if namespaces[*c.Call.EdgeNamespace] {
				continue
			}
			namespaces[*c.Call.EdgeNamespace] = true
			many := f.call(1, 0, alertsPerDay+1, now)
			many.Call.EdgeNamespace = c.Call.EdgeNamespace
			f.see(t, db, now, many)
		}
		for i, p := range pairs {
			assert.Equal(t, opened{1, 0}, f.see(t, db, now, named(p[0], p[1], 200+i)), p)
			assert.Equal(t, opened{}, f.see(t, db, now, named(p[0], p[1], 300+i)), p)
		}
	})
}

// Who used up the limit cannot hide a change to something approved: the first one
// of each approved tool or file name still has its alert, and those after it
// count as left out.
func TestIntegrityAlertLimit_ChangesOfApproved_Postgres(t *testing.T) {
	eachFlood(t, func(t *testing.T, db *gorm.DB, f flood) {
		now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
		named := func(name string, from, to int) *models.LedgerCallRows {
			c := f.call(1, from, to, now)
			for i := range c.Tools {
				c.Tools[i].Tool, c.Tools[i].Flags = name, nil
			}
			for i := range c.Files {
				c.Files[i].Name, c.Files[i].Flags = name, []string{contextledger.FlagChanged}
			}
			return c
		}
		if f.kind == models.IntegrityToolDefinition { // no alert: seen for the first time
			assert.Zero(t, f.see(t, db, now, named("one", 5000, 5001), named("two", 6000, 6001)))
		} else {
			f.see(t, db, now, named("one", 5000, 5001), named("two", 6000, 6001))
			require.NoError(t, db.Exec("UPDATE integrity_alerts SET status = ?", models.IntegrityAlertApproved).Error)
		}
		before := count(t, db, "integrity_alerts")
		require.NoError(t, db.Exec("UPDATE "+f.table+" SET status = ?, approved_at = ?", models.IntegrityApproved, now).Error)
		f.see(t, db, now, f.call(1, 0, alertsPerDay+1, now))
		assert.Equal(t, models.IntegrityAlertOpen, f.limit(t, db, 1).Status)

		got := f.see(t, db, now, named("one", 5001, 5004), named("two", 6001, 6002), f.call(1, 7000, 7010, now))
		assert.Equal(t, opened{2, 0}, got)
		assert.Equal(t, opened{}, f.see(t, db, now, named("one", 5004, 5005)), "one is open")
		assert.EqualValues(t, alertsPerDay+2, count(t, db, "integrity_alerts"))
		var about []string
		column := map[bool]string{true: "tool", false: "name"}[f.kind == models.IntegrityToolDefinition]
		require.NoError(t, db.Table(f.table).Where("id IN (SELECT version_id FROM integrity_alerts WHERE status = ?)", models.IntegrityAlertOpen).
			Where(column+" IN ?", []string{"one", "two"}).Order(column).Pluck(column, &about).Error)
		assert.Equal(t, []string{"one", "two"}, about)
		const approvedOnes, firstChanges = 2, 2 // of "one" and "two"
		assert.EqualValues(t, count(t, db, f.table)-approvedOnes-(alertsPerDay-before)-firstChanges, f.limit(t, db, 1).LeftOut, "every other one")

		// Once that is closed, the next change has its alert.
		require.NoError(t, db.Exec("UPDATE integrity_alerts SET status = ? WHERE version_id IN (SELECT id FROM "+f.table+" WHERE "+column+" = 'one')", models.IntegrityAlertClosed).Error)
		assert.Equal(t, opened{1, 0}, f.see(t, db, now, named("one", 5004, 5006)))
	})
}

// The alert about too many changes is as serious as the worst of them. One that
// hides text raises it once, also when it is open, or closed that day.
func TestIntegrityAlertLimit_Raised_Postgres(t *testing.T) {
	f := floods["instruction files"]
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
		changed := func(from, to int) *models.LedgerCallRows {
			c := f.call(1, from, to, now)
			for i := range c.Files {
				c.Files[i].Flags = []string{contextledger.FlagChanged}
			}
			return c
		}
		assert.Equal(t, opened{alertsPerDay, 1}, f.see(t, db, now, changed(0, alertsPerDay+1)))
		l := f.limit(t, db, 1)
		assert.Equal(t, []string{contextledger.FlagChanged}, l.Flags)
		assert.True(t, l.RaisedAt.Equal(now), l.RaisedAt)
		assert.NotContains(t, l.Message(), "hide text")
		assert.Contains(t, l.Message(), "App 1 in namespace default has more new or changed instruction files")
		assert.Contains(t, l.Message(), "counted and not listed one by one: 1 so far")
		later := now.Add(time.Minute)
		assert.Equal(t, opened{}, f.see(t, db, later, changed(2000, 2001)), "no worse")
		assert.True(t, f.limit(t, db, 1).RaisedAt.Equal(now))

		hides := now.Add(time.Hour)
		assert.Equal(t, opened{0, 1}, f.see(t, db, hides, changed(2001, 2002), f.call(1, 3000, 3002, now)), "while it is open")
		l = f.limit(t, db, 1)
		assert.Equal(t, []string{contextledger.FlagChanged, contextledger.FlagTags}, l.Flags)
		assert.True(t, l.RaisedAt.Equal(hides), l.RaisedAt)
		assert.True(t, l.FirstAt.Equal(now), "the count goes on")
		assert.EqualValues(t, 5, l.LeftOut)
		assert.Contains(t, l.Message(), "Some of them hide text.")
		assert.Equal(t, opened{}, f.see(t, db, hides, f.call(1, 3002, 3003, now)), "once")

		closeIt := func(flags string) {
			require.NoError(t, db.Exec("UPDATE integrity_alert_limits SET status = ?, closed_by = 7, closed_at = ?, flags = ?", models.IntegrityAlertClosed, hides, flags).Error)
		}
		closeIt(`["changed_in_session"]`) // as if nothing had hidden text until then
		assert.Equal(t, opened{}, f.see(t, db, hides, changed(4000, 4001)))
		assert.Equal(t, models.IntegrityAlertClosed, f.limit(t, db, 1).Status)
		assert.Equal(t, opened{0, 1}, f.see(t, db, hides, f.call(1, 5000, 5001, now)))
		l = f.limit(t, db, 1)
		assert.Equal(t, models.IntegrityAlertOpen, l.Status)
		assert.Zero(t, l.ClosedBy)
	})
}

// Two replicas that store other versions of an App at once open no more than the
// limit together, and do not wait for each other for ever.
func TestIntegrityAlertLimit_Replicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	for name, f := range floods {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			const replicas, batches, each = 4, 10, 60
			results := make([]opened, replicas)
			var g errgroup.Group
			for r := range replicas {
				g.Go(func() error {
					for b := range batches {
						from := (r*batches + b) * each
						apps := []uint{1, 2} // in either order, and App 2 has only a few
						calls := []*models.LedgerCallRows{f.call(apps[r%2], from, from+each, now), f.call(3, 100000, 100005, now)}
						if b%2 == 0 {
							calls[0], calls[1] = calls[1], calls[0]
						}
						if err := db.Transaction(func(tx *gorm.DB) error {
							got, err := f.store(tx, calls, now)
							results[r].Alerts += int64(len(got.Alerts))
							results[r].TooMany += int64(len(got.TooMany))
							return err
						}); err != nil {
							return err
						}
					}
					return nil
				})
			}
			require.NoError(t, g.Wait())
			var all opened
			for _, r := range results {
				all.Alerts += r.Alerts
				all.TooMany += r.TooMany
			}
			assert.Equal(t, opened{2*alertsPerDay + 5, 2}, all)
			assert.EqualValues(t, 2*alertsPerDay+5, count(t, db.Where("kind = ?", f.kind), "integrity_alerts"))
			for _, app := range []uint{1, 2} {
				l := f.limit(t, db, app)
				assert.EqualValues(t, alertsPerDay, l.Opened)
				assert.Positive(t, l.LeftOut)
				assert.LessOrEqual(t, l.LeftOut, int64(replicas/2*batches*each-alertsPerDay), "less if ids of batches that ran at once are mixed: see LeftOutTo")
			}
		})
	}
}

// waitForLock waits until a statement on table waits for a lock.
func waitForLock(t *testing.T, db *gorm.DB, table string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting int64
		return db.Raw("SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE ? AND datname = current_database()", "%"+table+"%").Scan(&waiting).Error == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond)
}

// A version that several Apps had, each over its limit, counts for all of them.
func TestIntegrityAlertLimit_SeveralApps(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	migrateFiles(t, db)
	now := time.Now().UTC()
	for _, f := range floods {
		f.see(t, db, now, f.call(1, 0, 1, now), f.call(2, 0, 1, now))
		require.NoError(t, db.Exec("UPDATE integrity_alert_limits SET opened = ? WHERE kind = ?", alertsPerDay, f.kind).Error)
		require.NoError(t, db.Exec("INSERT INTO integrity_alert_limits (kind, namespace, app_id, day, opened, active_at) SELECT kind, namespace, 2, day, opened, active_at FROM integrity_alert_limits WHERE kind = ? AND app_id = 1 ON CONFLICT DO NOTHING", f.kind).Error)
		assert.Equal(t, opened{0, 2}, f.see(t, db, now, f.call(1, 5, 7, now), f.call(2, 5, 7, now)))
		for _, app := range []uint{1, 2} {
			l := f.limit(t, db, app)
			assert.Equal(t, models.IntegrityAlertOpen, l.Status)
			assert.EqualValues(t, 2, l.LeftOut)
		}
	}
}

// Two replicas that open the alert of one version at once count it once.
func TestIntegrityAlertLimit_SameVersion_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	for name, f := range floods {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			f.see(t, db, now, f.call(1, 0, 3, now))
			require.NoError(t, db.Exec("DELETE FROM integrity_alerts").Error)
			require.NoError(t, db.Exec("UPDATE integrity_alert_limits SET opened = 0").Error)

			first := db.Begin()
			defer first.Rollback()
			got, err := f.store(first, []*models.LedgerCallRows{f.call(1, 0, 3, now)}, now)
			require.NoError(t, err)
			assert.Len(t, got.Alerts, 3)
			second := make(chan int64, 1)
			go func() {
				var got models.IntegrityOpened
				assert.NoError(t, db.Transaction(func(tx *gorm.DB) (err error) {
					got, err = f.store(tx, []*models.LedgerCallRows{f.call(1, 0, 3, now)}, now)
					return err
				}))
				second <- int64(len(got.Alerts))
			}()
			waitForLock(t, db, "integrity_alert_limits")
			require.NoError(t, first.Commit().Error)
			assert.Zero(t, <-second)
			assert.EqualValues(t, 3, f.limit(t, db, 1).Opened)
		})
	}
}

// What nobody approved goes with its alert and sessions once it was not seen for
// the retention. An approval stays, and so does an open alert on a change to it.
func TestIntegrityRetention_Postgres(t *testing.T) {
	eachFlood(t, func(t *testing.T, db *gorm.DB, f flood) {
		now := time.Now().UTC()
		old := now.AddDate(0, 0, -91)
		other := f.call(1, 5000, 5003, old) // of a tool or file that nobody approved
		for i := range other.Tools {
			other.Tools[i].Tool = "find"
		}
		for i := range other.Files {
			other.Files[i].Name = "AGENTS.md"
		}
		assert.EqualValues(t, 3+4, f.see(t, db, old, other, f.call(1, 0, 4, old)).Alerts)
		set := func(n int, values map[string]any) {
			column := map[bool]string{true: "definition_hash", false: "content_hash"}[f.kind == models.IntegrityToolDefinition]
			var id uint
			require.NoError(t, db.Table(f.table).Where(column+" = ?", numbered(n)).Pluck("id", &id).Error)
			if status, ok := values["alert"]; ok {
				require.NoError(t, db.Model(&models.IntegrityAlert{}).Where("kind = ? AND version_id = ?", f.kind, id).Update("status", status).Error)
				delete(values, "alert")
			}
			if len(values) > 0 {
				require.NoError(t, db.Table(f.table).Where("id = ?", id).Updates(values).Error)
			}
		}
		set(0, map[string]any{"status": models.IntegrityApproved, "approved_at": old, "alert": models.IntegrityAlertApproved})
		set(1, map[string]any{"alert": models.IntegrityAlertClosed})
		set(3, map[string]any{"last_seen_at": now})
		n, err := f.prune(db, now)
		require.NoError(t, err)
		assert.EqualValues(t, 3+1, n, "of the other one, and the closed one")
		assert.EqualValues(t, 3, count(t, db, f.table))
		assert.EqualValues(t, 3, count(t, db, "integrity_alerts"))
		assert.EqualValues(t, 3, count(t, db, "integrity_alert_sessions"))

		set(2, map[string]any{"alert": models.IntegrityAlertClosed})
		n, err = f.prune(db, now)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n, "closed by now")

		// The count goes too, not before.
		require.NoError(t, models.PruneIntegrityAlertLimits(db, old.AddDate(0, 0, 89)))
		assert.EqualValues(t, 1, count(t, db, "integrity_alert_limits"))
		require.NoError(t, models.PruneIntegrityAlertLimits(db, now))
		assert.Zero(t, count(t, db, "integrity_alert_limits"))
	})
}

// An old call that is stored late while the retention runs leaves no alert whose
// version is deleted.
func TestIntegrityRetention_OldCallStored_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	for name, f := range floods {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			old := now.AddDate(0, 0, -91)
			f.see(t, db, old, f.call(1, 0, 3, old))
			require.NoError(t, db.Exec("DELETE FROM integrity_alerts").Error)
			call := db.Begin()
			defer call.Rollback()
			_, err := f.store(call, []*models.LedgerCallRows{f.call(1, 0, 3, old)}, now)
			require.NoError(t, err)
			pruned := make(chan error, 1)
			go func() { _, err := f.prune(db, now); pruned <- err }()
			waitForLock(t, db, f.table)
			require.NoError(t, call.Commit().Error)
			require.NoError(t, <-pruned)
			var without int64
			require.NoError(t, db.Raw("SELECT count(*) FROM integrity_alerts WHERE kind = ? AND version_id NOT IN (SELECT id FROM "+f.table+")", f.kind).Scan(&without).Error)
			assert.Zero(t, without)
		})
	}
}

func TestAppDelete_IntegrityAlertLimits(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	app := &models.App{Name: "a", UserID: 1}
	require.NoError(t, db.Create(app).Error)
	now := time.Now().UTC()
	for _, f := range floods {
		f.see(t, db, now, f.call(app.ID, 0, 1, now), f.call(app.ID+1, 1, 2, now))
	}
	assert.EqualValues(t, 4, count(t, db, "integrity_alert_limits"))
	require.NoError(t, app.Delete(db))
	var left []uint
	require.NoError(t, db.Model(&models.IntegrityAlertLimit{}).Pluck("app_id", &left).Error)
	assert.Equal(t, []uint{app.ID + 1, app.ID + 1}, left)
}

// The prune and the deletion of an App lock the rows in the order batches do, so
// that neither can deadlock with one.
func TestIntegrityAlertLimit_DeleteOrder_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	require.NoError(t, models.InitModels(db))
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -200)
	for name, remove := range map[string]func(app *models.App) error{
		"prune":      func(*models.App) error { return models.PruneIntegrityAlertLimits(db, now) },
		"App delete": func(app *models.App) error { return app.Delete(db) },
	} {
		t.Run(name, func(t *testing.T) {
			user := &models.User{Name: name, Email: strings.ReplaceAll(name, " ", "") + "@example.com"}
			require.NoError(t, db.Create(user).Error)
			app := &models.App{Name: name, UserID: user.ID}
			require.NoError(t, app.Create(db))
			lock := func(tx *gorm.DB, namespace string) error {
				var l models.IntegrityAlertLimit
				return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("app_id = ? AND namespace = ?", app.ID, namespace).First(&l).Error
			}
			for _, namespace := range []string{"b", "a", "B"} { // not stored in order
				require.NoError(t, db.Create(&models.IntegrityAlertLimit{Kind: models.IntegrityToolDefinition, Namespace: namespace, AppID: app.ID, Day: old, ActiveAt: old}).Error)
			}
			batch := db.Begin()
			defer batch.Rollback()
			require.NoError(t, lock(batch, "B"))
			removed := make(chan error, 1)
			go func() { removed <- remove(app) }()
			waitForLock(t, db, "integrity_alert_limits")
			require.NoError(t, batch.Exec("SET LOCAL lock_timeout = '2s'").Error)
			assert.NoError(t, lock(batch, "a"))
			assert.NoError(t, lock(batch, "b"))
			require.NoError(t, batch.Rollback().Error)
			require.NoError(t, <-removed)
			assert.Zero(t, count(t, db.Where("app_id = ?", app.ID), "integrity_alert_limits"))
		})
	}
}

// The prune deletes in batches, and only idle rows: not those of an App that are
// idle in another namespace, or for the other kind.
func TestPruneIntegrityAlertLimits_Batches_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		now := time.Now().UTC()
		old := now.AddDate(0, 0, -200)
		var rows []models.IntegrityAlertLimit
		used := map[models.IntegrityKind]string{models.IntegrityToolDefinition: "a", models.IntegrityInstructionFile: "b"}
		for kind := range used {
			for app := range uint(601) {
				for _, namespace := range []string{"a", "b"} {
					l := models.IntegrityAlertLimit{Kind: kind, Namespace: namespace, AppID: app + 1, Day: old, ActiveAt: old}
					if app%100 == 0 && namespace == used[kind] {
						l.ActiveAt = now
					}
					rows = append(rows, l)
				}
			}
		}
		require.NoError(t, db.CreateInBatches(rows, 200).Error)
		require.NoError(t, models.PruneIntegrityAlertLimits(db, now))
		assert.EqualValues(t, 2*7, count(t, db, "integrity_alert_limits"))
		for kind, namespace := range used {
			assert.EqualValues(t, 7, count(t, db.Where("kind = ? AND namespace = ? AND app_id % 100 = 1", kind, namespace), "integrity_alert_limits"))
		}
	})
}

// A row that is in use again when the prune gets its lock stays.
func TestPruneIntegrityAlertLimits_UsedAgain_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -200)
	for app := range uint(3) {
		require.NoError(t, db.Create(&models.IntegrityAlertLimit{Kind: models.IntegrityToolDefinition, Namespace: "a", AppID: app + 1, Day: old, ActiveAt: old}).Error)
	}
	batch := db.Begin()
	defer batch.Rollback()
	require.NoError(t, batch.Model(&models.IntegrityAlertLimit{}).Where("app_id = 2").Update("active_at", now).Error)
	pruned := make(chan error, 1)
	go func() { pruned <- models.PruneIntegrityAlertLimits(db, now) }()
	waitForLock(t, db, "integrity_alert_limits")
	require.NoError(t, batch.Commit().Error)
	require.NoError(t, <-pruned)
	var left []uint
	require.NoError(t, db.Model(&models.IntegrityAlertLimit{}).Pluck("app_id", &left).Error)
	assert.Equal(t, []uint{2}, left)
}

// A client that floods one tool or file name does not make every later call read
// all of its versions to find the approved one, or one with an open alert, also
// when there are many open alerts about others.
func TestIntegrityFlood_QueryPlans_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 1)
	migrateFiles(t, db)
	versionIndexes(t, db)
	for name, f := range floods {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			f.see(t, db, now, f.call(1, 0, 1, now))
			require.NoError(t, db.Exec("UPDATE "+f.table+" SET status = 'approved', approved_at = now()").Error)
			require.NoError(t, db.Exec("DELETE FROM integrity_alerts").Error)
			columns, name, hash := "namespace, hash_version, key_id, confidence", "name", "content_hash"
			if f.kind == models.IntegrityToolDefinition {
				columns, name, hash = "namespace, agent_type, wire_format, server, hash_version, key_id", "tool", "definition_hash"
			}
			// Many versions of the one that changes, and many other approved ones.
			for _, add := range [][3]string{{name, "pending", "60000"}, {name + " || n", "approved", "2000"}} {
				require.NoError(t, db.Exec("INSERT INTO "+f.table+" ("+columns+", "+name+", "+hash+", status, flags, first_seen_at, last_seen_at) SELECT "+columns+", "+add[0]+
					", sha256(n::text::bytea), '"+add[1]+"', '[]', now(), now() FROM "+f.table+", generate_series(1, "+add[2]+") n WHERE id = (SELECT min(id) FROM "+f.table+")").Error)
			}
			alert := "INSERT INTO integrity_alerts (kind, version_id, status, flags, opened_at, last_seen_at) SELECT ?, "
			require.NoError(t, db.Exec(alert+"id, 'approved', '[]', now(), now() FROM "+f.table+" WHERE status = 'pending'", f.kind).Error)
			require.NoError(t, db.Exec(alert+"1000000 + n, 'open', '[]', now(), now() FROM generate_series(1, 50000) n", f.kind).Error)
			require.NoError(t, db.Save(&models.IntegrityAlertLimit{Kind: f.kind, Namespace: models.DefaultNamespace, AppID: 1, Day: now.Truncate(24 * time.Hour), Opened: alertsPerDay, ActiveAt: now}).Error)
			require.NoError(t, db.Exec("ANALYZE").Error)

			var approved, open []string
			explain := func(tx *gorm.DB) {
				sql := tx.Statement.SQL.String()
				into := &approved
				switch {
				case strings.Contains(sql, f.table) && strings.Contains(sql, "integrity_alerts"):
					into = &open
				case tx.Statement.Table != f.table || !strings.Contains(sql, "status = 'approved'"):
					return
				}
				rows, err := tx.Statement.ConnPool.QueryContext(t.Context(), "EXPLAIN "+sql, tx.Statement.Vars...)
				require.NoError(t, err)
				var lines []string
				for rows.Next() {
					var line string
					require.NoError(t, rows.Scan(&line))
					lines = append(lines, line)
				}
				require.NoError(t, rows.Close())
				*into = append(*into, strings.Join(lines, "\n"))
			}
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("plan "+name, explain))
			require.NoError(t, db.Callback().Row().After("gorm:row").Register("plan "+name, explain))
			assert.Equal(t, opened{1, 0}, f.see(t, db, now, f.call(1, 7000, 7001, now)), "the first change of the approved one")
			require.NotEmpty(t, approved)
			for _, plan := range approved {
				// By either index it reads approved versions only, whatever the client sends.
				assert.Regexp(t, `idx_`+f.table+`_approved|Index Cond: \(\(status\)::text = 'approved'::text\)`, plan)
				assert.NotContains(t, plan, "Seq Scan on "+f.table)
			}
			require.NotEmpty(t, open)
			for _, plan := range open {
				scans := regexp.MustCompile(`.* on `+f.table+`.*`).FindAllString(plan, -1)
				assert.Len(t, scans, 2, plan)
				for _, scan := range scans {
					assert.Contains(t, scan, f.table+"_pkey", "only versions by id:\n"+plan)
				}
			}
		})
	}
}
