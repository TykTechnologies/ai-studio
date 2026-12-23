package models

import (
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// LedgerCallRows is a call with the rows of its blocks.
type LedgerCallRows struct {
	Call   *LedgerCall
	Blocks []*LedgerBlock
}

// StoreLedgerCalls inserts calls with their blocks inside tx, each call as a
// whole or not at all, and returns how many it left out: those of a day without
// a partition, and any other it could not insert, for whatever reason. It never
// fails tx itself: the ledger must not hold up the records stored with it. last
// is the reason for the refused calls and means nothing when there are none.
func StoreLedgerCalls(tx *gorm.DB, calls []*LedgerCallRows) (refused int, last error) {
	days := map[time.Time][]*LedgerCallRows{}
	for _, c := range calls {
		day := c.Call.CalledAt.UTC().Truncate(24 * time.Hour)
		days[day] = append(days[day], c)
	}
	for _, day := range days {
		err := insertLedgerCalls(tx, day)
		if err == nil {
			continue
		}
		last = err
		if len(day) == 1 || noPartition(err) {
			refused += len(day)
			continue
		}
		for _, c := range day {
			if err := insertLedgerCalls(tx, []*LedgerCallRows{c}); err != nil {
				last = err
				refused++
			}
		}
	}
	return refused, last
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
// for. The ledger's tables have no check constraint, which has the same code.
func noPartition(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514"
}
