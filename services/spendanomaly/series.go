package spendanomaly

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// series is one scope's spend in one currency: what the evaluator judges.
type series struct {
	Scope    Key
	Currency string
}

// usage is a window's totals.
type usage struct {
	Cost     float64
	Tokens   float64
	Requests float64
}

func (u usage) add(v usage) usage {
	return usage{Cost: u.Cost + v.Cost, Tokens: u.Tokens + v.Tokens, Requests: u.Requests + v.Requests}
}

// of returns the usage's value for a metric.
func (u usage) of(m Metric) float64 {
	switch m {
	case detect.MetricCost:
		return u.Cost
	case detect.MetricTokens:
		return u.Tokens
	}
	return u.Requests
}

// buckets maps a series to its usage per window start.
type buckets map[series]map[time.Time]usage

func (b buckets) get(s series, start time.Time) usage { return b[s][start] }

// loadBuckets sums the rollup hours of every series into the windows
// [start, start+length) for each start, in one query. Windows must not
// overlap.
func loadBuckets(ctx context.Context, db *gorm.DB, starts []time.Time, length time.Duration) (buckets, error) {
	starts = uniqueTimes(starts)
	if len(starts) == 0 {
		return buckets{}, nil
	}
	var cases, where strings.Builder
	var caseArgs, whereArgs []any
	cases.WriteString("CASE")
	for i, s := range starts {
		cases.WriteString(" WHEN hour >= ? AND hour < ? THEN " + strconv.Itoa(i))
		caseArgs = append(caseArgs, s, s.Add(length))
		if i > 0 {
			where.WriteString(" OR ")
		}
		where.WriteString("(hour >= ? AND hour < ?)")
		whereArgs = append(whereArgs, s, s.Add(length))
	}
	cases.WriteString(" END")
	sql := "SELECT scope_type, scope_id, currency, " + cases.String() + " AS bucket, " +
		"SUM(cost) AS cost, SUM(prompt_tokens + response_tokens) AS tokens, SUM(requests) AS requests " +
		"FROM spend_rollup_hours WHERE " + where.String() +
		" GROUP BY scope_type, scope_id, currency, bucket"
	var rows []struct {
		ScopeType string
		ScopeID   uint
		Currency  string
		Bucket    int
		Cost      float64
		Tokens    float64
		Requests  float64
	}
	if err := db.WithContext(ctx).Raw(sql, append(caseArgs, whereArgs...)...).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("load spend rollups: %w", err)
	}
	out := buckets{}
	for _, r := range rows {
		s := series{Scope: Key{Type: ScopeType(r.ScopeType), ID: r.ScopeID}, Currency: r.Currency}
		if out[s] == nil {
			out[s] = map[time.Time]usage{}
		}
		out[s][starts[r.Bucket]] = usage{Cost: r.Cost, Tokens: r.Tokens, Requests: r.Requests}
	}
	return out, nil
}

// loadFirstSeen returns the start of each series' first rollup hour.
func loadFirstSeen(ctx context.Context, db *gorm.DB) (map[series]time.Time, error) {
	rows, err := db.WithContext(ctx).Raw("SELECT scope_type, scope_id, currency, MIN(hour) " +
		"FROM spend_rollup_hours GROUP BY scope_type, scope_id, currency").Rows()
	if err != nil {
		return nil, fmt.Errorf("load first spend per scope: %w", err)
	}
	defer rows.Close()
	out := map[series]time.Time{}
	for rows.Next() {
		var typ, currency string
		var id uint
		var first any
		if err := rows.Scan(&typ, &id, &currency, &first); err != nil {
			return nil, fmt.Errorf("read first spend per scope: %w", err)
		}
		t, err := dbTime(first)
		if err != nil {
			return nil, err
		}
		out[series{Scope: Key{Type: ScopeType(typ), ID: id}, Currency: currency}] = t
	}
	return out, rows.Err()
}

// sumSince returns each series' cost in the rollup hours [from, to).
func sumSince(ctx context.Context, db *gorm.DB, from, to time.Time) (map[series]float64, error) {
	var rows []struct {
		ScopeType string
		ScopeID   uint
		Currency  string
		Cost      float64
	}
	err := db.WithContext(ctx).Model(&models.SpendRollupHour{}).
		Select("scope_type, scope_id, currency, SUM(cost) AS cost").
		Where("hour >= ? AND hour < ?", from, to).
		Group("scope_type").Group("scope_id").Group("currency").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("sum recent spend: %w", err)
	}
	out := make(map[series]float64, len(rows))
	for _, r := range rows {
		out[series{Scope: Key{Type: ScopeType(r.ScopeType), ID: r.ScopeID}, Currency: r.Currency}] = r.Cost
	}
	return out, nil
}

func uniqueTimes(ts []time.Time) []time.Time {
	seen := make(map[time.Time]bool, len(ts))
	out := make([]time.Time, 0, len(ts))
	for _, t := range ts {
		t = t.UTC()
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// dbTimeLayouts are the forms a timestamp read back without its column type
// (an aggregate on SQLite) can take.
var dbTimeLayouts = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05-07:00",
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
}

// dbTime reads a timestamp scanned into any, in UTC.
func dbTime(v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t.UTC(), nil
	case []byte:
		return dbTime(string(t))
	case string:
		for _, l := range dbTimeLayouts {
			if p, err := time.Parse(l, t); err == nil {
				return p.UTC(), nil
			}
		}
		return time.Time{}, fmt.Errorf("unreadable timestamp %q", t)
	}
	return time.Time{}, fmt.Errorf("unreadable timestamp %v (%T)", v, v)
}

// normaliseCurrency is budget.CurrencySQL in Go: empty is USD, upper case.
func normaliseCurrency(c string) string {
	if c == "" {
		return "USD"
	}
	return strings.ToUpper(c)
}
