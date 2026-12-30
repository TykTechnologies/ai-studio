package analytics

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ProjectExportFilter selects the spend records a project export covers:
// those charged to a project in [Start, End). ProjectIDs are the projects
// the caller may read; nil means every project.
type ProjectExportFilter struct {
	ProjectIDs []uint
	Start, End time.Time
}

// Chargeback periods.
const (
	PeriodMonth = "month"
	PeriodWeek  = "week"
	PeriodDay   = "day"
)

// ValidChargebackPeriod reports whether p names a chargeback period.
func ValidChargebackPeriod(p string) bool {
	return p == PeriodMonth || p == PeriodWeek || p == PeriodDay
}

// recordCurrencySQL is budget.CurrencySQL on the r alias (the export joins
// other tables).
var recordCurrencySQL = strings.ReplaceAll(budget.CurrencySQL, "currency", "r.currency")

// recordSumsSQL selects a record's tokens and cost; older rows may hold NULL.
const recordSumsSQL = "COALESCE(r.prompt_tokens, 0), COALESCE(r.response_tokens, 0), " +
	"COALESCE(r.cache_read_prompt_tokens, 0), COALESCE(r.cache_write_prompt_tokens, 0), " +
	"COALESCE(r.total_tokens, 0), COALESCE(r.cost, 0)"

// usageSumsSQL is recordSumsSQL for models.ReadUsage.
var usageSumsSQL = strings.ReplaceAll(recordSumsSQL, "r.", "llm_chat_records.")

// projectRecords is the filtered record query; the alias is r.
func projectRecords(ctx context.Context, db *gorm.DB, f ProjectExportFilter) *gorm.DB {
	q := db.WithContext(ctx).Table("llm_chat_records AS r").
		Where("r.deleted_at IS NULL AND r.time_stamp >= ? AND r.time_stamp < ?", f.Start, f.End)
	return f.projects(q, "r.project_id")
}

// projects narrows q to the projects of f. column is the record's project_id.
func (f ProjectExportFilter) projects(q *gorm.DB, column string) *gorm.DB {
	if f.ProjectIDs == nil {
		return q.Where(column + " IS NOT NULL")
	}
	if len(f.ProjectIDs) == 0 {
		return q.Where("1 = 0")
	}
	return q.Where(column+" IN ?", f.ProjectIDs)
}

// csvSafe neutralises cells a spreadsheet would read as a formula (names,
// emails and model names come from users and vendors).
func csvSafe(cells []string) []string {
	for i, c := range cells {
		if c == "" {
			continue
		}
		switch c[0] {
		case '=', '+', '-', '@', '\t', '\r':
			cells[i] = "'" + c
		}
	}
	return cells
}

// costDecimals is the fixed precision of every exported cost: per-token
// prices reach 1e-8 of a currency unit, and a fixed precision keeps sums
// free of float artefacts (1.2345678000000002).
const costDecimals = 8

// costString renders a cost (cost units: amount * 10000) as an amount in its
// currency, with costDecimals decimals.
func costString(units float64) string {
	return strconv.FormatFloat(units/10000, 'f', costDecimals, 64)
}

// interactionLabel names a record's interaction for exports: api for
// gateway traffic, chat for chat; anything else as stored.
func interactionLabel(t string) string {
	switch models.InteractionType(t) {
	case models.ProxyInteraction:
		return "api"
	case models.ChatInteraction, "":
		return "chat"
	}
	return t
}

// ProjectRecordColumns are the record-level export's columns. request_id
// is the gateway request id (the proxy logs' request_id; empty for chat and
// for records written before it was kept); source is studio or edge (empty
// on older records).
var ProjectRecordColumns = []string{
	"record_id", "request_id", "time", "budget_code", "project_id", "project_name",
	"member_id", "member_email", "app_id", "app_name", "llm_id", "llm_name", "model",
	"prompt_tokens", "response_tokens", "cache_read_tokens", "cache_write_tokens", "total_tokens",
	"cost", "currency", "interaction", "source",
}

// WriteProjectRecords streams one CSV row per spend record charged to a
// project, oldest first. budget_code is the record's own snapshot, so a
// renamed code exports as it was when the record was written. Rows are
// read and written one at a time; memory does not grow with the range.
func WriteProjectRecords(ctx context.Context, db *gorm.DB, f ProjectExportFilter, w io.Writer) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(ProjectRecordColumns); err != nil {
		return err
	}
	rows, err := projectRecords(ctx, db, f).
		Select("r.id, COALESCE(r.request_id, '') AS request_id, r.time_stamp, COALESCE(r.budget_code, '') AS budget_code, r.project_id, COALESCE(p.name, '') AS project_name, " +
			"r.user_id, COALESCE(u.email, '') AS member_email, r.app_id, COALESCE(a.name, '') AS app_name, " +
			"r.llm_id, COALESCE(l.name, '') AS llm_name, COALESCE(r.name, '') AS model, " +
			recordSumsSQL + ", " + recordCurrencySQL + " AS currency, COALESCE(r.interaction_type, '') AS interaction, " +
			"COALESCE(r.source, '') AS source").
		Joins("LEFT JOIN projects p ON p.id = r.project_id").
		Joins("LEFT JOIN users u ON u.id = r.user_id").
		Joins("LEFT JOIN apps a ON a.id = r.app_id").
		Joins("LEFT JOIN llms l ON l.id = r.llm_id").
		Order("r.time_stamp, r.id").Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var (
			id, userID, appID, llmID                     uint
			projectID                                    *uint
			ts                                           time.Time
			code, projectName, email, appName, llmName   string
			model, currency, interaction, requestID      string
			source                                       string
			prompt, response, cacheRead, cacheWrite, tot int64
			cost                                         float64
		)
		if err := rows.Scan(&id, &requestID, &ts, &code, &projectID, &projectName, &userID, &email, &appID, &appName,
			&llmID, &llmName, &model, &prompt, &response, &cacheRead, &cacheWrite, &tot, &cost, &currency, &interaction, &source); err != nil {
			return err
		}
		pid := ""
		if projectID != nil {
			pid = strconv.FormatUint(uint64(*projectID), 10)
		}
		appCell := ""
		if appID != 0 {
			appCell = strconv.FormatUint(uint64(appID), 10)
		}
		if err := cw.Write(csvSafe([]string{
			strconv.FormatUint(uint64(id), 10), requestID, ts.UTC().Format(time.RFC3339), code, pid, projectName,
			strconv.FormatUint(uint64(userID), 10), email, appCell, appName,
			strconv.FormatUint(uint64(llmID), 10), llmName, model,
			strconv.FormatInt(prompt, 10), strconv.FormatInt(response, 10),
			strconv.FormatInt(cacheRead, 10), strconv.FormatInt(cacheWrite, 10), strconv.FormatInt(tot, 10),
			costString(cost), currency, interactionLabel(interaction), source,
		})); err != nil {
			return err
		}
		if n++; n%1000 == 0 {
			cw.Flush()
			if err := cw.Error(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	cw.Flush()
	return cw.Error()
}

// ChargebackColumns are the chargeback export's columns; member_id and
// member_email only when it is split by member.
func ChargebackColumns(byMember bool) []string {
	cols := []string{"period_start", "period_end", "budget_code", "project_id", "project_name"}
	if byMember {
		cols = append(cols, "member_id", "member_email")
	}
	return append(cols, "currency", "requests", "prompt_tokens", "response_tokens",
		"cache_read_tokens", "cache_write_tokens", "total_tokens", "cost")
}

// PeriodStart is the start (UTC) of the chargeback period holding t:
// calendar months, ISO weeks (Monday) or days.
func PeriodStart(period string, t time.Time) time.Time {
	t = t.UTC()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case PeriodDay:
		return day
	case PeriodWeek:
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	}
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func periodEnd(period string, start time.Time) time.Time {
	switch period {
	case PeriodDay:
		return start.AddDate(0, 0, 1)
	case PeriodWeek:
		return start.AddDate(0, 0, 7)
	}
	return start.AddDate(0, 1, 0)
}

type chargebackKey struct {
	period    time.Time
	projectID uint
	code      string
	userID    uint
	currency  string
}

type chargebackSums struct {
	requests, prompt, response, cacheRead, cacheWrite, total int64
	cost                                                     float64
}

// WriteChargeback writes spend per period × budget code (× member when
// byMember) × currency. Records, or the summaries of sealed days, are read one
// at a time and summed per group, so memory grows with the number of rows
// written, not with the records. Periods are cut to the range: period_start and
// period_end are the first and last day of the period inside it. A project whose
// code was renamed has one row per code it was charged under.
func WriteChargeback(ctx context.Context, db *gorm.DB, f ProjectExportFilter, period string, byMember bool, w io.Writer) error {
	if !ValidChargebackPeriod(period) {
		return fmt.Errorf("unknown chargeback period %q", period)
	}
	src, err := readUsage(db.WithContext(ctx), f.Start, f.End)
	if err != nil {
		return err
	}
	requests := "1"
	if src.Sealed {
		requests = "llm_chat_records.requests"
	}
	rows, err := f.projects(src.Query, "project_id").
		Select("time_stamp, project_id, COALESCE(budget_code, '') AS budget_code, user_id, " +
			budget.CurrencySQL + " AS currency, " + requests + " AS requests, " + usageSumsSQL).
		Rows()
	if err != nil {
		return err
	}
	sums := map[chargebackKey]*chargebackSums{}
	projectIDs, userIDs := map[uint]bool{}, map[uint]bool{}
	for rows.Next() {
		var (
			ts                                           ScanTime // text on SQLite when some days are sealed
			projectID                                    *uint
			code, currency                               string
			userID                                       uint
			requests                                     int64
			prompt, response, cacheRead, cacheWrite, tot int64
			cost                                         float64
		)
		if err := rows.Scan(&ts, &projectID, &code, &userID, &currency, &requests, &prompt, &response, &cacheRead, &cacheWrite, &tot, &cost); err != nil {
			rows.Close()
			return err
		}
		k := chargebackKey{period: PeriodStart(period, ts.Time), code: code, currency: currency}
		if projectID != nil {
			k.projectID = *projectID
			projectIDs[k.projectID] = true
		}
		if byMember {
			k.userID = userID
			userIDs[userID] = true
		}
		s := sums[k]
		if s == nil {
			s = &chargebackSums{}
			sums[k] = s
		}
		s.requests += requests
		s.prompt += prompt
		s.response += response
		s.cacheRead += cacheRead
		s.cacheWrite += cacheWrite
		s.total += tot
		s.cost += cost
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	names, err := namesByID(ctx, db, "projects", "name", projectIDs)
	if err != nil {
		return err
	}
	emails, err := namesByID(ctx, db, "users", "email", userIDs)
	if err != nil {
		return err
	}

	keys := make([]chargebackKey, 0, len(sums))
	for k := range sums {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		switch {
		case !a.period.Equal(b.period):
			return a.period.Before(b.period)
		case a.code != b.code:
			return a.code < b.code
		case a.projectID != b.projectID:
			return a.projectID < b.projectID
		case a.userID != b.userID:
			return a.userID < b.userID
		}
		return a.currency < b.currency
	})

	cw := csv.NewWriter(w)
	if err := cw.Write(ChargebackColumns(byMember)); err != nil {
		return err
	}
	for _, k := range keys {
		s := sums[k]
		from, to := k.period, periodEnd(period, k.period)
		if from.Before(f.Start) {
			from = f.Start
		}
		if to.After(f.End) {
			to = f.End
		}
		row := []string{
			from.Format("2006-01-02"), to.Add(-time.Nanosecond).Format("2006-01-02"), k.code,
			strconv.FormatUint(uint64(k.projectID), 10), names[k.projectID],
		}
		if byMember {
			row = append(row, strconv.FormatUint(uint64(k.userID), 10), emails[k.userID])
		}
		row = append(row, k.currency, strconv.FormatInt(s.requests, 10),
			strconv.FormatInt(s.prompt, 10), strconv.FormatInt(s.response, 10),
			strconv.FormatInt(s.cacheRead, 10), strconv.FormatInt(s.cacheWrite, 10),
			strconv.FormatInt(s.total, 10), costString(s.cost))
		if err := cw.Write(csvSafe(row)); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// namesByID reads column of the rows of table with the given ids (deleted
// rows included), in bounded IN lists.
func namesByID(ctx context.Context, db *gorm.DB, table, column string, ids map[uint]bool) (map[uint]string, error) {
	out := make(map[uint]string, len(ids))
	list := make([]uint, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	for start := 0; start < len(list); start += stampChunk {
		end := min(start+stampChunk, len(list))
		var rows []struct {
			ID   uint
			Name string
		}
		if err := db.WithContext(ctx).Table(table).Select("id, "+column+" AS name").
			Where("id IN ?", list[start:end]).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r.Name
		}
	}
	return out, nil
}
