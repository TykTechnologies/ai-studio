package retention

import (
	"context"
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// inTransaction calls seen with each statement in a transaction, also a prepared one.
type inTransaction struct {
	*sql.DB
	seen func(statement string)
}

func (c inTransaction) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := c.DB.BeginTx(ctx, opts)
	return &seenTx{tx, c.seen}, err
}

type seenTx struct {
	*sql.Tx
	seen func(string)
}

func (tx *seenTx) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	tx.seen(query)
	return tx.Tx.PrepareContext(ctx, query)
}

func (tx *seenTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	tx.seen(query)
	return tx.Tx.ExecContext(ctx, query, args...)
}

func (tx *seenTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	tx.seen(query)
	return tx.Tx.QueryContext(ctx, query, args...)
}

func (tx *seenTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	tx.seen(query)
	return tx.Tx.QueryRowContext(ctx, query, args...)
}

// While the purge keeps other writers of SQLite waiting, it goes to the rows by their
// ids, whatever statistics the database has: those from when a table was small make
// SQLite read all of a large one. Late records are only looked at without statistics.
func TestDelete_PlansByID(t *testing.T) {
	for name, stat := range map[string]string{"no statistics": "", "fresh": "fresh", "20 rows": "20 20", "1 row": "1 1"} {
		t.Run(name, func(t *testing.T) {
			db := onFile(t)
			s := sealService(db)
			batches := batchesOf(t, db, s)
			for _, b := range batches {
				b.store(30)
			}
			old(t, db, ago(50), 20) // late
			old(t, db, ago(20), 20)
			if stat != "" {
				require.NoError(t, db.Exec("ANALYZE").Error)
				if stat != "fresh" {
					require.NoError(t, db.Exec("UPDATE sqlite_stat1 SET stat = ?", stat).Error)
				}
			}
			// They are read when a connection opens.
			var path string
			require.NoError(t, db.Raw("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path).Error)
			pool, err := sql.Open("sqlite3", filepath.Clean(path)+"?_busy_timeout=0&_txlock=immediate")
			require.NoError(t, err)
			defer pool.Close()
			seen := map[string]bool{}
			s.db, err = gorm.Open(sqlite.Dialector{Conn: inTransaction{pool, func(statement string) { seen[statement] = true }}}, &gorm.Config{})
			require.NoError(t, err)

			for dataset, b := range batches {
				n, err := b.delete(&position{})
				require.NoError(t, err)
				assert.EqualValues(t, 30, n, dataset)
			}
			sealedAgo(t, db, time.Hour)
			n, err := s.AddLate(context.Background())
			require.NoError(t, err)
			assert.EqualValues(t, 20, n)

			deletes := 0
			for statement := range seen {
				late := strings.Contains(statement, "`llm_chat_records`") || strings.HasPrefix(statement, "SELECT DATE(")
				if strings.HasPrefix(statement, "DELETE") {
					deletes++
				}
				if late && stat != "" {
					continue // adding late records still goes by a list of ids
				}
				rows, err := pool.Query("EXPLAIN QUERY PLAN "+statement, make([]any, strings.Count(statement, "?"))...)
				require.NoError(t, err, statement)
				for rows.Next() {
					var id, parent, unused int
					var step string
					require.NoError(t, rows.Scan(&id, &parent, &unused, &step))
					table := regexp.MustCompile(`^(SCAN|SEARCH) (llm_chat_records|r|proxy_logs|compliance_events)\b`)
					if table.MatchString(step) && !strings.Contains(statement, "sqlite_sequence") { // that reads the highest id
						assert.Contains(t, step, "rowid=?", statement)
					}
				}
				require.NoError(t, rows.Close())
			}
			assert.Equal(t, 4, deletes)
		})
	}
}
