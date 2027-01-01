package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// nextDay makes s search again where it was finished, as when the cutoff changes.
func nextDay(s *Service) {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	clear(s.watch.finished)
	clear(s.watch.keptAt)
}

// set changes a setting of the test's Postgres database.
func set(t *testing.T, db *gorm.DB, setting, value string) {
	t.Helper()
	var name string
	require.NoError(t, db.Raw("SELECT current_database()").Scan(&name).Error)
	require.NoError(t, db.Exec(fmt.Sprintf("ALTER DATABASE %q SET %s = '%s'", name, setting, value)).Error)
	conns, err := db.DB()
	require.NoError(t, err)
	conns.SetMaxIdleConns(0) // the next ones have it
}

// proxyLogs stores n logs of a time.
func proxyLogs(t *testing.T, db *gorm.DB, n int, happened, stored time.Time) {
	t.Helper()
	rows := slices.Repeat([]models.ProxyLog{{Model: gorm.Model{CreatedAt: stored}, TimeStamp: happened}}, n)
	require.NoError(t, db.CreateInBatches(&rows, 200).Error)
}

// A run deletes the same rows as one that searches from the oldest each time: also
// when more than a batch have the same time, when the newest have the lowest ids,
// and between rows that are kept. The database's time zone makes no difference: an
// hour too much would pass over the rest of those with one time.
func TestPurge_Position_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		if isPostgres(db) {
			set(t, db, "timezone", "Europe/Berlin")
		}
		keep(db, logs, ptr(40))
		proxyLogs(t, db, 5, ago(3), ago(3))
		proxyLogs(t, db, deleteBatch+5, ago(45), ago(45))
		proxyLogs(t, db, 7, ago(47), ago(1)) // kept: reported late
		proxyLogs(t, db, deleteBatch+5, ago(50), ago(50))
		proxyLogs(t, db, 3, ago(60), ago(60))
		proxyLogs(t, db, 2, ago(60), ago(60))
		require.NoError(t, db.Exec("UPDATE proxy_logs SET time_stamp = NULL WHERE id > ?", 2*deleteBatch+25).Error)
		assert.Equal(t, []result{{logs, models.RetentionBatch, 2*deleteBatch + 13, models.RetentionDone}}, results(purge(t, s)))
		assert.EqualValues(t, 5+7+2, count(t, db, &models.ProxyLog{}))
	})
}

// A row that is stored behind the position is deleted before the run is done.
func TestPurge_StoredBehindPosition_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		stored := false
		s, _ := purger(t, db, func() {
			if !stored {
				stored = true
				proxyLogs(t, db, deleteBatch+1, ago(60), ago(60))
			}
		})
		keep(db, logs, ptr(40))
		proxyLogs(t, db, deleteBatch+5, ago(50), ago(50))
		assert.Equal(t, []result{{logs, models.RetentionBatch, 2*deleteBatch + 6, models.RetentionDone}}, results(purge(t, s)))
		assert.Zero(t, count(t, db, &models.ProxyLog{}))
	})
}

// searchesIn says whether a statement is the search of a batch: on Postgres the
// DELETE itself, on SQLite the one before it.
func searchesIn(tx *gorm.DB, dataset models.RetentionDataset) bool {
	sql := tx.Statement.SQL.String()
	if isPostgres(tx) {
		return strings.HasPrefix(sql, "DELETE FROM") && strings.Contains(sql, string(dataset))
	}
	return strings.HasPrefix(sql, "SELECT r.id FROM "+string(dataset)) || strings.HasPrefix(sql, "SELECT id FROM `"+string(dataset)+"`")
}

// batches says of each batch of a data set whether it went on after a position.
func batches(t *testing.T, db *gorm.DB, dataset models.RetentionDataset) *[]bool {
	t.Helper()
	after := new([]bool)
	require.NoError(t, db.Callback().Row().Before("*").Register("test:batches", func(tx *gorm.DB) {
		if searchesIn(tx, dataset) {
			*after = append(*after, strings.Contains(tx.Statement.SQL.String(), ".id > "))
		}
	}))
	return after
}

// stoppedPass is a pass whose time is up after n batches.
func stoppedPass(t *testing.T, s *Service, c *testClock, after *[]bool, n int) []Run {
	t.Helper()
	*after = nil
	runs, err := s.Purge(context.Background(), func() bool {
		if len(*after) == n {
			c.uptime += workTime
		}
		return true
	})
	require.NoError(t, err)
	s.watch.last = s.clock()
	return runs
}

// A run that its time has stopped is taken up after the last row deleted, and is
// done only when a search from the oldest row finds nothing.
func TestPurge_GoesOnInNextPass_Postgres(t *testing.T) {
	for _, dataset := range []models.RetentionDataset{logs, chats} {
		t.Run(string(dataset), func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				s, c := purger(t, db, nil)
				after := batches(t, db, dataset)
				if dataset == logs {
					keep(db, chats, nil)
					keep(db, logs, ptr(40))
					proxyLogs(t, db, 2*deleteBatch+5, ago(50), ago(50))
				} else {
					old(t, db, ago(50), 2*deleteBatch+5)
				}
				stopped := []result{{dataset, models.RetentionBatch, deleteBatch, models.RetentionStopped}}
				assert.Equal(t, stopped, results(stoppedPass(t, s, c, after, 1)))
				assert.Equal(t, []bool{false}, *after)
				assert.Equal(t, stopped, results(stoppedPass(t, s, c, after, 1)))
				assert.Equal(t, []bool{true}, *after)

				rows := int64(5)
				if dataset == logs { // a late chat record is not deleted in its day
					proxyLogs(t, db, 1, ago(60), ago(60))
					rows++
				}
				*after = nil
				assert.Equal(t, []result{{dataset, models.RetentionBatch, rows, models.RetentionDone}}, results(purge(t, s)))
				want := []bool{true, true, false}
				if dataset == logs {
					want = append(want, true, false) // the row behind it, and once more
				}
				assert.Equal(t, want, *after)
				var n int64
				require.NoError(t, db.Table(string(dataset)).Count(&n).Error)
				assert.Zero(t, n)
				assert.Empty(t, s.watch.stopped)
			})
		})
	}
}

// The position isn't used again after anything but the end of a pass's time.
func TestPurge_PositionDropped_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		after := batches(t, db, logs)
		broken, fails := errors.New("no answer"), false
		require.NoError(t, db.Callback().Row().Before("*").Register("test:fails", func(tx *gorm.DB) {
			if fails && strings.HasPrefix(tx.Statement.SQL.String(), "DELETE FROM") {
				_ = tx.AddError(broken)
			}
		}))
		for name, between := range map[string]func(s *Service){
			"new cutoff": func(*Service) { keep(db, logs, ptr(39)) },
			"lease lost between passes": func(s *Service) {
				_, err := s.Purge(ctx, never)
				require.NoError(t, err)
			},
			"lease lost in a pass": func(s *Service) {
				n := len(*after)
				_, err := s.Purge(ctx, func() bool { return len(*after) == n })
				require.NoError(t, err)
			},
			"failure": func(s *Service) {
				fails = true
				defer func() { fails = false }()
				runs, err := s.Purge(ctx, always)
				require.NoError(t, err)
				require.Equal(t, []result{{logs, models.RetentionBatch, 0, models.RetentionFailed}}, results(runs))
			},
		} {
			t.Run(name, func(t *testing.T) {
				s, c := purger(t, db, nil)
				require.NoError(t, db.Exec("DELETE FROM proxy_logs").Error)
				keep(db, chats, nil)
				keep(db, logs, ptr(40))
				proxyLogs(t, db, 3*deleteBatch, ago(50), ago(50))
				stoppedPass(t, s, c, after, 1)
				require.Len(t, s.watch.stopped, 1)
				between(s)
				*after = nil
				require.Len(t, purge(t, s), 1)
				require.NotEmpty(t, *after)
				assert.False(t, (*after)[0])
				assert.Zero(t, count(t, db, &models.ProxyLog{}))
			})
		}
	})
}

// Of chat records it is only for the same day and cutoff.
func TestPurge_PositionOfDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, c := purger(t, db, nil)
		after := batches(t, db, chats)
		wrong, day := ago(60), ago(50)
		old(t, db, wrong, 3)
		old(t, db, day, 3*deleteBatch)
		seal(t, s, wrong, day)
		sealedAgo(t, db, time.Hour)
		add := func(n int) {
			res := db.Model(&models.UsageDailyState{}).Where("day = ?", wrong).Update("records", gorm.Expr("records + ?", n))
			require.NoError(t, res.Error)
			require.EqualValues(t, 1, res.RowsAffected)
		}
		add(1) // so that its records stay
		stoppedPass(t, s, c, after, 1)
		require.Equal(t, []bool{false}, *after)
		keep(db, chats, ptr(39))
		stoppedPass(t, s, c, after, 1)
		require.Equal(t, []bool{false}, *after, "another cutoff")

		add(-1)
		*after = nil
		assert.Equal(t, []result{{chats, models.RetentionBatch, deleteBatch + 3, models.RetentionDone}}, results(purge(t, s)))
		assert.Equal(t, []bool{false, true, false, true, true, false}, *after, "the earlier day, then the one that was stopped")
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
	})
}

// A batch that is rolled back doesn't move the position, or its rows would be
// passed over.
func TestDelete_RolledBackKeepsPosition_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, _ := purger(t, db, nil)
		keep(db, logs, ptr(40))
		proxyLogs(t, db, 3, ago(50), ago(50))
		day := ago(50)
		old(t, db, day, 3)
		seal(t, s, day)
		sealedAgo(t, db, time.Hour)
		broken, fails := errors.New("no answer"), false
		require.NoError(t, db.Callback().Create().Before("*").Register("test:run", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*models.RetentionRun); ok && fails {
				_ = tx.AddError(broken)
			}
		}))
		for name, del := range map[string]func(p *position) (int64, error){
			"proxy logs": func(p *position) (int64, error) {
				return s.deleteEventsBatch(ctx, logs, ago(40), p, &models.RetentionRun{Dataset: logs})
			},
			"chat records": func(p *position) (int64, error) {
				return s.deleteSealedBatch(ctx, day, p, &models.RetentionRun{Dataset: chats})
			},
		} {
			var p position
			fails = true
			_, err := del(&p)
			require.ErrorIs(t, err, broken, name)
			assert.Zero(t, p, name)
			fails = false
			n, err := del(&p)
			require.NoError(t, err)
			assert.EqualValues(t, 3, n, name)
			assert.NotZero(t, p, name)
		}
	})
}

// SQLite compares the text of a time, and the same time can be written in several
// ways: the position has to be the text that is stored.
func TestPurge_PositionAsStored(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := purger(t, db, nil)
	keep(db, logs, ptr(40))
	const each = deleteBatch/2 + 100
	at := ago(50).Add(5 * time.Hour)
	texts := []string{
		at.Format("2006-01-02 15:04:05"), at.Format("2006-01-02 15:04:05-07:00"), at.Format("2006-01-02 15:04:05.000-07:00"),
		at.Format("2006-01-02T15:04:05Z"), at.In(time.FixedZone("", 2*3600)).Format("2006-01-02 15:04:05-07:00"),
	}
	proxyLogs(t, db, each*len(texts), at, at)
	for i, text := range texts {
		require.NoError(t, db.Exec("UPDATE proxy_logs SET time_stamp = CAST(? AS text) WHERE id > ? AND id <= ?", text, i*each, (i+1)*each).Error)
	}
	assert.Equal(t, []result{{logs, models.RetentionBatch, int64(each * len(texts)), models.RetentionDone}}, results(purge(t, s)))
	assert.Zero(t, count(t, db, &models.ProxyLog{}))
}

// The chat records of a day, of which more than a batch have the same time and the
// newest the lowest ids.
func TestPurge_PositionInDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		if isPostgres(db) { // read them as they are stored, whatever the planner likes
			set(t, db, "enable_indexscan", "off")
			set(t, db, "enable_bitmapscan", "off")
		}
		after := 0
		require.NoError(t, db.Callback().Row().Before("*").Register("test:after", func(tx *gorm.DB) {
			if searchesIn(tx, chats) && strings.Contains(tx.Statement.SQL.String(), "r.id > ") {
				after++
			}
		}))
		old(t, db, ago(50).Add(9*time.Hour), deleteBatch+5)
		old(t, db, ago(50), deleteBatch+5)
		assert.Equal(t, []result{{chats, models.RetentionBatch, 2*deleteBatch + 10, models.RetentionDone}}, results(purge(t, s)))
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
		assert.Equal(t, 3, after, "each batch but the first goes on after the last")
	})
}

// The rows that are never deleted are counted once for each cutoff, as that reads
// all that has expired, and again when it failed.
func TestPurge_CountsKeptOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		counts, broken, fails := map[string]int{}, errors.New("no answer"), true
		require.NoError(t, db.Callback().Query().After("*").Register("test:kept", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "time_stamp IS NULL") {
				if counts[tx.Statement.Table]++; fails {
					_ = tx.AddError(broken)
				}
			}
		}))
		for _, dataset := range []models.RetentionDataset{logs, chats} {
			keep(db, chats, nil)
			keep(db, dataset, ptr(40))
			fails = true
			runs, err := s.Purge(context.Background(), always)
			require.NoError(t, err)
			require.Len(t, runs, 1)
			assert.Equal(t, models.RetentionFailed, runs[0].Outcome)
			fails = false
			counts[string(dataset)] = 0
			purge(t, s)
			purge(t, s)
			assert.Equal(t, 1, counts[string(dataset)], dataset)
			keep(db, dataset, ptr(39))
			purge(t, s)
			assert.Equal(t, 2, counts[string(dataset)], "%s: another cutoff", dataset)
		}
	})
}

// searches counts the batches that look for expired proxy logs.
func searches(t *testing.T, db *gorm.DB) *int {
	t.Helper()
	n := new(int)
	require.NoError(t, db.Callback().Row().Before("*").Register("test:searches", func(tx *gorm.DB) {
		if searchesIn(tx, logs) {
			*n++
		}
	}))
	return n
}

// A run that has deleted all that expired isn't repeated until the cutoff changes:
// with a reader open, each empty search reads all that was deleted.
func TestPurge_FinishedForCutoff_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		n := searches(t, db)
		keep(db, chats, nil)
		keep(db, logs, ptr(40))
		proxyLogs(t, db, 5, ago(50), ago(50))
		require.Len(t, purge(t, s), 1)
		require.NotZero(t, *n)
		*n = 0
		require.Empty(t, purge(t, s))
		assert.Zero(t, *n)
		keep(db, logs, ptr(39))
		require.Empty(t, purge(t, s))
		assert.NotZero(t, *n, "a changed period")
		*n = 0
		s2, _ := purger(t, db, nil)
		require.Empty(t, purge(t, s2))
		assert.NotZero(t, *n, "after a restart")
	})
}

// Also when that search alone takes longer than a pass may work.
func TestPurge_FinishedAfterSlowSearch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, c := purger(t, db, nil)
		if !isPostgres(db) { // at noon, so the day doesn't end during the pass; Postgres goes by its own clock
			c.ahead = time.Until(ago(0).Add(12 * time.Hour))
			s.watch.last = s.clock()
		}
		n := searches(t, db)
		keep(db, chats, nil)
		keep(db, logs, ptr(40))
		_, err := s.Purge(context.Background(), func() bool { // asked before each search
			if *n > 0 {
				c.uptime += workTime
			}
			return true
		})
		require.NoError(t, err)
		*n = 0
		s.watch.last = s.clock()
		require.Empty(t, purge(t, s))
		assert.Zero(t, *n)
	})
}

// The second search is only for a replica that still leads.
func TestPurge_LeaseEndsAfterEmptySearch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, _ := purger(t, db, nil)
		n := searches(t, db)
		keep(db, chats, nil)
		keep(db, logs, ptr(40))
		_, err := s.Purge(context.Background(), func() bool { return *n == 0 })
		require.NoError(t, err)
		assert.Equal(t, 1, *n)
		assert.Empty(t, s.watch.finished)
	})
}

// A run that did not get to the end is taken up by the next pass, whatever ended it.
func TestPurge_NotFinished_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		n := searches(t, db)
		for name, during := range map[string]func(s *Service, c *testClock, leads *bool) (undo func()){
			"lease": func(_ *Service, _ *testClock, leads *bool) func() {
				*leads = false
				return func() { *leads = true }
			},
			"time": func(*Service, *testClock, *bool) func() { return func() {} }, // see leads
			"older replica": func(_ *Service, _ *testClock, _ *bool) func() {
				node(t, db, "old", nil, 0)
				return func() { require.NoError(t, db.Delete(&models.ClusterNode{NodeID: "old"}).Error) }
			},
			// The statement deletes nothing then, although rows are left.
			"period changed and back": func(*Service, *testClock, *bool) func() {
				keep(db, logs, ptr(60))
				return func() { keep(db, logs, ptr(40)) }
			},
		} {
			t.Run(name, func(t *testing.T) {
				leads, first, undo := true, true, func() {}
				var s *Service
				var c *testClock
				s, c = purger(t, db, func() {
					if first {
						first = false
						undo = during(s, c, &leads)
						if name == "older replica" {
							c.uptime += askReplicas
						}
					}
				})
				keep(db, chats, nil)
				keep(db, logs, ptr(40))
				require.NoError(t, db.Exec("DELETE FROM proxy_logs").Error)
				proxyLogs(t, db, deleteBatch+5, ago(50), ago(50))
				_, err := s.Purge(ctx, func() bool {
					if name == "time" && !first {
						c.uptime += workTime // a pause doesn't count
					}
					return leads
				})
				require.NoError(t, err)
				require.EqualValues(t, 5, count(t, db, &models.ProxyLog{}))
				undo()
				s.watch.last = s.clock()
				*n = 0
				_, err = s.Purge(ctx, func() bool { return leads })
				require.NoError(t, err)
				assert.NotZero(t, *n)
				assert.Zero(t, count(t, db, &models.ProxyLog{}))
			})
		}
	})
}

// Another replica, whose lease has just ended, can delete the rows that a batch has
// picked. The batch then deletes nothing, but there are more.
func TestPurge_EmptyBatchIsNotTheEnd_Postgres(t *testing.T) {
	for _, dataset := range []models.RetentionDataset{logs, chats} {
		t.Run(string(dataset), func(t *testing.T) {
			db := pgtest.OpenPostgres(t, 4)
			s, _ := purger(t, db, nil)
			if dataset == logs {
				keep(db, chats, nil)
				keep(db, logs, ptr(40))
				proxyLogs(t, db, deleteBatch+5, ago(50), ago(50))
			} else {
				old(t, db, ago(50), deleteBatch+5)
				seal(t, s, ago(50))
				sealedAgo(t, db, time.Hour)
			}
			other := db.Begin()
			defer other.Rollback()
			require.NoError(t, other.Exec("DELETE FROM "+string(dataset)+" WHERE id IN (SELECT id FROM "+string(dataset)+" ORDER BY time_stamp, id LIMIT ?)", deleteBatch).Error)
			if dataset == chats {
				require.NoError(t, other.Exec("UPDATE usage_daily_state SET purged = purged + ?", deleteBatch).Error)
			}
			done := make(chan []Run, 1)
			go func() {
				runs, _ := s.Purge(context.Background(), always)
				done <- runs
			}()
			require.Eventually(t, func() bool {
				var waiting int64
				err := db.Raw("SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()").Scan(&waiting).Error
				return err == nil && waiting > 0
			}, 30*time.Second, 10*time.Millisecond)
			require.NoError(t, other.Commit().Error)
			assert.Equal(t, []result{{dataset, models.RetentionBatch, 5, models.RetentionDone}}, results(<-done))
			var n int64
			require.NoError(t, db.Table(string(dataset)).Count(&n).Error)
			assert.Zero(t, n)
		})
	}
}

// How the database writes a time makes no difference to where the next batch goes
// on: after the newest row, to the microsecond.
func TestDelete_PositionDateStyle_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	s, _ := purger(t, db, nil)
	set(t, db, "DateStyle", "German, DMY")
	keep(db, logs, ptr(40))
	newest := time.Date(2025, 2, 1, 12, 0, 0, 123456000, time.UTC)
	storeEvent(t, db, logs, newest, newest)
	january := time.Date(2025, 1, 31, 12, 0, 0, 0, time.UTC)
	storeEvent(t, db, logs, january, january)
	var p position
	n, err := s.deleteEventsBatch(context.Background(), logs, ago(40), &p, nil)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n)
	assert.Equal(t, position{at: "2025-02-01 12:00:00.123456", id: 1}, p)
}

// Postgres writes no text for a time of -infinity, which only an import can store.
func TestPurge_PositionWithoutTime_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	s, _ := purger(t, db, nil)
	keep(db, chats, nil)
	keep(db, logs, ptr(40))
	proxyLogs(t, db, 2*deleteBatch+5, ago(50), ago(50))
	require.NoError(t, db.Exec("UPDATE proxy_logs SET time_stamp = '-infinity' WHERE id > ?", deleteBatch).Error)
	assert.Equal(t, []result{{logs, models.RetentionBatch, 2*deleteBatch + 5, models.RetentionDone}}, results(purge(t, s)))
	assert.Zero(t, count(t, db, &models.ProxyLog{}))
}
