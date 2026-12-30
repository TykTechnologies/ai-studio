package projects

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Governance figures (DESIGN section 13). Range figures are read from
// llm_chat_records through the (project_id, time_stamp) index, and for sealed
// days from their summaries (models.ReadUsage); amounts are
// by currency (budget.CurrencySQL), never added across currencies. The
// period-to-date tiles are the budget report's (the Enterprise spend
// tracker's figure, which enforcement uses).

// ForecastMinElapsed is how much of a period must have passed before a
// forecast is shown (DESIGN 13.6).
const ForecastMinElapsed = 48 * time.Hour

// Forecast is the spend expected by the period's end: spent so far divided
// by the elapsed fraction of the period. nil before ForecastMinElapsed of
// the period, after it ended, or for an empty period.
func Forecast(spent float64, start, end, now time.Time) *float64 {
	length := end.Sub(start)
	elapsed := now.Sub(start)
	if length <= 0 || elapsed < ForecastMinElapsed || !now.Before(end) {
		return nil
	}
	f := spent / (float64(elapsed) / float64(length))
	return &f
}

// Usage is the spend, requests and tokens of a set of records. Spent is
// split by interaction: APISpent (gateway traffic) and ChatSpent.
type Usage struct {
	Spent            map[string]float64 `json:"spent"`
	APISpent         map[string]float64 `json:"api_spent"`
	ChatSpent        map[string]float64 `json:"chat_spent"`
	Requests         int64              `json:"requests"`
	PromptTokens     int64              `json:"prompt_tokens"`
	ResponseTokens   int64              `json:"response_tokens"`
	CacheReadTokens  int64              `json:"cache_read_tokens"`
	CacheWriteTokens int64              `json:"cache_write_tokens"`
	TotalTokens      int64              `json:"total_tokens"`
	// LastActive is the time of the latest record (nil without one).
	LastActive *time.Time `json:"last_active,omitempty"`
}

// NewUsage is an empty Usage (maps set, so they encode as {}).
func NewUsage() *Usage {
	return &Usage{Spent: map[string]float64{}, APISpent: map[string]float64{}, ChatSpent: map[string]float64{}}
}

func (u *Usage) add(r usageRow) {
	amount := r.Cost / 10000
	u.Spent = budget.AddCurrencies(u.Spent, map[string]float64{r.Currency: amount})
	if models.InteractionType(r.Interaction) == models.ProxyInteraction {
		u.APISpent = budget.AddCurrencies(u.APISpent, map[string]float64{r.Currency: amount})
	} else {
		u.ChatSpent = budget.AddCurrencies(u.ChatSpent, map[string]float64{r.Currency: amount})
	}
	u.Requests += r.Requests
	u.PromptTokens += r.Prompt
	u.ResponseTokens += r.Response
	u.CacheReadTokens += r.CacheRead
	u.CacheWriteTokens += r.CacheWrite
	u.TotalTokens += r.Total
	if r.last != nil && (u.LastActive == nil || r.last.After(*u.LastActive)) {
		t := *r.last
		u.LastActive = &t
	}
}

// DailyPoint is one UTC day of a series.
type DailyPoint struct {
	Date        string             `json:"date"` // YYYY-MM-DD
	Spent       map[string]float64 `json:"spent"`
	Requests    int64              `json:"requests"`
	TotalTokens int64              `json:"total_tokens"`
}

// SeriesStack is one stacked part of a daily series (a model or a member;
// Key "other" gathers the rest).
type SeriesStack struct {
	Key   string       `json:"key"`
	Label string       `json:"label"`
	Daily []DailyPoint `json:"daily"`
}

// SeriesTop is how many models or members a stacked series names; the
// rest are "other".
const SeriesTop = 5

// PeriodFigures are a project's current budget period: the budget report's
// tiles, with the forecast.
type PeriodFigures struct {
	MonthlyBudget   *float64           `json:"monthly_budget"`
	BudgetPeriod    string             `json:"budget_period"`
	Enforcement     string             `json:"enforcement"`
	PeriodStart     time.Time          `json:"period_start"`
	PeriodEnd       time.Time          `json:"period_end"`
	Spent           float64            `json:"spent"`
	SpentByCurrency map[string]float64 `json:"spent_by_currency"`
	MixedCurrency   bool               `json:"mixed_currency"`
	Usage           float64            `json:"usage"`
	// Forecast: see Forecast; also nil when the period mixes currencies.
	Forecast      *float64 `json:"forecast"`
	Allocated     float64  `json:"allocated"`
	Unallocated   float64  `json:"unallocated"`
	OverBudget    bool     `json:"over_budget"`
	OverAllocated bool     `json:"over_allocated"`
	Blocking      bool     `json:"blocking"`
}

// PeriodOf is the period figures of a budget report at now.
func PeriodOf(r *BudgetReport, now time.Time) PeriodFigures {
	f := PeriodFigures{
		MonthlyBudget: r.MonthlyBudget, BudgetPeriod: r.BudgetPeriod, Enforcement: r.Enforcement,
		PeriodStart: r.PeriodStart, PeriodEnd: r.PeriodEnd, Spent: r.Spent,
		SpentByCurrency: r.SpentByCurrency, MixedCurrency: r.MixedCurrency, Usage: r.Usage,
		Allocated: r.Allocated, Unallocated: r.Unallocated,
		OverBudget: r.OverBudget, OverAllocated: r.OverAllocated, Blocking: r.Blocking,
	}
	if f.SpentByCurrency == nil {
		f.SpentByCurrency = map[string]float64{}
	}
	if !r.MixedCurrency {
		f.Forecast = Forecast(r.Spent, r.PeriodStart, r.PeriodEnd, now)
	}
	return f
}

// MemberRow is one member in a project's Overview members table: their
// allocation and period spend (from the budget report) and their member
// App's range figures.
type MemberRow struct {
	MemberBudget
	Range Usage `json:"range"`
	// Share is the member's part of the project's range spend in percent;
	// nil when either is in several currencies.
	Share *float64 `json:"share"`
}

// ModelRow is one model in a project's by-model table.
type ModelRow struct {
	LLMID   uint   `json:"llm_id"`
	LLMName string `json:"llm_name"`
	Model   string `json:"model"`
	Usage
	// AvgCostPerRequest by currency.
	AvgCostPerRequest map[string]float64 `json:"avg_cost_per_request"`
}

// AccessRow is one asset in a project's access snapshot.
type AccessRow struct {
	Asset
	// PrivacyScore of an LLM, tool or datasource (nil for other types or an
	// asset deleted since).
	PrivacyScore *int `json:"privacy_score"`
	// Members is how many active members hold it: every active member's App
	// carries the project's assets, except one with LeftOut, which none does.
	Members int64 `json:"members"`
	// Since is when the asset entered the project's set as it is now.
	Since time.Time `json:"since"`
}

// ---------------------------------------------------------------------------
// Queries

// usageRow is one group of records.
type usageRow struct {
	K1, K2      string
	Day         string
	Currency    string
	Interaction string
	Requests    int64
	Prompt      int64
	Response    int64
	CacheRead   int64
	CacheWrite  int64
	Total       int64
	Cost        float64
	last        *time.Time
}

// usageQuery groups the records of src by keys (SQL expressions, read as
// text; at most two), by UTC day when daily, by currency and interaction.
func usageQuery(src models.UsageRows, keys []string, daily bool) ([]usageRow, error) {
	if len(keys) > 2 {
		return nil, fmt.Errorf("usageQuery: at most two keys")
	}
	var sel, group []string
	for i, k := range keys {
		sel = append(sel, fmt.Sprintf("%s AS k%d", k, i+1))
		group = append(group, k)
	}
	if daily {
		sel = append(sel, models.UTCDaySQL(src.Query)+" AS day")
		group = append(group, models.UTCDaySQL(src.Query))
	}
	sel = append(sel, budget.CurrencySQL+" AS currency", "COALESCE(interaction_type, '') AS interaction",
		src.Requests()+" AS requests", "COALESCE(SUM(prompt_tokens), 0) AS prompt", "COALESCE(SUM(response_tokens), 0) AS response",
		"COALESCE(SUM(cache_read_prompt_tokens), 0) AS cache_read", "COALESCE(SUM(cache_write_prompt_tokens), 0) AS cache_write",
		"COALESCE(SUM(total_tokens), 0) AS total", "COALESCE(SUM(cost), 0) AS cost", models.LatestSQL(src.Query, "time_stamp")+" AS last")
	group = append(group, budget.CurrencySQL, "COALESCE(interaction_type, '')")
	rows, err := src.Query.Select(strings.Join(sel, ", ")).Group(strings.Join(group, ", ")).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageRow
	for rows.Next() {
		var (
			r         usageRow
			k1, k2, d any
			last      any
			dest      []any
		)
		if len(keys) > 0 {
			dest = append(dest, &k1)
		}
		if len(keys) > 1 {
			dest = append(dest, &k2)
		}
		if daily {
			dest = append(dest, &d)
		}
		dest = append(dest, &r.Currency, &r.Interaction, &r.Requests, &r.Prompt, &r.Response,
			&r.CacheRead, &r.CacheWrite, &r.Total, &r.Cost, &last)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.K1, r.K2 = textOf(k1), textOf(k2)
		if daily {
			r.Day = dayOf(d)
		}
		r.last = timeOf(last)
		out = append(out, r)
	}
	return out, rows.Err()
}

// textOf reads a key column as text (NULL is "").
func textOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case []byte:
		return string(x)
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

// dayOf reads models.UTCDaySQL: a time on Postgres, text on SQLite.
func dayOf(v any) string {
	if t, ok := v.(time.Time); ok {
		return t.Format("2006-01-02")
	}
	s := textOf(v)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// sqliteTimeLayouts are the layouts SQLite returns the latest time_stamp in.
var sqliteTimeLayouts = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
}

// timeOf reads the latest time_stamp: a time on Postgres, text on SQLite.
func timeOf(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		t = t.UTC()
		return &t
	}
	s := textOf(v)
	if s == "" {
		return nil
	}
	for _, layout := range sqliteTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

// records is the usage in [r.Start, r.End) that narrow, which adds the
// conditions of a report, leaves. A zero end is a date before every record, not
// an open side as for models.ReadUsage.
func records(db *gorm.DB, r Range, narrow func(*gorm.DB) *gorm.DB) (models.UsageRows, error) {
	src, err := models.ReadUsage(db, r.Start, r.End)
	if err != nil {
		return src, err
	}
	src.Query = narrow(src.Query)
	if !r.Start.Before(r.End) {
		src.Query = src.Query.Where("1 = 0")
	}
	src.Query = src.Query.Session(&gorm.Session{})
	return src, nil
}

// scoped narrows records to the projects r covers: every project's when
// AllProjects, else ProjectIDs (none when empty).
func (r Range) scoped(q *gorm.DB) *gorm.DB {
	if r.AllProjects {
		return q.Where("project_id IS NOT NULL")
	}
	if len(r.ProjectIDs) == 0 {
		return q.Where("1 = 0")
	}
	return q.Where("project_id IN ?", r.ProjectIDs)
}

// days lists the UTC days of r, oldest first.
func days(r Range) []string {
	var out []string
	start := time.Date(r.Start.Year(), r.Start.Month(), r.Start.Day(), 0, 0, 0, 0, time.UTC)
	for d := start; d.Before(r.End); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format("2006-01-02"))
	}
	return out
}

// DailyOf turns rows (one key) into a full daily series over r (days with
// no records are zero).
func DailyOf(r Range, rows []usageRow) []DailyPoint {
	idx := map[string]*DailyPoint{}
	out := make([]DailyPoint, 0, 32)
	for _, d := range days(r) {
		out = append(out, DailyPoint{Date: d, Spent: map[string]float64{}})
	}
	for i := range out {
		idx[out[i].Date] = &out[i]
	}
	for _, row := range rows {
		p := idx[row.Day]
		if p == nil {
			continue
		}
		p.Spent = budget.AddCurrencies(p.Spent, map[string]float64{row.Currency: row.Cost / 10000})
		p.Requests += row.Requests
		p.TotalTokens += row.Total
	}
	return out
}

// RangeUsageByProject is the usage of each project r covers, by project id
// (projects without records are absent).
func RangeUsageByProject(db *gorm.DB, r Range) (map[uint]*Usage, error) {
	src, err := records(db, r, r.scoped)
	if err != nil {
		return nil, err
	}
	rows, err := usageQuery(src, []string{"project_id"}, false)
	if err != nil {
		return nil, err
	}
	out := map[uint]*Usage{}
	for _, row := range rows {
		id := parseID(row.K1)
		u := out[id]
		if u == nil {
			u = NewUsage()
			out[id] = u
		}
		u.add(row)
	}
	return out, nil
}

// DailyByProject is each covered project's daily spend over r.
func DailyByProject(db *gorm.DB, r Range) (map[uint][]DailyPoint, error) {
	src, err := records(db, r, r.scoped)
	if err != nil {
		return nil, err
	}
	rows, err := usageQuery(src, []string{"project_id"}, true)
	if err != nil {
		return nil, err
	}
	byProject := map[uint][]usageRow{}
	for _, row := range rows {
		id := parseID(row.K1)
		byProject[id] = append(byProject[id], row)
	}
	out := map[uint][]DailyPoint{}
	for id, list := range byProject {
		out[id] = DailyOf(r, list)
	}
	return out, nil
}

// UnattributedUsage is the usage of r's records charged to no project.
func UnattributedUsage(db *gorm.DB, r Range) (*Usage, error) {
	return sumUsage(db, r, func(q *gorm.DB) *gorm.DB { return q.Where("project_id IS NULL") })
}

func sumUsage(db *gorm.DB, r Range, narrow func(*gorm.DB) *gorm.DB) (*Usage, error) {
	src, err := records(db, r, narrow)
	if err != nil {
		return nil, err
	}
	rows, err := usageQuery(src, nil, false)
	if err != nil {
		return nil, err
	}
	u := NewUsage()
	for _, row := range rows {
		u.add(row)
	}
	return u, nil
}

// ProjectUsage is one project's figures over r: in all, daily, by App (the
// key of member figures: a member's figures are their member App's), and
// by model (LLM and model name).
type ProjectUsage struct {
	Total   *Usage
	Daily   []DailyPoint
	ByApp   map[uint]*Usage
	ByModel []ModelRow
	// ByModelDaily and ByAppDaily are the daily rows per model and per App,
	// for the stacked series.
	byModelDaily map[modelKey][]usageRow
	byAppDaily   map[uint][]usageRow
}

type modelKey struct {
	llmID uint
	model string
}

// ReadProjectUsage reads one project's figures over r.
func ReadProjectUsage(db *gorm.DB, projectID uint, r Range) (*ProjectUsage, error) {
	return readUsage(db, r, func(q *gorm.DB) *gorm.DB { return q.Where("project_id = ?", projectID) })
}

// ReadAppUsage reads the figures over r of one App's records charged to
// the project (a member's drill-down: their member App).
func ReadAppUsage(db *gorm.DB, projectID, appID uint, r Range) (*ProjectUsage, error) {
	return readUsage(db, r, func(q *gorm.DB) *gorm.DB {
		return q.Where("project_id = ? AND app_id = ?", projectID, appID)
	})
}

// OutsideUsage is a user's figures over r charged to no project: records
// of their own Apps and their chat.
func OutsideUsage(db *gorm.DB, userID uint, r Range) (*Usage, error) {
	return sumUsage(db, r, func(q *gorm.DB) *gorm.DB { return q.Where("project_id IS NULL AND user_id = ?", userID) })
}

func readUsage(db *gorm.DB, r Range, narrow func(*gorm.DB) *gorm.DB) (*ProjectUsage, error) {
	src, err := records(db, r, narrow)
	if err != nil {
		return nil, err
	}
	out := &ProjectUsage{Total: NewUsage(), ByApp: map[uint]*Usage{},
		byModelDaily: map[modelKey][]usageRow{}, byAppDaily: map[uint][]usageRow{}}

	appRows, err := usageQuery(src, []string{"app_id"}, true)
	if err != nil {
		return nil, err
	}
	for _, row := range appRows {
		out.Total.add(row)
		id := parseID(row.K1)
		u := out.ByApp[id]
		if u == nil {
			u = NewUsage()
			out.ByApp[id] = u
		}
		u.add(row)
		out.byAppDaily[id] = append(out.byAppDaily[id], row)
	}
	out.Daily = DailyOf(r, appRows)

	modelRows, err := usageQuery(src, []string{"llm_id", "COALESCE(name, '')"}, true)
	if err != nil {
		return nil, err
	}
	byModel := map[modelKey]*Usage{}
	for _, row := range modelRows {
		k := modelKey{llmID: parseID(row.K1), model: row.K2}
		u := byModel[k]
		if u == nil {
			u = NewUsage()
			byModel[k] = u
		}
		u.add(row)
		out.byModelDaily[k] = append(out.byModelDaily[k], row)
	}
	llmIDs := map[uint]bool{}
	for k := range byModel {
		llmIDs[k.llmID] = true
	}
	names, err := namesOf(db, "llms", llmIDs)
	if err != nil {
		return nil, err
	}
	for k, u := range byModel {
		row := ModelRow{LLMID: k.llmID, LLMName: names[k.llmID], Model: k.model, Usage: *u,
			AvgCostPerRequest: map[string]float64{}}
		if u.Requests > 0 {
			for cur, v := range u.Spent {
				row.AvgCostPerRequest[cur] = v / float64(u.Requests)
			}
		}
		out.ByModel = append(out.ByModel, row)
	}
	sort.Slice(out.ByModel, func(i, j int) bool {
		a, b := out.ByModel[i], out.ByModel[j]
		if sa, sb := sortAmount(a.Spent), sortAmount(b.Spent); sa != sb {
			return sa > sb
		}
		if a.LLMID != b.LLMID {
			return a.LLMID < b.LLMID
		}
		return a.Model < b.Model
	})
	return out, nil
}

// ModelStacks is the daily series stacked by model: the top SeriesTop
// models by spend (ByModel's order), then "other".
func (u *ProjectUsage) ModelStacks(r Range) []SeriesStack {
	var out []SeriesStack
	var rest []usageRow
	for i, m := range u.ByModel {
		rows := u.byModelDaily[modelKey{llmID: m.LLMID, model: m.Model}]
		if i < SeriesTop {
			label := m.Model
			if m.LLMName != "" {
				label = m.LLMName + ": " + m.Model
			}
			out = append(out, SeriesStack{Key: strconv.FormatUint(uint64(m.LLMID), 10) + ":" + m.Model, Label: label, Daily: DailyOf(r, rows)})
			continue
		}
		rest = append(rest, rows...)
	}
	if len(rest) > 0 {
		out = append(out, SeriesStack{Key: "other", Label: "Other", Daily: DailyOf(r, rest)})
	}
	return out
}

// AppStacks is the daily series stacked by the given Apps (labels by App
// id, in order: the top SeriesTop by spend), with every other App's spend
// (pinned Apps, chat, removed members) as "other".
func (u *ProjectUsage) AppStacks(r Range, labels map[uint]string, keys map[uint]string) []SeriesStack {
	ids := make([]uint, 0, len(labels))
	for id := range labels {
		if u.ByApp[id] != nil {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := sortAmount(u.ByApp[ids[i]].Spent), sortAmount(u.ByApp[ids[j]].Spent)
		if a != b {
			return a > b
		}
		return ids[i] < ids[j]
	})
	if len(ids) > SeriesTop {
		ids = ids[:SeriesTop]
	}
	named := map[uint]bool{}
	var out []SeriesStack
	for _, id := range ids {
		named[id] = true
		out = append(out, SeriesStack{Key: keys[id], Label: labels[id], Daily: DailyOf(r, u.byAppDaily[id])})
	}
	var rest []usageRow
	for id, rows := range u.byAppDaily {
		if !named[id] {
			rest = append(rest, rows...)
		}
	}
	if len(rest) > 0 {
		out = append(out, SeriesStack{Key: "other", Label: "Other", Daily: DailyOf(r, rest)})
	}
	return out
}

// sortAmount orders by spend: the one currency's amount, or the sum when
// mixed (ordering only; never shown).
func sortAmount(spent map[string]float64) float64 {
	var s float64
	for _, v := range spent {
		s += v
	}
	return s
}

// Share is part as a percent of whole when both are in one and the same
// currency; nil otherwise.
func Share(part, whole map[string]float64) *float64 {
	pc, pv, pm := budget.SplitCurrency(part)
	wc, wv, wm := budget.SplitCurrency(whole)
	if pm != nil || wm != nil || wv <= 0 {
		return nil
	}
	if pc != "" && pc != wc {
		return nil
	}
	s := pv / wv * 100
	return &s
}

// ReadAccess is a project's access snapshot: its assets, with the privacy
// score of LLMs, tools and datasources, how many active members hold them
// and since when.
func ReadAccess(db *gorm.DB, projectID uint) ([]AccessRow, error) {
	sets, err := ReadAssets(db, []uint{projectID})
	if err != nil {
		return nil, err
	}
	var since []models.ProjectAsset
	if err := db.Where("project_id = ?", projectID).Find(&since).Error; err != nil {
		return nil, err
	}
	sinceOf := map[Asset]time.Time{}
	for _, a := range since {
		sinceOf[Asset{Type: a.AssetType, ID: a.AssetID}] = a.CreatedAt
	}
	var active int64
	if err := db.Model(&models.ProjectMember{}).
		Where("project_id = ? AND status = ?", projectID, models.ProjectMemberActive).Count(&active).Error; err != nil {
		return nil, err
	}
	scored := map[string]string{
		models.ProjectAssetLLM: "llms", models.ProjectAssetTool: "tools", models.ProjectAssetDatasource: "datasources",
	}
	ids := map[string][]uint{}
	for _, a := range sets[projectID] {
		if _, ok := scored[a.Type]; ok {
			if n, err := strconv.ParseUint(a.ID, 10, 32); err == nil {
				ids[a.Type] = append(ids[a.Type], uint(n))
			}
		}
	}
	scores := map[Asset]int{}
	for typ, list := range ids {
		var rows []struct {
			ID           uint
			PrivacyScore int
		}
		if err := db.Table(scored[typ]).Select("id, privacy_score").
			Where("id IN ? AND deleted_at IS NULL", list).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			scores[Asset{Type: typ, ID: strconv.FormatUint(uint64(r.ID), 10)}] = r.PrivacyScore
		}
	}
	out := make([]AccessRow, 0, len(sets[projectID]))
	for _, a := range sets[projectID] {
		row := AccessRow{Asset: a, Members: active, Since: sinceOf[Asset{Type: a.Type, ID: a.ID}].UTC()}
		if a.LeftOut != "" {
			row.Members = 0
		}
		if s, ok := scores[Asset{Type: a.Type, ID: a.ID}]; ok {
			row.PrivacyScore = &s
		}
		out = append(out, row)
	}
	return out, nil
}

// namesOf reads the name column of table's rows (deleted ones included).
func namesOf(db *gorm.DB, table string, ids map[uint]bool) (map[uint]string, error) {
	out := map[uint]string{}
	if len(ids) == 0 {
		return out, nil
	}
	list := make([]uint, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	var rows []struct {
		ID   uint
		Name string
	}
	if err := db.Table(table).Select("id, name").Where("id IN ?", list).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

func parseID(s string) uint {
	n, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return uint(n)
}
