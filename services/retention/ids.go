package retention

import (
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrIDs is returned when the ids of new chat records could be among the sealed
// ones, up to usage_daily_state.through_id. Such a record would be deleted
// without being counted.
var ErrIDs = errors.New("no chat records are sealed or deleted, as the ids of new ones can't be relied on")

// idState is how the database gives out the ids of chat records.
type idState struct {
	// Server tells one database server from another, and from itself after a
	// restart (not after Postgres recovers from the crash of a backend). Zero on
	// SQLite.
	Server time.Time
	// Standby is set on a server that doesn't show the primary's writers.
	Standby   bool
	Sequence  string
	Cache     int64
	Increment int64
	LastID    uint // the last one given out
	HighestID uint // in llm_chat_records
	SealedID  uint // the highest through_id
}

const (
	highestIDs = `(SELECT COALESCE(MAX(id), 0) FROM llm_chat_records) AS highest_id,
		(SELECT COALESCE(MAX(through_id), 0) FROM usage_daily_state) AS sealed_id`
	postgresIDs = `SELECT pg_postmaster_start_time() AS server, pg_is_in_recovery() AS standby,
		CAST(CAST(q.seqrelid AS regclass) AS text) AS sequence, q.seqcache AS cache, q.seqincrement AS increment,
		COALESCE(pg_sequence_last_value(CAST(q.seqrelid AS regclass)), 0) AS last_id, ` + highestIDs + `
		FROM pg_sequence q WHERE q.seqrelid = CAST(pg_get_serial_sequence('llm_chat_records', 'id') AS regclass)`
	sqliteIDs = `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'llm_chat_records'), 0) AS last_id, ` + highestIDs
)

// readIDs returns the state, or ErrIDs with what to do about it.
func readIDs(db *gorm.DB) (idState, error) {
	postgres := isPostgres(db)
	query := sqliteIDs
	if postgres {
		query = postgresIDs
	}
	var rows []idState
	if err := db.Raw(query).Scan(&rows).Error; err != nil {
		return idState{}, err
	}
	refuse := func(format string, args ...any) (idState, error) {
		return idState{}, fmt.Errorf("%w: "+format, append([]any{ErrIDs}, args...)...)
	}
	if len(rows) == 0 {
		return refuse("the column llm_chat_records.id owns no sequence. If its default is llm_chat_records_id_seq, this repairs it. Run: ALTER SEQUENCE llm_chat_records_id_seq OWNED BY llm_chat_records.id")
	}
	ids := rows[0]
	if postgres {
		switch {
		case ids.Standby:
			return refuse("the database is a standby")
		case ids.Cache != 1:
			// A session keeps cached ids and can use them much later.
			return refuse("the sequence %s has CACHE %d. Run: ALTER SEQUENCE %s CACHE 1. Then restart every Studio, as open connections keep the ids they have", ids.Sequence, ids.Cache, ids.Sequence)
		case ids.Increment < 1:
			return refuse("the sequence %s counts down", ids.Sequence)
		}
	}
	if used := max(ids.HighestID, ids.SealedID); ids.LastID < used {
		// It never lowers the counter, which can be higher when it is run.
		repair := fmt.Sprintf(`INSERT INTO sqlite_sequence (name, seq) SELECT 'llm_chat_records', 0 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'llm_chat_records');
UPDATE sqlite_sequence SET seq = MAX(seq, %d) WHERE name = 'llm_chat_records';`, used)
		if postgres {
			repair = fmt.Sprintf("SELECT setval('%s', GREATEST(last_value, %d)) FROM %s;", ids.Sequence, used, ids.Sequence)
		}
		return refuse("the last id given out is %d, but %d was in use before. The table may have been restored or rebuilt. Run: %s", ids.LastID, used, repair)
	}
	return ids, nil
}
