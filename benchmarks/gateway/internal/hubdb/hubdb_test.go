package hubdb

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// cutRows is a result that fails after its first row.
type cutRows struct {
	pgx.Rows
	err  error
	read int
}

func (r *cutRows) Next() bool {
	r.read++
	return r.read == 1
}

func (r *cutRows) Scan(dest ...any) error {
	*dest[0].(*string), *dest[1].(*int64) = "rows", 5
	return nil
}

func (r *cutRows) Err() error { return r.err }
func (r *cutRows) Close()     {}

func (r *cutRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

// A table missing from a sample reads as one without writes, so a result cut
// short is no sample at all.
func TestReadTablesReturnsAllOrNone(t *testing.T) {
	if tables, err := readTables(&cutRows{}); err != nil || tables["rows"].Inserted != 5 {
		t.Errorf("whole result: %v, %v", tables, err)
	}
	gone := errors.New("gone")
	if tables, err := readTables(&cutRows{err: gone}); !errors.Is(err, gone) || tables != nil {
		t.Errorf("cut result: %v, %v", tables, err)
	}
}
