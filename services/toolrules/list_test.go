package toolrules

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func ids(rows []models.ToolDecision) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, strings.TrimRight(r.DecisionID, "0"))
	}
	return out
}

func TestList_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC().Truncate(time.Microsecond)
		add := func(id string, user uint, agent string, change func(*Decision)) {
			t.Helper()
			d := report(id+strings.Repeat("0", 16), now)
			change(d)
			got, err := Save(db, Client{UserID: user, AgentType: agent}, []*Decision{d}, now)
			require.NoError(t, err)
			require.Equal(t, Result{Stored: 1}, got)
		}
		add("a", 1, "codex", func(*Decision) {})
		add("b", 2, "codex", func(d *Decision) { d.Outcome, d.SessionID = "allow", "other" })
		add("c", 1, "claude_code", func(d *Decision) { d.Outcome, d.Mode, d.PackID, d.RuleID, d.Gap = "", "", "", "", "not_evaluable" })
		add("d", 1, "codex", func(d *Decision) { d.PackID, d.DecidedAt = "sales", now.Add(-time.Second) })
		add("e", 1, "codex", func(d *Decision) { d.RuleID, d.Gap, d.DecidedAt = "rm", "rollback", now.Add(-time.Minute) })

		none, deny := "", "deny"
		for name, tc := range map[string]struct {
			f    Filter
			want []string
		}{
			"all, newest first": {Filter{}, []string{"c", "b", "a", "d", "e"}},
			"user":              {Filter{UserID: 2}, []string{"b"}},
			"agent type":        {Filter{AgentType: "claude_code"}, []string{"c"}},
			"session":           {Filter{SessionID: "other"}, []string{"b"}},
			"pack":              {Filter{PackID: "sales"}, []string{"d"}},
			"rule":              {Filter{RuleID: "rm"}, []string{"e"}},
			"rule of a pack":    {Filter{PackID: "sales", RuleID: "rm"}, []string{}},
			"outcome":           {Filter{Outcome: &deny}, []string{"a", "d", "e"}},
			"no outcome":        {Filter{Outcome: &none}, []string{"c"}},
			"any gap":           {Filter{Gap: GapAny}, []string{"c", "e"}},
			"no gap":            {Filter{Gap: GapNone}, []string{"b", "a", "d"}},
			"one gap":           {Filter{Gap: "rollback"}, []string{"e"}},
			"together":          {Filter{UserID: 1, AgentType: "codex", Outcome: &deny, Gap: GapNone}, []string{"a", "d"}},
			"from is in it":     {Filter{From: now.Add(-time.Second)}, []string{"c", "b", "a", "d"}},
			"to is not":         {Filter{To: now}, []string{"d", "e"}},
		} {
			f := tc.f
			if f.From.IsZero() {
				f.From = now.Add(-time.Hour)
			}
			if f.To.IsZero() {
				f.To = now.Add(time.Hour)
			}
			rows, next, err := List(db, f, nil, 10)
			require.NoError(t, err, name)
			assert.Equal(t, tc.want, ids(rows), name)
			assert.Nil(t, next, name)

			// The same in pages, also within one time.
			var paged []string
			var after *Cursor
			for range 10 {
				rows, next, err := List(db, f, after, 2)
				require.NoError(t, err, name)
				paged = append(paged, ids(rows)...)
				if after = next; next == nil {
					break
				}
				assert.Len(t, rows, 2, name)
				after, err = ParseCursor(next.String())
				require.NoError(t, err)
				assert.Equal(t, next, after)
			}
			assert.ElementsMatch(t, tc.want, paged, name)
			assert.Equal(t, fmt.Sprint(tc.want), fmt.Sprint(append([]string{}, paged...)), name)
		}
	})
}

func TestParseCursor(t *testing.T) {
	for _, bad := range []string{"", "x", "1", "1.", "a.abcdefghijklmnop", "1.abc", "1.abcdefghijklmno'p", "99999999999999999999.abcdefghijklmnop",
		"9223372036854775807.abcdefghijklmnop", "-1.abcdefghijklmnop"} {
		_, err := ParseCursor(bad)
		assert.Error(t, err, bad)
	}
}

// The list reads the days it is asked for and no others, and stops after a
// page, with a million decisions in the table.
func TestList_OnlyItsDays_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e != pgtest.Postgres {
			t.Skip("only Postgres has partitions")
		}
		tables(t, db)
		const days, perDay, users = 5, 200_000, 500
		today := time.Now().UTC().Truncate(24 * time.Hour)
		// The days ahead have partitions already.
		require.NoError(t, db.Exec(`INSERT INTO tool_decisions
			(decision_id, decided_at, received_at, user_id, agent_type, session_id, tool_kind, pack_id, pack_version, rule_id, outcome, mode, gap)
			SELECT 'decision-' || d || '-' || lpad(i::text, 8, '0'), ?::timestamptz + d * interval '1 day' + i * interval '400 milliseconds', now(),
				i % ?, CASE i % 3 WHEN 0 THEN 'claude_code' ELSE 'codex' END, 'session-' || i / 50, 'shell', 'eng', '1', 'rule-' || i % 20,
				CASE i % 10 WHEN 0 THEN 'deny' WHEN 1 THEN '' ELSE 'allow' END, 'enforce', CASE i % 10 WHEN 1 THEN 'not_evaluable' ELSE '' END
			FROM generate_series(0, ?::int - 1) d, generate_series(0, ?::int - 1) i`, today, users, days, perDay).Error)
		require.NoError(t, models.EnsureConcurrentIndex(t.Context(), db, ruleIndex(t)))
		require.NoError(t, db.Exec("ANALYZE tool_decisions").Error)

		day := today.AddDate(0, 0, 2)
		partition := func(d time.Time) string {
			var name string
			require.NoError(t, db.Raw("SELECT tableoid::regclass::text FROM tool_decisions WHERE decided_at >= ? AND decided_at < ? LIMIT 1", d, d.AddDate(0, 0, 1)).Scan(&name).Error)
			require.NotEmpty(t, name)
			return name
		}
		mine, others := partition(day), []string{}
		for d := range days {
			if name := partition(today.AddDate(0, 0, d)); name != mine {
				others = append(others, name)
			}
		}
		require.Len(t, others, days-1)

		var mode string // of the last query
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("plan_mode", func(tx *gorm.DB) {
			if tx.Statement.Table == "tool_decisions" && !tx.DryRun {
				require.NoError(t, tx.Statement.ConnPool.QueryRowContext(t.Context(), "SHOW plan_cache_mode").Scan(&mode))
			}
		}))
		deny := "deny"
		f := Filter{From: day, To: day.AddDate(0, 0, 1)}
		with := func(change func(*Filter)) Filter { g := f; change(&g); return g }
		for name, f := range map[string]Filter{
			"all":        f,
			"user":       with(func(f *Filter) { f.UserID = 7 }),
			"agent type": with(func(f *Filter) { f.AgentType = "codex" }),
			"session":    with(func(f *Filter) { f.SessionID = "session-9" }),
			"rule":       with(func(f *Filter) { f.PackID, f.RuleID = "eng", "rule-7" }),
			"pack":       with(func(f *Filter) { f.PackID = "eng" }),
			"no matches": with(func(f *Filter) { f.PackID, f.RuleID = "eng", "rule-never" }),
			"outcome":    with(func(f *Filter) { f.Outcome = &deny }),
			"gap":        with(func(f *Filter) { f.Gap = GapAny }),
			// A cursor bounds the days as well.
			"next page": {From: day, To: today.AddDate(0, 0, days)},
		} {
			var after *Cursor
			if name == "next page" {
				after = &Cursor{DecidedAt: day.Add(12 * time.Hour), ID: "decision-2-00108000"}
			}
			var plan []string
			sql := db.ToSQL(func(tx *gorm.DB) *gorm.DB { return list(tx, f, after, 50).Find(&[]models.ToolDecision{}) })
			require.NoError(t, db.Raw("EXPLAIN (ANALYZE, BUFFERS) "+sql).Scan(&plan).Error)
			text := strings.Join(plan, "\n")
			assert.Contains(t, text, mine, name)
			assert.NotContains(t, text, "Seq Scan", "%s\n%s", name, text)
			if name == "no matches" {
				assert.Contains(t, text, models.ToolDecisionRuleIndex, text)
			}
			for _, other := range others {
				assert.NotContains(t, text, other+" ", "%s\n%s", name, text)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			rows, _, err := List(db.WithContext(ctx), f, after, 50)
			cancel()
			require.NoError(t, err, name)
			assert.Equal(t, f.PackID != "" || f.RuleID != "", mode == "force_custom_plan", name)
			if name == "no matches" {
				assert.Empty(t, rows)
				continue
			}
			assert.Len(t, rows, 50, name)
		}
	})
}

func ruleIndex(t *testing.T) models.ConcurrentIndex {
	t.Helper()
	i := slices.IndexFunc(models.ConcurrentIndexes, func(i models.ConcurrentIndex) bool { return i.Name == models.ToolDecisionRuleIndex })
	require.GreaterOrEqual(t, i, 0)
	return models.ConcurrentIndexes[i]
}

// Partitions made after the index was built have it too.
func TestRuleIndex_LaterPartitions_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	tables(t, db)
	require.NoError(t, models.EnsureConcurrentIndex(t.Context(), db, ruleIndex(t)))
	partitions := func() (names []string) {
		require.NoError(t, db.Raw("SELECT inhrelid::regclass::text FROM pg_inherits WHERE inhparent = 'tool_decisions'::regclass ORDER BY 1").Scan(&names).Error)
		return names
	}
	before := partitions()
	last := before[len(before)-1]
	require.NoError(t, db.Exec("DROP TABLE "+last).Error)
	tables(t, db)
	assert.Equal(t, before, partitions())
	var valid int64
	require.NoError(t, db.Raw(`SELECT count(*) FROM pg_index x JOIN pg_inherits a ON a.inhrelid = x.indexrelid
		WHERE x.indrelid = ?::regclass AND a.inhparent = ?::regclass AND x.indisvalid`, last, models.ToolDecisionRuleIndex).Scan(&valid).Error)
	assert.EqualValues(t, 1, valid)
}
