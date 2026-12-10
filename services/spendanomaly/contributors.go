package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Contributor dimensions (DESIGN "Contributors").
const (
	DimModel           = "model"
	DimApp             = "app"
	DimLLM             = "llm"
	DimTokenType       = "token_type"
	DimUser            = "user"
	DimOnBehalfOf      = "on_behalf_of"
	DimActingAgent     = "acting_agent"
	DimInteractionType = "interaction_type"
	DimServiceTier     = "service_tier"

	// StudioChatName is the App value of chat traffic with no App (EC-17).
	StudioChatName = "Studio Chat"
	// OrgName is the org scope's name.
	OrgName = "Organization"

	maxContributors = 3
)

// scopeNames are the names and external IDs of the scopes that exist.
type scopeNames struct {
	apps, llms, teams map[uint]named
}

type named struct {
	Name       string
	ExternalID string
}

func (n scopeNames) lookup(k Key) (named, bool) {
	var v named
	var ok bool
	switch k.Type {
	case ScopeApp:
		v, ok = n.apps[k.ID]
	case ScopeLLM:
		v, ok = n.llms[k.ID]
	case ScopeTeam:
		v, ok = n.teams[k.ID]
	case ScopeOrg:
		return named{Name: OrgName}, true
	}
	return v, ok
}

func (n scopeNames) name(k Key) (string, bool) {
	v, ok := n.lookup(k)
	return v.Name, ok
}

func (n scopeNames) externalID(k Key) string {
	v, _ := n.lookup(k)
	return v.ExternalID
}

func loadScopeNames(ctx context.Context, db *gorm.DB) (scopeNames, error) {
	n := scopeNames{}
	load := func(model any, label string) (map[uint]named, error) {
		var rows []struct {
			ID         uint
			Name       string
			ExternalID string
		}
		if err := db.WithContext(ctx).Model(model).Select("id, name, external_id").Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("load %s names: %w", label, err)
		}
		out := make(map[uint]named, len(rows))
		for _, r := range rows {
			out[r.ID] = named{Name: r.Name, ExternalID: r.ExternalID}
		}
		return out, nil
	}
	var err error
	if n.apps, err = load(&models.App{}, "App"); err != nil {
		return n, err
	}
	if n.llms, err = load(&models.LLM{}, "LLM"); err != nil {
		return n, err
	}
	if n.teams, err = load(&models.Group{}, "Team"); err != nil {
		return n, err
	}
	return n, nil
}

type priceKey struct{ Model, Vendor string }

func loadPrices(ctx context.Context, db *gorm.DB) (map[priceKey]models.ModelPrice, error) {
	var rows []models.ModelPrice
	if err := db.WithContext(ctx).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load model prices: %w", err)
	}
	out := make(map[priceKey]models.ModelPrice, len(rows))
	for _, p := range rows {
		out[priceKey{p.ModelName, p.Vendor}] = p
	}
	return out, nil
}

// enrich computes the candidates' contributors, groups them (a parent
// explained by an anomalous App, or by an App muted for the window, is
// suppressed into the App's related scopes, EC-15/EC-16/EC-20) and adds
// the budget block.
//
// Every parent (Team, LLM, org) gets its breakdown, since grouping needs
// its top App; there are at most as many as Teams and LLMs plus one. Apps
// fill the rest of MaxContributors, largest excess first. Apps past the
// cap (a mass event) are recorded without contributors.
// It sets res.Candidates, res.ContributorsSkipped and res.Related: every
// suppressed parent is related to the App's anomaly, open or opened by
// this run, through the lifecycle. A muted App without one keeps no
// record of it (the relation is a no-op), and the suppressed parent's
// window gets no anomalous exclusion, as for any suppressed parent.
func (e *Evaluator) enrich(ctx context.Context, rc *runContext, cands []judged, res *RunResult) error {
	if len(cands) == 0 {
		return nil
	}
	apps := map[appKey]int{}
	var parents, appIdx []int
	for i, j := range cands {
		if j.cand.Scope.Type == ScopeApp {
			apps[appKey{j.cand.Scope.ID, j.cand.Currency}] = i
			appIdx = append(appIdx, i)
		} else {
			parents = append(parents, i)
		}
	}
	sort.SliceStable(appIdx, func(a, b int) bool {
		return cands[appIdx[a]].cand.Verdict.Excess > cands[appIdx[b]].cand.Verdict.Excess
	})
	room := max(e.cfg.MaxContributors-len(parents), 0)
	skipped := 0
	if len(appIdx) > room {
		skipped = len(appIdx) - room
		for _, i := range appIdx[room:] {
			cands[i].cand.Contributors = []Contributor{}
		}
		logger.Log.Warn().Int("candidates", skipped).Int("cap", e.cfg.MaxContributors).
			Time("window_start", cands[appIdx[0]].cand.Window.Start).
			Msg("Spend anomaly App candidates past the contributor cap are recorded without contributors")
		appIdx = appIdx[:room]
	}
	for _, i := range append(parents, appIdx...) {
		br, err := e.breakdown(ctx, rc, &cands[i])
		if err != nil {
			return err
		}
		cands[i].cand.Contributors = br.top(rc, cands[i].cand.Scope.Type)
		cands[i].topApp, cands[i].topAppExcess, cands[i].hasTopApp = br.topApp()
		cands[i].groupExcess = cands[i].cand.Verdict.Excess
		if cands[i].cand.Type == TypeEarlySignal {
			// The verdict's excess is on the projected day; the breakdown
			// compares the day so far.
			cands[i].groupExcess = br.excess(DimApp)
		}
	}

	var open map[appKey]bool
	suppressed := make([]bool, len(cands))
	for _, i := range parents {
		j := &cands[i]
		if !j.hasTopApp || j.groupExcess <= 0 || j.topAppExcess < groupShare*j.groupExcess {
			continue
		}
		parent := RelatedScope{Type: string(j.cand.Scope.Type), ID: j.cand.Scope.ID, Name: j.cand.Scope.Name}
		app := appKey{j.topApp, j.cand.Currency}
		if k, ok := apps[app]; ok {
			// On the candidate too, so the opened event carries it.
			cands[k].cand.RelatedScopes = append(cands[k].cand.RelatedScopes, parent)
		} else if !rc.mutedFor(Key{Type: ScopeApp, ID: app.ID}, j.cand) {
			// Not a candidate: the App groups the parent if it has an open
			// anomaly, or (the branch above) if it is muted for the
			// window, since a mute's spend is planned (.124).
			if open == nil {
				var err error
				if open, err = e.openApps(ctx); err != nil {
					return err
				}
			}
			if !open[app] {
				continue
			}
		}
		suppressed[i] = true
		res.Related = append(res.Related, Relation{Scope: Key{Type: ScopeApp, ID: app.ID}, Currency: app.Currency, Related: parent})
	}
	out := make([]Candidate, 0, len(cands))
	for i, j := range cands {
		if suppressed[i] {
			continue
		}
		b, err := e.budgetFor(ctx, rc, j.cand)
		if err != nil {
			return err
		}
		j.cand.Budget = b
		out = append(out, j.cand)
	}
	res.Candidates, res.ContributorsSkipped = out, skipped
	return nil
}

// appKey is an App in a currency.
type appKey struct {
	ID       uint
	Currency string
}

// openApps are the Apps with an open or acknowledged anomaly, per currency.
func (e *Evaluator) openApps(ctx context.Context) (map[appKey]bool, error) {
	var rows []struct {
		ScopeID  uint
		Currency string
	}
	err := e.cfg.DB.WithContext(ctx).Model(&models.SpendAnomaly{}).Select("scope_id, currency").
		Where("scope_type = ? AND status IN ?", string(ScopeApp),
			[]string{models.SpendAnomalyStatusOpen, models.SpendAnomalyStatusAcknowledged}).
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("load open App anomalies: %w", err)
	}
	out := map[appKey]bool{}
	for _, r := range rows {
		out[appKey{r.ScopeID, r.Currency}] = true
	}
	return out, nil
}

// breakdownAcc is one dimension value's metric in the window and in each
// baseline sample.
type breakdownAcc struct {
	actual  float64
	samples []float64
}

type breakdown struct {
	n    int // baseline samples
	dims map[string]map[string]*breakdownAcc
}

func (b *breakdown) add(dim, value string, bucket int, v float64) {
	if value == "" || v == 0 {
		return
	}
	if b.dims[dim] == nil {
		b.dims[dim] = map[string]*breakdownAcc{}
	}
	a := b.dims[dim][value]
	if a == nil {
		a = &breakdownAcc{samples: make([]float64, b.n)}
		b.dims[dim][value] = a
	}
	if bucket == 0 {
		a.actual += v
	} else {
		a.samples[bucket-1] += v
	}
}

func (a *breakdownAcc) expected() float64 { return detect.Median(a.samples) }

// top returns the 3 values with the largest excess (actual − expected)
// across the dimensions that apply to the scope. A dimension with one value
// (every request on the same model, say) carries the whole excess and
// explains nothing, so values of dimensions with several values come first;
// one-value dimensions only fill the remaining places.
func (b *breakdown) top(rc *runContext, scope ScopeType) []Contributor {
	type item struct {
		c           Contributor
		excess      float64
		informative bool
	}
	var items []item
	for dim, values := range b.dims {
		if (dim == DimApp && scope == ScopeApp) || (dim == DimLLM && scope == ScopeLLM) {
			continue
		}
		for v, a := range values {
			exp := a.expected()
			if excess := a.actual - exp; excess > 0 {
				items = append(items, item{Contributor{Dimension: dim, Value: displayValue(rc, dim, v), Expected: exp, Actual: a.actual}, excess, len(values) > 1})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.informative != b.informative {
			return a.informative
		}
		if a.excess != b.excess {
			return a.excess > b.excess
		}
		if a.c.Dimension != b.c.Dimension {
			return a.c.Dimension < b.c.Dimension
		}
		return a.c.Value < b.c.Value
	})
	var out []Contributor
	for i := 0; i < len(items) && i < maxContributors; i++ {
		out = append(out, items[i].c)
	}
	return out
}

// excess is the dimension's total excess: its values' actual minus their
// expected.
func (b *breakdown) excess(dim string) float64 {
	var sum float64
	for _, a := range b.dims[dim] {
		sum += a.actual - a.expected()
	}
	return sum
}

// topApp is the App with the largest excess in the breakdown (not Studio
// Chat, which has no App scope).
func (b *breakdown) topApp() (uint, float64, bool) {
	var best uint
	bestExcess, found := 0.0, false
	for v, a := range b.dims[DimApp] {
		id, err := strconv.ParseUint(v, 10, 64)
		if err != nil || id == 0 {
			continue
		}
		if excess := a.actual - a.expected(); !found || excess > bestExcess || (excess == bestExcess && uint(id) < best) {
			best, bestExcess, found = uint(id), excess, true
		}
	}
	return best, bestExcess, found
}

func displayValue(rc *runContext, dim, v string) string {
	switch dim {
	case DimApp:
		if v == "0" {
			return StudioChatName
		}
		id, _ := strconv.ParseUint(v, 10, 64)
		if n, ok := rc.names.apps[uint(id)]; ok && n.Name != "" {
			return n.Name
		}
	case DimLLM:
		id, _ := strconv.ParseUint(v, 10, 64)
		if n, ok := rc.names.llms[uint(id)]; ok && n.Name != "" {
			return n.Name
		}
	}
	return v
}

// breakdown reads a candidate's raw records in its window and baseline
// windows (indexed time scans on the scope) and sums its metric per
// dimension value.
func (e *Evaluator) breakdown(ctx context.Context, rc *runContext, j *judged) (*breakdown, error) {
	db := e.cfg.DB.WithContext(ctx)
	ranges := [][2]time.Time{{j.from, j.to}}
	for _, s := range j.starts {
		ranges = append(ranges, [2]time.Time{s, s.Add(j.to.Sub(j.from))})
	}
	key, arg := recordTimeKey(db)
	var cases, where strings.Builder
	var caseArgs, whereArgs []any
	lo, hi := ranges[0][0], ranges[0][1]
	cases.WriteString("CASE")
	for i, r := range ranges {
		cases.WriteString(" WHEN " + key + " >= ? AND " + key + " < ? THEN " + strconv.Itoa(i))
		caseArgs = append(caseArgs, arg(r[0]), arg(r[1]))
		if i > 0 {
			where.WriteString(" OR ")
		}
		where.WriteString("(" + key + " >= ? AND " + key + " < ?)")
		whereArgs = append(whereArgs, arg(r[0]), arg(r[1]))
		if r[0].Before(lo) {
			lo = r[0]
		}
		if r[1].After(hi) {
			hi = r[1]
		}
	}
	cases.WriteString(" END")
	conds := []string{"(" + where.String() + ")", budget.CurrencySQL + " = ?"}
	args := append(caseArgs, whereArgs...)
	args = append(args, j.cand.Currency)
	if db.Dialector.Name() == "postgres" {
		conds = append(conds, "deleted_at IS NULL")
	} else {
		// As in recomputeQuery: keep idx_llm_chat_records_time in use.
		conds = append(conds, "+deleted_at IS NULL", "time_stamp >= ? AND time_stamp < ?")
		args = append(args, lo.Add(-sqliteZoneSlack), hi.Add(sqliteZoneSlack))
	}
	switch j.cand.Scope.Type {
	case ScopeApp:
		conds, args = append(conds, "app_id = ?"), append(args, j.cand.Scope.ID)
	case ScopeLLM:
		conds, args = append(conds, "llm_id = ?"), append(args, j.cand.Scope.ID)
	case ScopeTeam:
		conds, args = append(conds, "team_id = ?"), append(args, j.cand.Scope.ID)
	}
	cols := "name, vendor, app_id, llm_id, user_id, on_behalf_of, acting_agent, interaction_type, service_tier"
	sql := "SELECT " + cases.String() + " AS bucket, " + cols + ", " +
		"SUM(cost) AS cost, SUM(prompt_tokens) AS prompt, SUM(response_tokens) AS response, " +
		"SUM(cache_read_prompt_tokens) AS cache_read, SUM(cache_write_prompt_tokens) AS cache_write, COUNT(*) AS requests " +
		"FROM llm_chat_records WHERE " + strings.Join(conds, " AND ") + " GROUP BY bucket, " + cols
	var rows []struct {
		Bucket          int
		Name            string
		Vendor          string
		AppID           uint
		LLMID           uint `gorm:"column:llm_id"`
		UserID          uint
		OnBehalfOf      string
		ActingAgent     string
		InteractionType string
		ServiceTier     string
		Cost            float64
		Prompt          float64
		Response        float64
		CacheRead       float64
		CacheWrite      float64
		Requests        float64
	}
	if err := db.Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("load spend anomaly contributors: %w", err)
	}
	b := &breakdown{n: len(j.starts), dims: map[string]map[string]*breakdownAcc{}}
	m := j.cand.Metric
	for _, r := range rows {
		var v float64
		switch m {
		case detect.MetricCost:
			v = r.Cost
		case detect.MetricTokens:
			v = r.Prompt + r.Response
		default:
			v = r.Requests
		}
		b.add(DimModel, r.Name, r.Bucket, v)
		b.add(DimApp, strconv.FormatUint(uint64(r.AppID), 10), r.Bucket, v)
		b.add(DimLLM, strconv.FormatUint(uint64(r.LLMID), 10), r.Bucket, v)
		if r.UserID != 0 {
			b.add(DimUser, strconv.FormatUint(uint64(r.UserID), 10), r.Bucket, v)
		}
		b.add(DimOnBehalfOf, r.OnBehalfOf, r.Bucket, v)
		b.add(DimActingAgent, r.ActingAgent, r.Bucket, v)
		b.add(DimInteractionType, r.InteractionType, r.Bucket, v)
		b.add(DimServiceTier, r.ServiceTier, r.Bucket, v)
		switch m {
		case detect.MetricCost:
			// Cost split by token type at the model's price (×10000).
			if p, ok := rc.prices[priceKey{r.Name, r.Vendor}]; ok {
				b.add(DimTokenType, "prompt", r.Bucket, r.Prompt*p.CPIT*detect.CostScale)
				b.add(DimTokenType, "response", r.Bucket, r.Response*p.CPT*detect.CostScale)
				b.add(DimTokenType, "cache_read", r.Bucket, r.CacheRead*p.CacheReadPT*detect.CostScale)
				b.add(DimTokenType, "cache_write", r.Bucket, r.CacheWrite*p.CacheWritePT*detect.CostScale)
			}
		case detect.MetricTokens:
			b.add(DimTokenType, "prompt", r.Bucket, r.Prompt)
			b.add(DimTokenType, "response", r.Bucket, r.Response)
		}
	}
	return b, nil
}

// recordTimeKey is how llm_chat_records rows are compared with whole-hour
// bounds: time_stamp on Postgres, the UTC hour bucket on SQLite (text in the
// writer's zone, as in hourRangeSQL).
func recordTimeKey(db *gorm.DB) (string, func(time.Time) any) {
	if db.Dialector.Name() == "postgres" {
		return "time_stamp", func(t time.Time) any { return t }
	}
	return hourBucketSQL(db), func(t time.Time) any { return t.UTC().Format(hourBucketLayout) }
}

// budgetFor is the candidate's budget block: whether its App, LLM or Team
// has a budget, the limit and the share of it used in the current period
// (from the rollups, in the candidate's currency).
func (e *Evaluator) budgetFor(ctx context.Context, rc *runContext, c Candidate) (*Budget, error) {
	db := e.cfg.DB.WithContext(ctx)
	var row struct {
		MonthlyBudget   *float64
		BudgetStartDate *time.Time
		BudgetPeriod    string
	}
	var err error
	switch c.Scope.Type {
	case ScopeApp:
		err = db.Model(&models.App{}).Select("monthly_budget, budget_start_date, budget_period").Where("id = ?", c.Scope.ID).Take(&row).Error
	case ScopeLLM:
		err = db.Model(&models.LLM{}).Select("monthly_budget, budget_start_date, budget_period").Where("id = ?", c.Scope.ID).Take(&row).Error
	case ScopeTeam:
		err = db.Model(&models.TeamBudget{}).Select("monthly_budget, budget_start_date, budget_period").Where("group_id = ?", c.Scope.ID).Take(&row).Error
	default:
		return &Budget{}, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && row.MonthlyBudget == nil) {
		return &Budget{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load %s budget: %w", c.Scope.Type, err)
	}
	limit := *row.MonthlyBudget
	out := &Budget{HasBudget: true, Limit: &limit}
	if limit <= 0 {
		return out, nil
	}
	start, _ := budget.Period(budget.PeriodKind(row.BudgetPeriod), row.BudgetStartDate, rc.at)
	var spent float64
	err = db.Model(&models.SpendRollupHour{}).Select("COALESCE(SUM(cost), 0)").
		Where("scope_type = ? AND scope_id = ? AND currency = ? AND hour >= ? AND hour < ?",
			string(c.Scope.Type), c.Scope.ID, c.Currency, start.UTC().Truncate(hour), rc.at).
		Scan(&spent).Error
	if err != nil {
		return nil, fmt.Errorf("sum %s budget spend: %w", c.Scope.Type, err)
	}
	pct := spent / detect.CostScale / limit * 100
	out.PctUsed = &pct
	return out, nil
}
