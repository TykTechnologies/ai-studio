package pgtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/testutil/schemasnapshot"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The helper itself: both engines open migrated, and concurrent inserts
// against a unique key leave one winner on Postgres.
func TestForEachEngineAndConcurrently_Postgres(t *testing.T) {
	ForEachEngine(t, func(t *testing.T, e Engine, db *gorm.DB) {
		require.NoError(t, db.Exec("CREATE TABLE pgtest_probe (k varchar(32) PRIMARY KEY)").Error)
		errs := Concurrently(10, func(i int) error {
			return db.Exec("INSERT INTO pgtest_probe (k) VALUES (?)", "same").Error
		})
		var ok int
		for _, err := range errs {
			if err == nil {
				ok++
			}
		}
		assert.Equal(t, 1, ok, fmt.Sprintf("%s: exactly one insert wins", e))
		assert.EqualValues(t, 0, ClusterEvents(t, db, "system.%"))
	})
}

// WarmPool leaves n connections open and idle, so a Concurrently that
// follows really runs its calls side by side; FreshConnections drops them.
func TestWarmPoolAndFreshConnections_Postgres(t *testing.T) {
	// The pool holds the concurrent calls plus spare connections for the
	// test's own queries while they wait.
	const (
		calls    = 10
		poolSize = calls + 2
	)
	db := OpenPostgres(t, poolSize)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	WarmPool(t, db, calls)
	assert.GreaterOrEqual(t, sqlDB.Stats().Idle, calls)

	// All the calls are inside the database at once: each waits until
	// every one of them has started.
	require.NoError(t, db.Exec("CREATE TABLE pgtest_arrivals (n int)").Error)
	FreshConnections(t, db)
	assert.Equal(t, 0, sqlDB.Stats().Idle)
	WarmPool(t, db, calls)
	errs := Concurrently(calls, func(i int) error {
		return Within(t, 30*time.Second, "arrival", func() error {
			if err := db.Exec("INSERT INTO pgtest_arrivals VALUES (?)", i).Error; err != nil {
				return err
			}
			for {
				var c int64
				if err := db.Table("pgtest_arrivals").Count(&c).Error; err != nil || c == calls {
					return err
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	})
	for _, err := range errs {
		assert.NoError(t, err)
	}
}

// A test that asks for more connections than its pool has, or that holds one
// WarmPool needs, is told the pool's limit instead of waiting forever.
func TestWarmPoolNamesTheLimit(t *testing.T) {
	db := OpenSQLite(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(2)
	require.NoError(t, warmPool(t.Context(), sqlDB, 2))
	assert.ErrorContains(t, warmPool(t.Context(), sqlDB, 3), "cannot warm 3 connections: the pool's limit is 2")

	held, err := sqlDB.Conn(t.Context())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err = warmPool(ctx, sqlDB, 2)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "connection 2 of 2 (the pool's limit is 2, 2 in use)")
	require.NoError(t, held.Close())
	assert.Zero(t, sqlDB.Stats().InUse, "a failed warm-up gives its connections back")
}

// When a test ends, the server has none of its connections left: not those of
// OpenPostgres, and not those of a pool that has CloseAtEnd.
func TestNoConnectionOutlivesItsTest_Postgres(t *testing.T) {
	admin := OpenPostgres(t, 2)
	u, err := url.Parse(DSN(t))
	require.NoError(t, err)
	name := fmt.Sprintf("pgtest_close_%d", time.Now().UnixNano())
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	t.Setenv("DATABASE_URL", u.String())
	open := func() (n int, err error) {
		err = admin.Raw("SELECT COUNT(*) FROM pg_stat_activity WHERE application_name = ?", name).Scan(&n).Error
		return n, err
	}

	t.Run("test", func(t *testing.T) {
		OpenPostgres(t, 4)
		db, err := gorm.Open(postgres.Open(DSN(t)), quietConfig())
		require.NoError(t, err)
		CloseAtEnd(t, db)
		WarmPool(t, db, 3)
		n, err := open()
		require.NoError(t, err)
		require.GreaterOrEqual(t, n, 4+1)
	})
	// Postgres ends a session shortly after its client has closed it.
	require.Eventually(t, func() bool {
		n, err := open()
		return err == nil && n == 0
	}, 30*time.Second, 10*time.Millisecond, "connections are left open")
}

// contents lists every row of db and where its sequences are, without what
// differs from one migration to the next: times and random bytes.
func contents(t *testing.T, db *gorm.DB) (out []string) {
	t.Helper()
	var tables []string
	require.NoError(t, db.Raw("SELECT tablename FROM pg_tables WHERE schemaname = current_schema()").Scan(&tables).Error)
	require.NotEmpty(t, tables)
	for _, table := range tables {
		var rows []string
		require.NoError(t, db.Raw(`SELECT to_jsonb(r)::text FROM "`+table+`" r`).Scan(&rows).Error)
		for _, row := range rows {
			var fields map[string]any
			require.NoError(t, json.Unmarshal([]byte(row), &fields))
			for name, v := range fields {
				if s, ok := v.(string); ok && (strings.HasSuffix(name, "_at") || strings.HasPrefix(s, `\x`)) {
					fields[name] = "set"
				}
			}
			masked, err := json.Marshal(fields)
			require.NoError(t, err)
			out = append(out, table+" "+string(masked))
		}
	}
	var sequences []string
	require.NoError(t, db.Raw(`SELECT sequencename || ' at ' || COALESCE(last_value::text, 'its start')
		FROM pg_sequences WHERE schemaname = current_schema()`).Scan(&sequences).Error)
	out = append(out, sequences...)
	sort.Strings(out)
	return out
}

// OpenPostgres gives what models.InitModels makes of an empty database: the
// same schema, seeded rows and sequences.
func TestCopyMatchesAFreshMigration_Postgres(t *testing.T) {
	fresh := OpenEmptyPostgres(t, 4)
	assert.Empty(t, tablesOf(t, fresh), "OpenEmptyPostgres is empty")
	require.NoError(t, models.InitModels(fresh))
	copied := OpenPostgres(t, 4)

	want, err := schemasnapshot.Dump(fresh)
	require.NoError(t, err)
	got, err := schemasnapshot.Dump(copied)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	rows := contents(t, fresh)
	assert.Contains(t, strings.Join(rows, "\n"), "workspaces {", "the seeded rows are compared")
	assert.Equal(t, rows, contents(t, copied))
}

func tablesOf(t *testing.T, db *gorm.DB) (tables []string) {
	t.Helper()
	require.NoError(t, db.Raw("SELECT tablename FROM pg_tables WHERE schemaname = current_schema()").Scan(&tables).Error)
	return tables
}

// The tables are not in public, so that a query that names public instead of
// the current schema fails.
func TestTablesAreNotInPublic_Postgres(t *testing.T) {
	for name, db := range map[string]*gorm.DB{"a copy": OpenPostgres(t, 2), "an empty database": OpenEmptyPostgres(t, 2)} {
		require.NoError(t, db.Exec("CREATE TABLE made_by_a_test (n int)").Error)
		var schema string
		require.NoError(t, db.Raw("SELECT current_schema()").Scan(&schema).Error)
		assert.NotEqual(t, "public", schema, name)
		assert.Contains(t, tablesOf(t, db), "made_by_a_test", name)
		var public, tables int
		require.NoError(t, db.Raw("SELECT count(*) FROM pg_namespace WHERE nspname = 'public'").Scan(&public).Error)
		assert.Equal(t, 1, public, "%s has the schema public", name)
		require.NoError(t, db.Raw("SELECT count(*) FROM pg_class WHERE relnamespace = 'public'::regnamespace").Scan(&tables).Error)
		assert.Zero(t, tables, "public of %s", name)
	}
}

// What one test writes is in no other copy, and URL leads to the test's own.
func TestCopiesAreIsolated_Postgres(t *testing.T) {
	a, b := OpenPostgres(t, 2), OpenPostgres(t, 2)
	require.NoError(t, a.Create(&models.Group{Name: "only in a"}).Error)
	require.NoError(t, a.Exec("CREATE TABLE only_in_a (n int)").Error)
	c := OpenPostgres(t, 2)
	again, err := gorm.Open(postgres.Open(URL(t, a)), quietConfig())
	require.NoError(t, err)
	CloseAtEnd(t, again)
	for name, tc := range map[string]struct {
		db   *gorm.DB
		want int64
	}{"a": {a, 1}, "b": {b, 0}, "a later copy": {c, 0}, "URL of a": {again, 1}} {
		var n int64
		require.NoError(t, tc.db.Model(&models.Group{}).Where("name = ?", "only in a").Count(&n).Error)
		assert.Equal(t, tc.want, n, name)
		assert.Equal(t, tc.want == 1, tc.db.Migrator().HasTable("only_in_a"), name)
	}
}

// The order of an LLM's filters is in a join model that is registered on the
// handle, so a copy of the database does not bring it.
func TestFilterOrderOnACopy_Postgres(t *testing.T) {
	db := OpenPostgres(t, 2)
	a, b := &models.Filter{Name: "A"}, &models.Filter{Name: "B"}
	require.NoError(t, db.Create(a).Error)
	require.NoError(t, db.Create(b).Error)
	llm := &models.LLM{Name: "ordered", Vendor: models.OPENAI, Active: true, Filters: []*models.Filter{b, a}}
	require.NoError(t, llm.Create(db))
	var got models.LLM
	require.NoError(t, got.Get(db, llm.ID))
	require.Len(t, got.Filters, 2)
	assert.Equal(t, []string{"B", "A"}, []string{got.Filters[0].Name, got.Filters[1].Name})
	// Written through the join model: a plain join table has no such column.
	stmt := &gorm.Statement{DB: db}
	require.NoError(t, stmt.Parse(&models.LLM{}))
	join := stmt.Schema.Relationships.Relations["Filters"].JoinTable
	assert.NotNil(t, join.LookUpField("OrderIndex"), "the join model is registered")
}

// outcome is a testing.TB that records how a helper ended the test.
type outcome struct {
	testing.TB
	skipped, failed string
}

func (o *outcome) Skipf(format string, args ...any) {
	o.skipped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (o *outcome) Fatalf(format string, args ...any) {
	o.failed = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// Without a server a test skips, and fails with PGTEST_REQUIRED=1.
func TestWithoutAServer(t *testing.T) {
	for name, open := range map[string]func(testing.TB, int) *gorm.DB{"migrated": OpenPostgres, "empty": OpenEmptyPostgres} {
		for dsn, reason := range map[string]string{
			"": "DATABASE_URL not set",
			"postgres://u:p@127.0.0.1:1/x?sslmode=disable": "Failed to connect to PostgreSQL",
		} {
			for _, required := range []string{"", "1"} {
				t.Run(name+" "+reason+" required="+required, func(t *testing.T) {
					t.Setenv("DATABASE_URL", dsn)
					t.Setenv("PGTEST_REQUIRED", required)
					o := &outcome{TB: t}
					done := make(chan struct{})
					go func() {
						defer close(done)
						open(o, 2)
					}()
					<-done
					if required == "1" {
						assert.Contains(t, o.failed, "PGTEST_REQUIRED=1: "+reason)
						assert.Empty(t, o.skipped)
					} else {
						assert.Contains(t, o.skipped, reason)
						assert.Empty(t, o.failed)
					}
				})
			}
		}
	}
}
