package performance

import (
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The hour helpers below match services/spendanomaly's: llm_chat_records
// and proxy_logs keep time_stamp the same way.

// hourBucketLayout is a row's UTC hour as hourBucketSQL renders it.
const hourBucketLayout = "2006-01-02T15:00:00Z"

// hourBucketSQL renders a row's UTC hour (time_stamp) as hourBucketLayout.
func hourBucketSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return `to_char(date_trunc('hour', time_stamp AT TIME ZONE 'UTC'), 'YYYY-MM-DD"T"HH24:00:00"Z"')`
	}
	return `strftime('%Y-%m-%dT%H:00:00Z', time_stamp)`
}

// hourRangeSQL selects the rows in the hours [from, to). On Postgres it is
// a time_stamp range (indexed). SQLite keeps time_stamp as text in the
// writer's zone, so there the range is on the rendered UTC hour, with a
// text range widened by sqliteZoneSlack on each side to keep the time index
// in use.
func hourRangeSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return "time_stamp >= ? AND time_stamp < ?"
	}
	b := hourBucketSQL(db)
	return "time_stamp >= ? AND time_stamp < ? AND " + b + " >= ? AND " + b + " < ?"
}

// sqliteZoneSlack covers every UTC offset (-12h to +14h) with a margin.
const sqliteZoneSlack = 15 * time.Hour

func hourRangeArgs(db *gorm.DB, from, to time.Time) []any {
	if db.Dialector.Name() == "postgres" {
		return []any{from, to}
	}
	return []any{
		from.UTC().Add(-sqliteZoneSlack), to.UTC().Add(sqliteZoneSlack),
		from.UTC().Format(hourBucketLayout), to.UTC().Format(hourBucketLayout),
	}
}

func parseHourBucket(s string) (time.Time, error) {
	t, err := time.Parse(hourBucketLayout, s)
	if err != nil {
		return t, fmt.Errorf("reading a rollup hour %q: %w", s, err)
	}
	return t.UTC(), nil
}
