package models

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// LedgerCallRows is a call with the rows of its blocks.
type LedgerCallRows struct {
	Call   *LedgerCall
	Blocks []*LedgerBlock
	// Tools are the tool definitions the edge saw in it, for
	// StoreToolDefinitions, with what their pins need besides: AgentType is a
	// CatalogAgentType.ID, "" when unknown, and SpanID the call's
	// AgentTraceSpan, nil without one.
	Tools []ToolSighting
	// Files are its instruction files, for StoreInstructionFiles.
	Files     []FileSighting
	AgentType string
	SpanID    []byte
	IntegrityCaller
}

// StoreLedgerCalls inserts calls with their blocks inside tx, each call as a
// whole or not at all. It returns how many it left out, and why the last of
// them: those of a day without a partition, and any other whose data the
// database refuses. Any other error of Postgres (a lock or statement timeout, a
// deadlock, a full disk) is err: tx must be rolled back, and the calls can be
// stored later.
func StoreLedgerCalls(tx *gorm.DB, calls []*LedgerCallRows) (refused int, why, err error) {
	days := map[time.Time][]*LedgerCallRows{}
	for _, c := range calls {
		day := c.Call.CalledAt.UTC().Truncate(24 * time.Hour)
		days[day] = append(days[day], c)
	}
	for _, day := range days {
		err := insertLedgerCalls(tx, day)
		switch {
		case err == nil:
			continue
		case !RefusesData(err):
			return 0, nil, err
		case len(day) == 1 || noPartition(err):
			refused, why = refused+len(day), err
			continue
		}
		for _, c := range day {
			if err := insertLedgerCalls(tx, []*LedgerCallRows{c}); err != nil {
				if !RefusesData(err) {
					return 0, nil, err
				}
				refused, why = refused+1, err
			}
		}
	}
	return refused, why, nil
}

// insertLedgerCalls inserts all of the calls or, in its own savepoint, none.
func insertLedgerCalls(tx *gorm.DB, calls []*LedgerCallRows) error {
	rows := make([]*LedgerCall, len(calls))
	var blocks []*LedgerBlock
	for i, c := range calls {
		rows[i] = c.Call
		blocks = append(blocks, c.Blocks...)
	}
	return tx.Transaction(func(sp *gorm.DB) error {
		if err := sp.CreateInBatches(rows, 200).Error; err != nil || len(blocks) == 0 {
			return err
		}
		return sp.CreateInBatches(blocks, 1000).Error
	})
}

// noPartition reports Postgres' refusal of a row its table has no partition
// for. The partitioned tables have no check constraint, which has the same code.
func noPartition(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514"
}

// RefusesData reports whether err is about the rows, so that the same rows fail
// each time: of Postgres the classes 22 (data exception), 23 (integrity
// constraint violation) and the code 54000 (a value too long for an index), and of
// SQLite TOOBIG, CONSTRAINT and MISMATCH. Any other error (a lock, the disk, the
// connection, a canceled context) is not.
func RefusesData(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23") || pg.Code == "54000"
	}
	for _, translated := range []error{gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated, gorm.ErrCheckConstraintViolated} {
		if errors.Is(err, translated) { // gorm.Config.TranslateError
			return true
		}
	}
	return slices.Contains([]int{18, 19, 20}, sqliteCode(err))
}

// DatabaseFault reports whether err is of the database or the connection and not
// about the rows: a lock, the disk, a missing table, a canceled context. The rows
// may be stored later. It is false for a value that the driver does not take,
// and for an error that is not known.
func DatabaseFault(err error) bool {
	for _, gone := range []error{driver.ErrBadConn, sql.ErrTxDone, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, gone) {
			return true
		}
	}
	var pg *pgconn.PgError
	return (errors.As(err, &pg) || sqliteCode(err) != 0) && !RefusesData(err)
}

// sqliteCode is the primary result code of a SQLite error, 0 for any other. It
// reads the code as gorm's driver does, whose error type needs cgo.
func sqliteCode(err error) int {
	for ; err != nil; err = errors.Unwrap(err) {
		if t := reflect.TypeOf(err); t.Name() != "Error" || !strings.HasSuffix(t.PkgPath(), "/go-sqlite3") {
			continue
		}
		if code := reflect.ValueOf(err).FieldByName("Code"); code.CanInt() {
			return int(code.Int() & 0xff)
		}
	}
	return 0
}
