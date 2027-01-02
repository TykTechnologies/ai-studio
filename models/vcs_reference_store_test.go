package models_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const shop = "https://github.com/acme/shop"

func TestVCSRepositoryIDs_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		first, err := models.VCSRepositoryIDs(db, []vcsref.Reference{{Type: "git", Repository: shop}, {Type: "jj", Repository: shop}, {Type: "hg", Repository: shop + "2"}})
		require.NoError(t, err)
		require.Len(t, first, 2)
		assert.NotZero(t, first[shop])
		assert.NotEqual(t, first[shop], first[shop+"2"])

		again, err := models.VCSRepositoryIDs(db, []vcsref.Reference{{Type: "svn", Repository: shop}, {Type: "git", Repository: shop + "3"}})
		require.NoError(t, err)
		assert.Equal(t, first[shop], again[shop])
		var r models.VCSRepository
		require.NoError(t, db.First(&r, first[shop]).Error)
		assert.Equal(t, "git", r.Type, "as first reported")

		none, err := models.VCSRepositoryIDs(db, nil)
		require.NoError(t, err)
		assert.Empty(t, none)

		// Another replica stores it between the read and the write.
		raced := false
		require.NoError(t, db.Callback().Create().Before("gorm:begin_transaction").Register("other_replica", func(tx *gorm.DB) {
			if !raced {
				raced = true
				require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Exec("INSERT INTO vcs_repositories (type, url) VALUES ('git', ?)", shop+"4").Error)
			}
		}))
		got, err := models.VCSRepositoryIDs(db, []vcsref.Reference{{Type: "git", Repository: shop + "4"}})
		require.NoError(t, err)
		assert.True(t, raced)
		assert.NotZero(t, got[shop+"4"])
	})
}

// Whoever writes the rows, a credential in the address is not stored, and an
// address that is refused is not in the error.
func TestVCSRows_HoldNoCredential_Postgres(t *testing.T) {
	const secret = "s3cretZQ"
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		raw := "https://ci:" + secret + "@GitHub.com/acme/shop.git?t=" + secret + "#" + secret
		repo := &models.VCSRepository{Type: "GIT", URL: raw}
		require.NoError(t, db.Create(repo).Error)
		report := &models.VCSReport{AppID: 1, UserID: 2, SessionID: "s", Type: "git", Repository: raw, Revision: "abc", ReceivedAt: sessionT0, ExpiresAt: sessionT0}
		require.NoError(t, db.Create(report).Error)
		require.NoError(t, db.Create(&models.VCSReport{AppID: 1, UserID: 2, SessionID: "local", Type: "git", ReceivedAt: sessionT0, ExpiresAt: sessionT0}).Error)

		var url, reported string
		require.NoError(t, db.Raw("SELECT url FROM vcs_repositories WHERE id = ?", repo.ID).Scan(&url).Error)
		require.NoError(t, db.Raw("SELECT repository FROM vcs_reports WHERE id = ?", report.ID).Scan(&reported).Error)
		assert.Equal(t, shop, url)
		assert.Equal(t, shop, reported)

		refused := "https://ci:1/" + secret + "@github.com/acme/shop"
		err := db.Create(&models.VCSRepository{Type: "git", URL: refused}).Error
		require.Error(t, err)
		assert.NotContains(t, err.Error(), secret)
		for i, remote := range []string{refused, "/home/ann/shop.git", "../shop", ""} { // the session still has a report
			require.NoError(t, db.Create(&models.VCSReport{AppID: 1, UserID: 2, SessionID: fmt.Sprint("t", i), Type: "git", Repository: remote, Revision: "abc",
				ReceivedAt: sessionT0, ExpiresAt: sessionT0}).Error)
		}
		var without int64
		require.NoError(t, db.Raw("SELECT COUNT(*) FROM vcs_reports WHERE repository = '' AND revision = 'abc'").Scan(&without).Error)
		assert.EqualValues(t, 4, without)
	})
}

func vcsCall(user uint, session string, repository uint, revision string, second int) *models.LLMChatRecord {
	r := sessionCall(1, user, session, "", second)
	if repository != 0 {
		r.VCSRepositoryID, r.VCSRevision = &repository, revision
	}
	return r
}

// storeRepositories creates the repositories from id to to.
func storeRepositories(t *testing.T, db *gorm.DB, from, to uint, created time.Time) {
	t.Helper()
	var rows []*models.VCSRepository
	for id := from; id <= to; id++ {
		rows = append(rows, &models.VCSRepository{ID: id, Type: "git", URL: fmt.Sprint(shop, id), CreatedAt: created})
	}
	require.NoError(t, db.CreateInBatches(rows, 100).Error)
}

// A session's calls are split by repository, and each keeps the revision of its
// first and last call, however the calls are batched and in whatever order the
// batches arrive.
func TestRecordSessions_Repositories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 7, 9, sessionT0)
		calls := func(user uint) []*models.LLMChatRecord {
			return []*models.LLMChatRecord{
				vcsCall(user, "s", 7, "a1", 0), vcsCall(user, "s", 8, "b1", 5), vcsCall(user, "s", 7, "a2", 10),
				vcsCall(user, "s", 0, "", 15), vcsCall(user, "s", 8, "", 20), vcsCall(user, "s", 7, "a3", 30), vcsCall(user, "other", 7, "x", 40),
				// Calls without a revision, at either end, do not hide the known ones.
				vcsCall(user, "s", 8, "", 1), vcsCall(user, "s", 8, "b2", 12), vcsCall(user, "s", 9, "", 33), vcsCall(user, "s", 9, "", 3),
			}
		}
		check := func(user uint, name string) {
			var got []models.WorkUnitRepository
			require.NoError(t, db.Order("repository_id").Find(&got, "work_unit_id = ?", sessionUnit(t, db, 1, user, "s").ID).Error)
			require.Len(t, got, 3, name)
			for i, want := range []models.WorkUnitRepository{
				{RepositoryID: 7, FirstRevision: "a1", LastRevision: "a3", FirstSeenAt: sessionT0, LastSeenAt: sessionT0.Add(30 * time.Second)},
				{RepositoryID: 8, FirstRevision: "b1", LastRevision: "b2", FirstSeenAt: sessionT0.Add(5 * time.Second), LastSeenAt: sessionT0.Add(12 * time.Second)},
				{RepositoryID: 9, FirstSeenAt: sessionT0.Add(3 * time.Second), LastSeenAt: sessionT0.Add(33 * time.Second)},
			} {
				assert.Equal(t, want.RepositoryID, got[i].RepositoryID, name)
				assert.Equal(t, want.FirstRevision, got[i].FirstRevision, name)
				assert.Equal(t, want.LastRevision, got[i].LastRevision, name)
				assert.True(t, want.FirstSeenAt.Equal(got[i].FirstSeenAt), "%s: %s", name, got[i].FirstSeenAt)
				assert.True(t, want.LastSeenAt.Equal(got[i].LastSeenAt), "%s: %s", name, got[i].LastSeenAt)
			}
		}

		require.NoError(t, recordSessions(db, calls(2)))
		check(2, "one batch")
		for user, order := range map[uint][]int{3: {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 4: {10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}, 5: {4, 2, 7, 5, 0, 10, 8, 6, 1, 9, 3}} {
			c := calls(user)
			for _, i := range order {
				require.NoError(t, recordSessions(db, c[i:i+1]))
			}
			check(user, fmt.Sprint(order))
		}

		// Collected in memory, merged and split, and recorded twice.
		var older, newer models.SessionBatch
		c := calls(6)
		older.Add(c[3:]...)
		newer.Add(c[:3]...)
		older.Merge(&newer)
		for range 2 {
			for _, p := range older.Split(1) {
				require.NoError(t, p.Record(db))
			}
		}
		check(6, "merged")
	})
}

// A session has the type of its latest call that names a known one, however the
// calls are batched and in whatever order the batches arrive. Other sessions on
// the same address don't count.
func TestRecordSessions_RepositoryType_Postgres(t *testing.T) {
	type call struct {
		vcs    string
		second int
	}
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 7, 7, sessionT0)
		stored := func(session string) models.WorkUnitRepository {
			t.Helper()
			var got models.WorkUnitRepository
			require.NoError(t, db.First(&got, "work_unit_id = ?", sessionUnit(t, db, 1, 2, session).ID).Error)
			return got
		}
		record := func(session string, c call) *models.LLMChatRecord {
			r := vcsCall(2, session, 7, fmt.Sprint("r", c.second), c.second)
			r.VCS.Type = c.vcs
			return r
		}
		for i, c := range []struct {
			calls [3]call
			want  string
			at    int
		}{
			{[3]call{{"git", 1}, {"git", 2}, {"jj", 3}}, "jj", 3},
			{[3]call{{"git", 1}, {"jj", 2}, {"unknown", 3}}, "jj", 2},
			{[3]call{{"unknown", 1}, {"hg", 2}, {"", 3}}, "hg", 2},
			{[3]call{{"unknown", 1}, {"", 2}, {"unknown", 3}}, "unknown", 3},
			{[3]call{{"jj", 2}, {"git", 2}, {"svn", 1}}, "jj", 2},
			{[3]call{{"", 1}, {"", 2}, {"", 3}}, "", 0},
		} {
			for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
				name := fmt.Sprint(i, order)
				var merged models.SessionBatch
				for _, n := range order {
					require.NoError(t, recordSessions(db, []*models.LLMChatRecord{record(name, c.calls[n])}))
					var one models.SessionBatch
					one.Add(record("merged"+name, c.calls[n]))
					merged.Merge(&one)
				}
				require.NoError(t, merged.Record(db))
				for _, session := range []string{name, "merged" + name} {
					got := stored(session)
					assert.Equal(t, c.want, got.Type, session)
					if c.at == 0 {
						assert.Nil(t, got.TypeSeenAt, session)
					} else if assert.NotNil(t, got.TypeSeenAt, session) {
						assert.True(t, sessionT0.Add(time.Duration(c.at)*time.Second).Equal(*got.TypeSeenAt), "%s: %s", session, got.TypeSeenAt)
					}
				}
			}
		}

		// A replica from before schema 112 knows neither column.
		older := func(session string, second int) {
			t.Helper()
			require.NoError(t, db.Exec(`INSERT INTO work_unit_repositories (work_unit_id, repository_id, first_revision, first_seen_at, last_revision, last_seen_at)
				VALUES (?, 7, 'old', ?, 'old', ?) ON CONFLICT (work_unit_id, repository_id) DO UPDATE SET last_revision = excluded.last_revision, last_seen_at = excluded.last_seen_at`,
				sessionUnit(t, db, 1, 2, session).ID, sessionT0, sessionT0.Add(time.Duration(second)*time.Second)).Error)
		}
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{record("kept", call{"jj", 1})}))
		older("kept", 5)
		got := stored("kept")
		assert.Equal(t, "old", got.LastRevision)
		assert.Equal(t, "jj", got.Type, "an older replica doesn't wipe the type")

		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{vcsCall(2, "filled", 0, "", 0)}))
		older("filled", 5)
		assert.Empty(t, stored("filled").Type)
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{record("filled", call{"jj", 1})}))
		got = stored("filled")
		assert.Equal(t, "jj", got.Type, "a row of an older replica gets one")
		assert.Equal(t, "old", got.LastRevision)
	})
}

// Clients name the repositories, so a batch keeps a bounded number of them.
func TestSessionBatch_RepositoriesAreBounded_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 1, 300, sessionT0)
		storeRepositories(t, db, 1000, 1049, sessionT0)
		var b models.SessionBatch
		for i := range uint(300) {
			b.Add(vcsCall(2, "s", i+1, "r", int(i)))
		}
		require.NoError(t, b.Record(db))
		var n int64
		require.NoError(t, db.Model(&models.WorkUnitRepository{}).Count(&n).Error)
		assert.EqualValues(t, 100, n)

		// The same ones stay each time batches are merged.
		var newer, merged models.SessionBatch
		for i := range uint(100) {
			newer.Add(vcsCall(2, "m", i+1, "r", int(i)))
		}
		for i := range uint(50) {
			merged.Add(vcsCall(2, "m", i+1000, "r", int(i)))
		}
		merged.Merge(&newer)
		require.NoError(t, merged.Record(db))
		var kept []uint
		require.NoError(t, db.Model(&models.WorkUnitRepository{}).
			Where("work_unit_id = (SELECT id FROM work_units WHERE external_key = 'm')").Order("repository_id").Pluck("repository_id", &kept).Error)
		require.Len(t, kept, 100)
		assert.Equal(t, []uint{1, 50, 1000, 1049}, []uint{kept[0], kept[49], kept[50], kept[99]})
	})
}

// No path, diff, message or pull request is stored: a new column here needs a
// decision (TAS-98, DEC4).
func TestVCSColumns_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for table, want := range map[string]string{
			"vcs_repositories":       "created_at id type url",
			"work_unit_repositories": "first_revision first_seen_at last_revision last_seen_at repository_id type type_seen_at work_unit_id",
			"vcs_reports":            "app_id expires_at id received_at repository revision session_id type user_id",
			"llm_chat_records":       "vcs_repository_id vcs_revision",
		} {
			types, err := db.Migrator().ColumnTypes(table)
			require.NoError(t, err)
			var got []string
			for _, c := range types {
				if table != "llm_chat_records" || strings.Contains(c.Name(), "vcs") {
					got = append(got, c.Name())
				}
			}
			slices.Sort(got)
			assert.Equal(t, want, strings.Join(got, " "), table)
		}
	})
}

// What nothing refers to goes once it is old, in batches; whatever is referred to
// stays, however old.
func TestPruneVCSRepositories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		before := now.AddDate(0, 0, -30)
		storeRepositories(t, db, 1, 1200, before.Add(-time.Hour))
		storeRepositories(t, db, 2001, 2002, before.Add(time.Hour))
		require.NoError(t, db.Create(vcsCall(2, "s", 3, "r", 0)).Error)
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{vcsCall(2, "s", 700, "r", 0)}))
		require.NoError(t, db.Create(&models.RepositoryUsageDaily{Day: before, RepositoryID: 1200, Currency: "USD"}).Error)

		deleted, err := models.PruneVCSRepositories(db, before, nil)
		require.NoError(t, err)
		assert.EqualValues(t, 1197, deleted)
		left := func() (ids []uint) {
			require.NoError(t, db.Model(&models.VCSRepository{}).Order("id").Pluck("id", &ids).Error)
			return ids
		}
		assert.Equal(t, []uint{3, 700, 1200, 2001, 2002}, left())

		// The last reference is gone.
		require.NoError(t, db.Exec("DELETE FROM work_unit_repositories").Error)
		deleted, err = models.PruneVCSRepositories(db, before, nil)
		require.NoError(t, err)
		assert.EqualValues(t, 1, deleted)
		assert.Equal(t, []uint{3, 1200, 2001, 2002}, left())

		// A session does not get one that is gone.
		require.NoError(t, recordSessions(db, []*models.LLMChatRecord{vcsCall(2, "late", 700, "r", 0), vcsCall(2, "late", 3, "r", 1)}))
		var of []uint
		require.NoError(t, db.Model(&models.WorkUnitRepository{}).Where("work_unit_id = ?", sessionUnit(t, db, 1, 2, "late").ID).Pluck("repository_id", &of).Error)
		assert.Equal(t, []uint{3}, of)
	})
}

// A repository that a transaction holds is not deleted, and one that is being
// deleted is gone for who comes next.
func TestPruneVCSRepositories_Held_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	now := time.Now().UTC()
	storeRepositories(t, db, 1, 2, now.Add(-time.Hour))
	writer := db.Begin()
	defer writer.Rollback()
	held, err := models.HoldVCSRepositories(writer, []uint{1, 99})
	require.NoError(t, err)
	assert.Equal(t, map[uint]bool{1: true}, held)
	deleted, err := models.PruneVCSRepositories(db, now, nil)
	require.NoError(t, err)
	assert.EqualValues(t, 1, deleted)
	require.NoError(t, writer.Create(vcsCall(2, "s", 1, "r", 0)).Error)
	require.NoError(t, writer.Commit().Error)
	deleted, err = models.PruneVCSRepositories(db, now, nil)
	require.NoError(t, err)
	assert.Zero(t, deleted)

	storeRepositories(t, db, 5, 5, now)
	pruner := db.Begin()
	defer pruner.Rollback()
	require.NoError(t, pruner.Delete(&models.VCSRepository{}, 5).Error)
	got := make(chan map[uint]bool, 1)
	go func() {
		tx := db.Begin()
		defer tx.Rollback()
		held, err := models.HoldVCSRepositories(tx, []uint{5})
		assert.NoError(t, err)
		got <- held
	}()
	select {
	case <-got:
		t.Fatal("it did not wait for the delete")
	case <-time.After(200 * time.Millisecond):
	}
	require.NoError(t, pruner.Commit().Error)
	assert.Empty(t, <-got)

	_, err = models.HoldVCSRepositories(db, []uint{5})
	assert.Error(t, err, "without a transaction nothing is held")
}

// So it is on SQLite, also when the transaction has not written anything before.
func TestPruneVCSRepositories_HeldSQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	now := time.Now().UTC()
	storeRepositories(t, db, 1, 1, now.Add(-time.Hour))
	// A connection whose transactions lock nothing when they begin.
	var file string
	require.NoError(t, db.Raw("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file).Error)
	deferred, err := gorm.Open(sqlite.Open(file+"?_busy_timeout=10000"), &gorm.Config{})
	require.NoError(t, err)
	conn, err := deferred.DB()
	require.NoError(t, err)
	defer conn.Close()
	writer := deferred.Begin()
	defer writer.Rollback()
	held, err := models.HoldVCSRepositories(writer, []uint{1})
	require.NoError(t, err)
	assert.Equal(t, map[uint]bool{1: true}, held)
	pruned := make(chan int64, 1)
	go func() {
		n, err := models.PruneVCSRepositories(db, now, nil)
		assert.NoError(t, err)
		pruned <- n
	}()
	select {
	case <-pruned:
		t.Error("it did not wait for the transaction")
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, writer.Create(vcsCall(2, "s", 1, "r", 0)).Error)
	require.NoError(t, writer.Commit().Error)
	assert.Zero(t, <-pruned)
}

// A call that is stored after the pruner looked keeps its repository.
func TestPruneVCSRepositories_UsedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		storeRepositories(t, db, 1, 2, now.Add(-time.Hour))
		var once sync.Once
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("a_call", func(tx *gorm.DB) {
			if strings.Contains(tx.Statement.SQL.String(), "NOT EXISTS") {
				once.Do(func() { require.NoError(t, db.Create(vcsCall(2, "s", 1, "r", 0)).Error) }) // committed, before the delete starts
			}
		}))
		deleted, err := models.PruneVCSRepositories(db, now, nil)
		require.NoError(t, err)
		assert.EqualValues(t, 1, deleted)
		var left []uint
		require.NoError(t, db.Model(&models.VCSRepository{}).Pluck("id", &left).Error)
		assert.Equal(t, []uint{1}, left)
	})
}

// Each column that can name a repository keeps it (unreferenced): a new one needs
// a line there too.
func TestPruneVCSRepositories_KnowsEveryReference(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	tables, err := db.Migrator().GetTables()
	require.NoError(t, err)
	var got []string
	for _, table := range tables {
		columns, err := db.Migrator().ColumnTypes(table)
		require.NoError(t, err)
		for _, c := range columns {
			if strings.HasSuffix(c.Name(), "repository_id") {
				got = append(got, table+"."+c.Name())
			}
		}
	}
	assert.ElementsMatch(t, []string{"llm_chat_records.vcs_repository_id", "work_unit_repositories.repository_id", "repository_usage_daily.repository_id"}, got)
}

// The caller can end it after any batch.
func TestPruneVCSRepositories_Stops(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
	now := time.Now().UTC()
	storeRepositories(t, db, 1, 1200, now.Add(-time.Hour))
	asked := 0
	deleted, err := models.PruneVCSRepositories(db, now, func() bool { asked++; return asked < 2 })
	require.NoError(t, err)
	assert.EqualValues(t, 1000, deleted)
	assert.Equal(t, 2, asked)
}

// The deletion finds a repository's calls by their index, on a table with many
// calls, whether it looks or deletes.
func TestPruneVCSRepositories_QueryPlans_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		vcsIndex := models.ConcurrentIndexes[slices.IndexFunc(models.ConcurrentIndexes, func(i models.ConcurrentIndex) bool { return i.Name == models.ChatRecordVCSIndex })]
		require.NoError(t, models.EnsureConcurrentIndex(t.Context(), db, vcsIndex))
		now := time.Now().UTC()
		const repositories, named = 600, 30 // by every tenth call
		storeRepositories(t, db, 1, repositories, now.Add(-time.Hour))
		require.NoError(t, db.Exec(`INSERT INTO llm_chat_records (name, app_id, time_stamp, vcs_repository_id)
			WITH RECURSIVE n(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM n WHERE n < 60000)
			SELECT 'm', 1, ?, CASE WHEN n % 10 = 0 THEN 1 + n / 10 % ? END FROM n`, now, named).Error)
		require.NoError(t, db.Exec("ANALYZE").Error)

		plans := map[string]string{}
		record := func(tx *gorm.DB) {
			sql := tx.Statement.SQL.String()
			if tx.Statement.Table != "vcs_repositories" || !strings.Contains(sql, "NOT EXISTS") {
				return
			}
			explain := "EXPLAIN "
			if tx.Dialector.Name() != "postgres" {
				explain = "EXPLAIN QUERY PLAN "
			}
			rows, err := tx.Statement.ConnPool.QueryContext(t.Context(), explain+sql, tx.Statement.Vars...)
			require.NoError(t, err)
			defer rows.Close()
			columns, err := rows.Columns()
			require.NoError(t, err)
			var lines []string
			for rows.Next() {
				line := ""
				into := make([]any, len(columns)) // the plan is in the last one
				for i := range into {
					into[i] = new(any)
				}
				into[len(into)-1] = &line
				require.NoError(t, rows.Scan(into...))
				lines = append(lines, line)
			}
			plans[sql] = strings.Join(lines, "\n")
		}
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("plan", record))
		require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("plan", record))
		deleted, err := models.PruneVCSRepositories(db, now, nil)
		require.NoError(t, err)
		assert.EqualValues(t, repositories-named, deleted)
		require.GreaterOrEqual(t, len(plans), 2)
		for sql, plan := range plans {
			t.Log(sql + "\n" + plan)
			assert.Contains(t, plan, models.ChatRecordVCSIndex)
		}
	})
}
