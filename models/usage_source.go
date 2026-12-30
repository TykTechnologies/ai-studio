package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// UsageDimensionColumns are the columns of UsageDimensions, named the same in
// llm_chat_records and usage_daily.
var UsageDimensionColumns = []string{
	"app_id", "llm_id", "user_id", "team_id", "project_id", "budget_code", "vendor", "name", "currency",
	"interaction_type", "request_kind", "service_tier", "agent_id", "identity_user_id", "agent_type_id", "agent_type_source",
}

// UsageSum is a column of usage_daily that adds up over chat records.
type UsageSum struct {
	Column string
	// Record is the SQL of what one chat record adds. It is empty for the
	// parts of the cost, which also need prices (analytics.SummariseUsage).
	Record string
}

// AnsweredDecisionSQL is whether the chat record of a decision call was answered:
// the model returned answers, choices or refusals. The failed-call test is the
// one the decision-question metric uses (analytics, recordChatRecordMetrics).
const AnsweredDecisionSQL = "(choices + decision_refusals) > 0"

// UsageSums are all of them.
var UsageSums = []UsageSum{
	{"requests", "1"},
	{"prompt_tokens", "llm_chat_records.prompt_tokens"},
	{"response_tokens", "llm_chat_records.response_tokens"},
	{"total_tokens", "llm_chat_records.total_tokens"},
	{"cache_write_prompt_tokens", "llm_chat_records.cache_write_prompt_tokens"},
	{"cache_write_1h_prompt_tokens", "llm_chat_records.cache_write_1h_prompt_tokens"},
	{"cache_read_prompt_tokens", "llm_chat_records.cache_read_prompt_tokens"},
	{"cost", "llm_chat_records.cost"},
	{"prompt_cost", ""},
	{"response_cost", ""},
	{"cache_write_cost", ""},
	{"cache_read_cost", ""},
	{"choices", "llm_chat_records.choices"},
	{"decision_questions", "llm_chat_records.decision_questions"},
	{"decision_refusals", "llm_chat_records.decision_refusals"},
	{"answered_requests", "CASE WHEN " + AnsweredDecisionSQL + " THEN 1 ELSE 0 END"},
	{"answered_questions", "CASE WHEN " + AnsweredDecisionSQL + " THEN llm_chat_records.decision_questions ELSE 0 END"},
}

// UTCDay is the start of t's UTC day.
func UTCDay(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }

const (
	// sqliteZoneSlack covers every UTC offset (-12h to +14h) with a margin.
	sqliteZoneSlack = 15 * time.Hour
	// sqliteUTCLayout is a time as sqliteUTC renders it.
	sqliteUTCLayout = "2006-01-02 15:04:05.000"
)

// sqliteUTC is the SQL of a stored time in UTC, whatever zone it was written in.
func sqliteUTC(stored string) string { return "strftime('%Y-%m-%d %H:%M:%f', " + stored + ")" }

// TimeRange is the condition that column, a time such as
// llm_chat_records.time_stamp, is in [from, to). A zero from or to leaves that
// side open; with both zero it is true for every row.
//
// SQLite stores a time as text in its writer's zone, and compares the text. So
// there the times are compared in UTC, to the millisecond, which is also how
// UTCDaySQL finds a row's day. A range on the text, widened by the largest zone
// offset, keeps the column's index in use.
func TimeRange(db *gorm.DB, column string, from, to time.Time) clause.Expr {
	var conditions []string
	var vars []any
	add := func(sql string, v any) {
		conditions = append(conditions, sql)
		vars = append(vars, v)
	}
	bound := func(op string, t time.Time, slack time.Duration) {
		if t.IsZero() {
			return
		}
		if db.Dialector.Name() == "postgres" {
			add(column+" "+op+" ?", t)
			return
		}
		add(column+" "+op+" ?", t.UTC().Add(slack))
		add(sqliteUTC(column)+" "+op+" ?", t.UTC().Round(time.Millisecond).Format(sqliteUTCLayout))
	}
	bound(">=", from, -sqliteZoneSlack)
	bound("<", to, sqliteZoneSlack)
	if len(conditions) == 0 {
		return clause.Expr{SQL: "1 = 1"} // gorm makes invalid SQL of an empty one
	}
	return clause.Expr{SQL: strings.Join(conditions, " AND "), Vars: vars}
}

// EarliestSQL is the SQL of the earliest of times: over the rows of a group for
// one time, of the values of a row for several. On SQLite, which would compare
// the text (TimeRange), it is the earliest in UTC, as it was written.
func EarliestSQL(db *gorm.DB, times ...string) string { return extremeSQL(db, "MIN", "LEAST", times) }

// LatestSQL is EarliestSQL for the latest.
func LatestSQL(db *gorm.DB, times ...string) string { return extremeSQL(db, "MAX", "GREATEST", times) }

func extremeSQL(db *gorm.DB, function, ofValues string, times []string) string {
	if db.Dialector.Name() == "postgres" {
		if len(times) > 1 {
			function = ofValues
		}
		return function + "(" + strings.Join(times, ", ") + ")"
	}
	// Compare the time in UTC, with the stored one after it, and return that.
	keys := make([]string, len(times))
	for i, t := range times {
		keys[i] = sqliteUTC(t) + " || " + t
	}
	return fmt.Sprintf("substr(%s(%s), %d)", function, strings.Join(keys, ", "), len(sqliteUTCLayout)+1)
}

// SealedBefore returns the start of the first UTC day whose usage is read from
// llm_chat_records. The days before it are read from usage_daily. It is zero
// when no day is sealed.
func SealedBefore(db *gorm.DB) (time.Time, error) {
	var last []UsageDailyState
	if err := db.Order("day DESC").Limit(1).Find(&last).Error; err != nil || len(last) == 0 {
		return time.Time{}, err
	}
	return UTCDay(last[0].Day).AddDate(0, 0, 1), nil
}

// UsageRows is where a report reads usage in a range of time from.
type UsageRows struct {
	// Query selects the rows of the range. They are called llm_chat_records
	// either way, so conditions, joins and sums are written as for that table.
	Query *gorm.DB
	// Sealed says that the range reaches into sealed days, and Query reads a
	// combination of two sources: a row of a sealed day is a summary of many
	// records. A report then
	//   - counts with Requests, not COUNT(*);
	//   - sums answered_requests and answered_questions, as a summary's choices
	//     and refusals don't tell which of its requests were answered;
	//   - takes the parts of the cost from prompt_cost, response_cost,
	//     cache_write_cost and cache_read_cost where they are not NULL (they are
	//     for a record, which the report prices as ever);
	//   - finds the first time in first_at. time_stamp is the last.
	// The columns are UsageDimensionColumns and those of UsageSums, plus
	// time_stamp and first_at, and id, requested_model and deleted_at, which are
	// NULL for a summary.
	Sealed bool
}

// Requests is the SQL that counts requests.
func (r UsageRows) Requests() string {
	if r.Sealed {
		return "COALESCE(SUM(llm_chat_records.requests), 0)"
	}
	return "COUNT(*)"
}

// ErrNotBare is returned by ReadUsage for a handle that has conditions.
var ErrNotBare = errors.New("the database handle already has conditions, which ReadUsage would drop: add them to its Query")

// ReadUsage returns the usage in [from, to): the summaries of the days that are
// sealed, and the chat records of the others. A zero from or to leaves that side
// open. When the range has no sealed days, it is the plain table.
//
// A summary can't be split. A range that starts or ends within a sealed day has
// all of that day's summary if it has the time of its last record, else nothing.
//
// db must not have conditions yet, which would be lost: that is an error. Add
// them to Query.
//
// A UsageRows is for one report: chat records can be deleted a minute after
// their day is sealed (services/retention).
func ReadUsage(db *gorm.DB, from, to time.Time) (UsageRows, error) {
	if err := checkBare(db); err != nil {
		return UsageRows{}, err
	}
	db = db.Session(&gorm.Session{NewDB: true})
	sealedBefore, err := SealedBefore(db)
	if err != nil {
		return UsageRows{}, err
	}
	if sealedBefore.IsZero() || !from.Before(sealedBefore) {
		q := inRange(db.Model(&LLMChatRecord{}), "time_stamp", from, to)
		return UsageRows{Query: q.Session(&gorm.Session{})}, nil
	}

	var records, summaries []string
	for _, c := range usageColumns(db) {
		records = append(records, c.record+" AS "+c.name)
		summaries = append(summaries, c.summary+" AS "+c.name)
	}
	// Both sides are bound by the day read above: another one can be sealed
	// before the report's query runs, and must not count twice.
	// A parameter compared with day takes that column's type, date, on Postgres.
	// So the session's time zone doesn't matter.
	raw := db.Unscoped().Model(&LLMChatRecord{}).Select(strings.Join(records, ", "))
	if from.IsZero() && to.IsZero() {
		// All of them, with those that have no time, which are never sealed.
		raw = raw.Where("(?) IS NOT TRUE", TimeRange(db, "time_stamp", time.Time{}, sealedBefore))
	} else {
		raw = inRange(raw, "time_stamp", sealedBefore, to)
	}
	sealed := db.Model(&UsageDaily{}).Select(strings.Join(summaries, ", ")).Where("day < ?", sealedBefore)
	if !from.IsZero() {
		sealed = sealed.Where("day >= ?", UTCDay(from))
	}
	if !to.IsZero() { // last_at has no index
		sealed = sealed.Where("day <= ?", UTCDay(to))
	}
	sealed = inRange(sealed, "last_at", from, to)
	q := db.Model(&LLMChatRecord{}).Table("(? UNION ALL ?) AS llm_chat_records", raw, sealed)
	return UsageRows{Query: q.Session(&gorm.Session{}), Sealed: true}, nil
}

// usageColumn is a column of the combination that ReadUsage makes: its SQL for a
// chat record and for a summary.
type usageColumn struct{ name, record, summary string }

func usageColumns(db *gorm.DB) []usageColumn {
	columns := []usageColumn{
		{"id", "id", "NULL"},
		{"deleted_at", "deleted_at", "NULL"},
		{"requested_model", "requested_model", "NULL"},
		{"time_stamp", "time_stamp", "last_at"},
		{"first_at", "time_stamp", "first_at"},
	}
	for _, name := range UsageDimensionColumns {
		record := name
		if db.Dialector.Name() == "postgres" && varcharDimensions[name] {
			record = "CAST(" + name + " AS text)"
		}
		columns = append(columns, usageColumn{name, record, name})
	}
	for _, sum := range UsageSums {
		record := sum.Record
		if record == "" {
			record = "NULL"
		}
		columns = append(columns, usageColumn{sum.Column, record, sum.Column})
	}
	return columns
}

// varcharDimensions are varchar in llm_chat_records and text in usage_daily.
// Postgres applies a condition on a column within the parts of a UNION, where
// it can use their indexes, only if the column has the same type in each. Else
// it reads every row of the range first.
var varcharDimensions = map[string]bool{
	"budget_code": true, "request_kind": true, "service_tier": true, "agent_type_id": true, "agent_type_source": true,
}

// checkBare returns an error when db has conditions, joins or anything else that
// would change a query. It compares the SQL, as gorm doesn't export the scopes.
func checkBare(db *gorm.DB) error {
	query := func(q *gorm.DB) (string, error) {
		q = q.Model(&LLMChatRecord{}).Find(&[]LLMChatRecord{})
		return q.Statement.SQL.String(), q.Error
	}
	// Debug starts from what a query on db would. Session alone brings back the
	// conditions that an earlier NewDB took off.
	got, err := query(db.Debug().Session(&gorm.Session{DryRun: true, Logger: logger.Discard}))
	if err != nil {
		return err
	}
	bare, err := query(db.Session(&gorm.Session{NewDB: true, DryRun: true, Logger: logger.Discard}))
	if err != nil {
		return err
	}
	if got != bare {
		return fmt.Errorf("%w: %s", ErrNotBare, got)
	}
	return nil
}

func inRange(q *gorm.DB, column string, from, to time.Time) *gorm.DB {
	if from.IsZero() && to.IsZero() {
		return q
	}
	return q.Where(TimeRange(q, column, from, to))
}
