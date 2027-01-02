package analytics

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const shopURL = "https://github.com/acme/shop"

// Studio's own gateway stores the repository of a call from a client that is no
// known agent, and splits a session by repository.
func TestRecordExchange_Repositories(t *testing.T) {
	db := edgeBatchSQLite(t)
	require.NoError(t, Migrate(db))
	SetHandler(edgeBatchHandler(t, db))
	t.Cleanup(ResetHandler)

	record := func(ref vcsref.Reference, proxied bool) {
		id := &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 1, UserID: 2, SessionID: "s"}}
		ctx := vcsref.With(authidentity.With(context.Background(), id), ref)
		rec := &models.LLMChatRecord{AppID: 1, Name: "m", Cost: 10000, Currency: "USD", TimeStamp: time.Now()}
		if proxied {
			RecordExchange(ctx, &models.ProxyLog{AppID: 1, TimeStamp: rec.TimeStamp}, rec)
		} else {
			RecordChatRecord(ctx, rec)
		}
	}
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "a (b)"}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL + "2", Revision: "c"}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "d"}, true)
	record(vcsref.Reference{}, true)
	record(vcsref.Reference{Type: "git", Repository: shopURL, Revision: "judge"}, false) // a guardrail judge's call

	var recs []models.LLMChatRecord
	var of []models.WorkUnitRepository
	require.Eventually(t, func() bool {
		return db.Order("id").Find(&recs).Error == nil && len(recs) == 5 &&
			db.Order("repository_id").Find(&of).Error == nil && len(of) == 2 && of[0].LastRevision == "d"
	}, 5*time.Second, 20*time.Millisecond)
	require.NotNil(t, recs[0].VCSRepositoryID)
	require.NotNil(t, recs[1].VCSRepositoryID)
	assert.Equal(t, "a (b)", recs[0].VCSRevision)
	assert.NotEqual(t, *recs[0].VCSRepositoryID, *recs[1].VCSRepositoryID)
	assert.Equal(t, recs[0].VCSRepositoryID, recs[2].VCSRepositoryID)
	for _, r := range recs[3:] {
		assert.Nil(t, r.VCSRepositoryID)
		assert.Empty(t, r.VCSRevision)
	}
	assert.Equal(t, "a (b)", of[0].FirstRevision)
	assert.Equal(t, "c", of[1].FirstRevision)
}

// Repositories that cannot be written cost only the reference, never spend.
func TestRepositories_FailureKeepsTheRecord(t *testing.T) {
	db := edgeBatchSQLite(t)
	h := edgeBatchHandler(t, db) // without the repositories' table
	b := testEdgeBatch("k")
	b.ChatRecords[0].VCS = vcsref.Reference{Type: "git", Repository: shopURL, Revision: "a"}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	assert.True(t, stored)
	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	assert.Nil(t, rec.VCSRepositoryID)
	assert.Empty(t, rec.VCSRevision)
	assert.Equal(t, 1500.0, rec.Cost)

	// Once the table is there, the next call has its repository.
	require.NoError(t, db.AutoMigrate(&models.VCSRepository{}))
	next := &models.LLMChatRecord{VCS: b.ChatRecords[0].VCS}
	h.repositories.stamp(next, nil)
	assert.NotNil(t, next.VCSRepositoryID)
	assert.Equal(t, "a", next.VCSRevision)
}

func vcsRecord(repository string) *models.LLMChatRecord {
	return &models.LLMChatRecord{AppID: 1, Name: "m", TimeStamp: time.Now(), VCS: vcsref.Reference{Type: "git", Repository: repository, Revision: "a"}}
}

// danglingRecords counts the records whose repository is not stored.
func danglingRecords(t *testing.T, db *gorm.DB) (n int64) {
	t.Helper()
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("vcs_repository_id NOT IN (SELECT id FROM vcs_repositories)").Count(&n).Error)
	return n
}

// A repository that was deleted while this process still knew its id is created
// again, for a call of Studio's own gateway and for one of an edge.
func TestRepositories_DeletedMeanwhile_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		gone := func() {
			t.Helper()
			h.repositories.stamp(vcsRecord(shopURL), vcsRecord(shopURL+"2"))
			require.NoError(t, db.Exec("DELETE FROM vcs_repositories WHERE url = ?", shopURL).Error)
		}
		check := func(name string, want int) {
			t.Helper()
			var recs []models.LLMChatRecord
			require.Eventually(t, func() bool { return db.Order("id").Find(&recs).Error == nil && len(recs) == want }, 10*time.Second, 10*time.Millisecond, name)
			for _, r := range recs {
				assert.Equal(t, r.VCSRepositoryID != nil, r.VCSRevision == "a", name)
			}
			assert.Zero(t, danglingRecords(t, db), name)
			require.NotNil(t, recs[want-1].VCSRepositoryID, name)
			require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
		}
		gone()
		h.RecordChatRecord(context.Background(), vcsRecord(shopURL))
		check("one", 1)
		gone()
		h.RecordChatRecordsBatch(context.Background(), []*models.LLMChatRecord{{AppID: 1, Name: "m", TimeStamp: time.Now()}, vcsRecord(shopURL + "2"), vcsRecord(shopURL)})
		check("batch", 3)
		gone()
		b := testEdgeBatch("k")
		b.ChatRecords = append(b.ChatRecords, vcsRecord(shopURL))
		stored, err := h.RecordEdgeBatch(context.Background(), b)
		require.NoError(t, err)
		assert.True(t, stored)
		check("edge", 2)
	})
}

// If it is gone each time, its record is stored without one, and others keep
// theirs.
func TestRepositories_AlwaysGone(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := edgeBatchHandler(t, db)
	require.NoError(t, db.Callback().Create().After("gorm:create").Register("delete_repositories", func(tx *gorm.DB) {
		if tx.Statement.Table == "llm_chat_records" {
			require.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("DELETE FROM vcs_repositories WHERE url = ?", shopURL).Error)
		}
	}))
	b := testEdgeBatch("k")
	b.ChatRecords = append(b.ChatRecords, vcsRecord(shopURL), vcsRecord(shopURL+"2"))
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	assert.True(t, stored)
	var recs []models.LLMChatRecord
	require.NoError(t, db.Order("id").Find(&recs).Error)
	require.Len(t, recs, 3)
	assert.NotNil(t, recs[2].VCSRepositoryID)
	assert.Equal(t, "a", recs[2].VCSRevision)
	assert.Nil(t, recs[1].VCSRepositoryID)
	assert.Empty(t, recs[1].VCSRevision)
	assert.EqualValues(t, 1500, recs[0].Cost)
}

// So it is if they cannot be held: the calls are stored without.
func TestRepositories_HoldFails_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		h.repositories.stamp(vcsRecord(shopURL)) // from here on its id is known
		require.NoError(t, db.Migrator().DropTable(&models.VCSRepository{}))

		h.RecordChatRecord(context.Background(), vcsRecord(shopURL))
		var recs []models.LLMChatRecord
		require.Eventually(t, func() bool { return db.Find(&recs).Error == nil && len(recs) == 1 }, 10*time.Second, 10*time.Millisecond)
		b := testEdgeBatch("k")
		b.ChatRecords = append(b.ChatRecords, vcsRecord(shopURL))
		stored, err := h.RecordEdgeBatch(context.Background(), b)
		require.NoError(t, err)
		assert.True(t, stored)
		require.NoError(t, db.Find(&recs).Error)
		require.Len(t, recs, 3)
		for _, r := range recs {
			assert.Nil(t, r.VCSRepositoryID)
			assert.Empty(t, r.VCSRevision)
		}
	})
}

// A lock that another connection does not give up costs the repository too, not
// the spend.
func TestRepositories_HoldTimesOut_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	h := edgeBatchHandler(t, db)
	h.repositories.stamp(vcsRecord(shopURL)) // from here on its id is known
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("lock_timeout", func(tx *gorm.DB) {
		if tx.Statement.Table == "vcs_repositories" {
			_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("SET LOCAL lock_timeout = '100ms'").Error)
		}
	}))
	other := db.Begin()
	defer other.Rollback()
	require.NoError(t, other.Exec("SELECT id FROM vcs_repositories FOR UPDATE").Error)

	spend := func() *models.LLMChatRecord {
		r := vcsRecord(shopURL)
		r.Cost = 1500
		return r
	}
	h.RecordChatRecord(context.Background(), spend())
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool { return db.Find(&recs).Error == nil && len(recs) == 1 }, 10*time.Second, 10*time.Millisecond)
	stored, err := h.RecordEdgeBatch(context.Background(), &EdgeBatch{Key: "k", EdgeID: "e", ChatRecords: []*models.LLMChatRecord{spend()}})
	require.NoError(t, err)
	assert.True(t, stored)
	require.NoError(t, db.Find(&recs).Error)
	require.Len(t, recs, 2)
	for _, r := range recs {
		assert.EqualValues(t, 1500, r.Cost)
		assert.Nil(t, r.VCSRepositoryID)
		assert.Empty(t, r.VCSRevision)
	}
}

// An attempt that is rolled back after the insert has assigned ids. Another record
// can have them by the next attempt, which stores all records all the same.
func TestRepositories_RetryAfterInsert_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		h.repositories.stamp(vcsRecord(shopURL)) // from here on its id is known
		var mu sync.Mutex
		var first []uint // the ids of the first attempt
		attempts, taken := 0, 0
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("take_ids", func(tx *gorm.DB) {
			mu.Lock()
			defer mu.Unlock()
			if tx.Statement.Table != "llm_chat_records" || attempts != 1 {
				return
			}
			for _, id := range first {
				_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("INSERT INTO llm_chat_records (id, name) VALUES (?, 'other')", id).Error)
				taken++
			}
		}))
		require.NoError(t, db.Callback().Create().After("gorm:create").Register("fail_first", func(tx *gorm.DB) {
			mu.Lock()
			defer mu.Unlock()
			recs, ok := tx.Statement.Dest.([]*models.LLMChatRecord)
			if !ok {
				return
			}
			if attempts++; attempts == 1 {
				for _, r := range recs {
					first = append(first, r.ID)
				}
				// a fault of the database, not of the rows
				_ = tx.AddError(fmt.Errorf("database is locked: %w", driver.ErrBadConn))
			}
		}))
		two := func() []*models.LLMChatRecord {
			return []*models.LLMChatRecord{vcsRecord(shopURL), vcsRecord(shopURL)}
		}
		check := func(want int) {
			t.Helper()
			var recs []models.LLMChatRecord
			require.Eventually(t, func() bool { return db.Where("name = 'm'").Find(&recs).Error == nil && len(recs) == want }, 10*time.Second, 10*time.Millisecond)
			for _, r := range recs {
				assert.NotNil(t, r.VCSRepositoryID)
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, 2, attempts)
			assert.Equal(t, 2, taken)
			first, attempts, taken = nil, 0, 0
		}
		h.RecordChatRecordsBatch(context.Background(), two())
		check(2)
		stored, err := h.RecordEdgeBatch(context.Background(), &EdgeBatch{Key: "k", EdgeID: "e", ChatRecords: two()})
		require.NoError(t, err)
		assert.True(t, stored)
		check(4)
	})
}

// A batch that fails half way is stored once by the next attempt, also with a
// host's database that has no transactions by default.
func TestStoreChatRecords_StoredOnce(t *testing.T) {
	db := pgtest.OpenSQLite(t).Session(&gorm.Session{SkipDefaultTransaction: true})
	h := edgeBatchHandler(t, db)
	var inserts atomic.Int32
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("fail_second", func(tx *gorm.DB) {
		if tx.Statement.Table == "llm_chat_records" && inserts.Add(1) == 2 {
			_ = tx.AddError(errors.New("database is locked"))
		}
	}))
	records := make([]*models.LLMChatRecord, 150)
	for i := range records {
		records[i] = &models.LLMChatRecord{AppID: 1, Name: "m", Cost: 1, TimeStamp: time.Now()}
	}
	require.NoError(t, h.createRecordWithRetry(func() error { return h.storeChatRecords(records) }))
	assert.EqualValues(t, 4, inserts.Load())
	var stored int64
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&stored).Error)
	assert.EqualValues(t, 150, stored)
}

// A record that the database refuses says nothing about its repository.
func TestRepositories_StoreKeepsOthers(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	h := edgeBatchHandler(t, db)
	refused, gone := vcsRecord(shopURL), vcsRecord(shopURL+"2")
	h.repositories.stamp(refused, gone)
	require.NoError(t, db.Exec("DELETE FROM vcs_repositories WHERE id = ?", *gone.VCSRepositoryID).Error)
	id, rounds := *refused.VCSRepositoryID, 0
	require.NoError(t, h.repositories.store([]*models.LLMChatRecord{refused, gone}, func() error {
		rounds++
		return db.Transaction(func(tx *gorm.DB) error {
			return h.repositories.hold(tx, repositoryIDs([]*models.LLMChatRecord{gone})) // refused was not stored
		})
	}))
	assert.Equal(t, 2, rounds)
	assert.Equal(t, id, *refused.VCSRepositoryID)
	require.NotNil(t, gone.VCSRepositoryID)
	cached, ok := h.repositories.ids.Get(shopURL)
	assert.True(t, ok)
	assert.Equal(t, id, cached)
}

// Replicas store calls, and one deletes repositories all the time: no call names
// one that is not there.
func TestRepositories_PrunedWhileStored_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	const replicas, batches = 3, 40
	stop := make(chan struct{})
	var pruning, storing sync.WaitGroup
	var deleted int64
	pruning.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			n, err := models.PruneVCSRepositories(db, time.Now().Add(time.Hour), nil)
			if !assert.NoError(t, err) {
				return
			}
			deleted += n
		}
	})
	for r := range replicas {
		h := edgeBatchHandler(t, db)
		storing.Go(func() {
			for i := range batches {
				b := testEdgeBatch(fmt.Sprint(r, "-", i))
				b.ChatRecords = nil
				for n := range 5 {
					b.ChatRecords = append(b.ChatRecords, vcsRecord(fmt.Sprint(shopURL, (n+i)%7)))
				}
				_, err := h.RecordEdgeBatch(context.Background(), b)
				assert.NoError(t, err)
				if i%4 == 3 { // the retention of chat records
					assert.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
					assert.NoError(t, db.Exec("DELETE FROM work_unit_repositories").Error)
				}
			}
		})
	}
	storing.Wait()
	close(stop)
	pruning.Wait()
	assert.NotZero(t, deleted)
	assert.Zero(t, danglingRecords(t, db))
	h := edgeBatchHandler(t, db)
	b := testEdgeBatch("last")
	b.ChatRecords = []*models.LLMChatRecord{vcsRecord(shopURL + "1")}
	_, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	assert.Zero(t, danglingRecords(t, db))
}

// A call that does not say on what it works has the working copy that was
// reported for its session, also before the session was known.
func TestRepositories_FromReports_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := edgeBatchHandler(t, db)
		user := uint(2)
		call := func(session, repository string) *models.LLMChatRecord {
			rec := &models.LLMChatRecord{AppID: 1, Name: "m", TimeStamp: time.Now()}
			if repository != "" {
				rec = vcsRecord(repository)
			}
			rec.SessionID, rec.IdentityUserID = session, &user
			return rec
		}
		require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: 1, UserID: user, SessionID: "s", Type: "hg", Repository: shopURL, Revision: "reported"}, time.Now()))
		records := func() []*models.LLMChatRecord {
			judge, other, nobody := call("s", ""), call("other", ""), call("s", "")
			judge.InteractionType, nobody.IdentityUserID = models.GuardrailJudgeInteraction, nil
			return []*models.LLMChatRecord{call("s", ""), call("s", shopURL+"2"), judge, other, nobody}
		}

		var recs []models.LLMChatRecord
		check := func(name string) {
			t.Helper()
			require.Eventually(t, func() bool { return db.Order("id").Find(&recs).Error == nil && len(recs) == 5 }, 10*time.Second, 10*time.Millisecond, name)
			url := func(r models.LLMChatRecord) (out string) {
				if r.VCSRepositoryID != nil {
					require.NoError(t, db.Model(&models.VCSRepository{}).Where("id = ?", *r.VCSRepositoryID).Pluck("url", &out).Error)
				}
				return out + " " + r.VCSRevision
			}
			var got []string
			for _, r := range recs {
				got = append(got, url(r))
			}
			assert.Equal(t, []string{shopURL + " reported", shopURL + "2 a", " ", " ", " "}, got, name)
			require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
		}
		for _, r := range records() {
			h.RecordChatRecord(context.Background(), r)
		}
		check("one by one")
		h.RecordChatRecordsBatch(context.Background(), records())
		check("batch")
		b := testEdgeBatch("k")
		b.ChatRecords = records()
		_, err := h.RecordEdgeBatch(context.Background(), b)
		require.NoError(t, err)
		check("edge")
		require.Eventually(t, func() bool {
			var of []models.WorkUnitRepository
			return db.Find(&of).Error == nil && len(of) == 2
		}, 10*time.Second, 20*time.Millisecond, "the session has both")

		// Without any report, only one look for one, and not for each call.
		require.NoError(t, db.Exec("DELETE FROM vcs_reports").Error)
		idle, queries := newRepositories(db), 0
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("count_reports", func(tx *gorm.DB) {
			if tx.Statement.Table == "vcs_reports" {
				queries++
			}
		}))
		for range 3 {
			idle.stamp(call("s", ""))
		}
		assert.Equal(t, 1, queries)
		require.NoError(t, db.Callback().Query().Remove("count_reports"))

		// look asks at that time, and is held once its query has the answer.
		held := make(chan chan struct{})
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("slow_reports", func(tx *gorm.DB) {
			if tx.Statement.Table == "vcs_reports" {
				release := make(chan struct{})
				held <- release
				<-release
			}
		}))
		look := func(r *repositories, at time.Time) (finish func() bool) {
			t.Helper()
			done := make(chan bool, 1)
			go func() {
				has, err := r.hasReports(at)
				assert.NoError(t, err)
				done <- has
			}()
			select {
			case release := <-held:
				return func() bool { close(release); return <-done }
			case <-done:
				require.Fail(t, "the database was not asked")
				return nil
			}
		}
		last := func(r *repositories, at time.Time) bool {
			t.Helper()
			has, err := r.hasReports(at)
			require.NoError(t, err)
			return has
		}
		start := time.Now()

		// Nobody waits for the one who looks: that one can take long.
		first := newRepositories(db)
		finish := look(first, start)
		assert.True(t, last(first, start), "until the first answer there can be some")
		assert.False(t, finish())
		assert.False(t, last(first, start))

		// A "none" that comes after a newer answer does not replace it.
		late := newRepositories(db)
		finish = look(late, start)
		require.NoError(t, db.Create(&models.VCSReport{AppID: 1, UserID: user, SessionID: "s", Type: "hg", Repository: shopURL,
			ReceivedAt: start, ExpiresAt: start.Add(models.VCSReportLife)}).Error)
		assert.True(t, look(late, start.Add(6*time.Second))())
		assert.False(t, finish(), "it looked before the report")
		assert.True(t, last(late, start.Add(7*time.Second)))

		// A late "some" counts, also while the next one is looking.
		finish = look(first, start.Add(6*time.Second))
		next := look(first, start.Add(12*time.Second))
		assert.False(t, last(first, start.Add(12*time.Second)))
		assert.True(t, finish())
		assert.True(t, last(first, start.Add(13*time.Second)))
		assert.True(t, next())
		require.NoError(t, db.Callback().Query().Remove("slow_reports"))

		// Reports that cannot be read cost only the reference.
		require.NoError(t, db.Migrator().DropTable(&models.VCSReport{}))
		h.RecordChatRecord(context.Background(), call("s", ""))
		require.Eventually(t, func() bool { return db.Find(&recs).Error == nil && len(recs) == 1 }, 10*time.Second, 10*time.Millisecond)
		assert.Nil(t, recs[0].VCSRepositoryID)
	})
}

// Sessions on one address have the type they name themselves or that was reported
// for them, not that of the first session, and the address has the cost of all.
func TestRepositories_TypePerSession_Postgres(t *testing.T) {
	user := uint(2)
	for name, sessions := range map[string][]string{"git first": {"git", "jj"}, "jj first": {"jj", "git"}, "without a type first": {"unknown", "hg"}} {
		for _, reported := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, reported %v", name, reported), func(t *testing.T) {
				pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
					h, now := edgeBatchHandler(t, db), time.Now().UTC()
					for i, vcs := range sessions {
						ref, _ := vcsref.Clean(vcs, shopURL, "r")
						rec := &models.LLMChatRecord{AppID: 1, Name: "m", TimeStamp: now, Cost: 10000 * float64(i+1), Currency: "USD"}
						rec.SessionID, rec.IdentityUserID = vcs, &user
						if reported {
							require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: 1, UserID: user, SessionID: vcs, Type: ref.Type, Repository: ref.Repository, Revision: ref.Revision}, now))
						} else {
							rec.VCS = ref
						}
						h.RecordChatRecordsBatch(context.Background(), []*models.LLMChatRecord{rec})
					}
					got := map[string]string{}
					require.Eventually(t, func() bool {
						var rows []struct{ Session, Type string }
						if db.Raw(`SELECT w.external_key AS session, r.type FROM work_unit_repositories r JOIN work_units w ON w.id = r.work_unit_id`).Scan(&rows).Error != nil {
							return false
						}
						for _, r := range rows {
							got[r.Session] = r.Type
						}
						return len(got) == len(sessions)
					}, 10*time.Second, 20*time.Millisecond)
					for _, vcs := range sessions {
						assert.Equal(t, vcs, got[vcs])
					}

					day := now.Truncate(24 * time.Hour)
					usage, err := models.RepositoryUsages(db, day, day.AddDate(0, 0, 2), 10)
					require.NoError(t, err)
					require.Len(t, usage, 1, "one row for the address")
					assert.Equal(t, shopURL, usage[0].URL)
					assert.EqualValues(t, 2, usage[0].Requests)
					assert.InDelta(t, 30000, usage[0].Cost, 0.001)
				})
			})
		}
	}
}
