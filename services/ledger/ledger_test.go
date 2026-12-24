package ledger

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type leader struct{ leads atomic.Bool }

func (l *leader) IsLeader() bool          { return l.leads.Load() }
func (l *leader) OnLeading(func()) func() { return func() {} }

func leading() *leader {
	l := &leader{}
	l.leads.Store(true)
	return l
}

func today() time.Time { return time.Now().UTC().Truncate(24 * time.Hour) }

// callAt is a call with blocks rows.
func callAt(at time.Time, blocks int) *models.LedgerCallRows {
	id, _ := uuid.NewV7()
	h := []byte(strings.Repeat("h", 16))
	c := &models.LedgerCallRows{Call: &models.LedgerCall{
		CallID: id[:], CalledAt: at, RequestID: "r", AppID: 1, UserID: 2, SessionID: "s", LLMID: 3, Vendor: "anthropic", Model: "m",
		WireFormat: contextledger.FormatAnthropic, FPVersion: contextledger.FPVersion, KeyID: 1, TaxonomyVersionID: 1,
		Delta: contextledger.DeltaFirst, StaticCallID: id[:], MessageBlocks: blocks,
		StaticSet: h, StaticDigest: h, ChainHash: h, SettingsDigest: h,
	}}
	for i := range blocks {
		c.Blocks = append(c.Blocks, &models.LedgerBlock{CallID: id[:], CalledAt: at, Part: contextledger.PartInput, Ordinal: i,
			Kind: contextledger.KindText, Role: contextledger.RoleUser, Fingerprint: h, ChainHash: h, Bytes: 4, Tokens: 1,
			CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceRule})
	}
	return c
}

func store(t *testing.T, db *gorm.DB, calls ...*models.LedgerCallRows) {
	t.Helper()
	refused, why, err := models.StoreLedgerCalls(db, calls)
	require.NoError(t, err)
	require.Zero(t, refused, "%v", why)
}

// storedDays are the days with rows in a raw table.
func storedDays(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	var at []time.Time
	require.NoError(t, db.Table(table).Pluck("called_at", &at).Error)
	seen := map[string]bool{}
	for _, a := range at {
		seen[a.UTC().Format(time.DateOnly)] = true
	}
	out := []string{}
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func TestSettings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		limit, usual := 30, 7
		if e != pgtest.Postgres {
			limit, usual = 3, 3
		}
		s, err := Settings(db)
		require.NoError(t, err)
		assert.False(t, s.Enabled, "off until saved")
		assert.Equal(t, usual, s.RetentionDays)

		before, after, err := Save(db, true, 2, Optional{})
		require.NoError(t, err)
		assert.Equal(t, []any{false, usual, true, 2}, []any{before.Enabled, before.RetentionDays, after.Enabled, after.RetentionDays})
		before, after, err = Save(db, false, limit, Optional{})
		require.NoError(t, err)
		assert.Equal(t, []any{true, 2, false, limit}, []any{before.Enabled, before.RetentionDays, after.Enabled, after.RetentionDays})

		for _, days := range []int{-1, 0, limit + 1} {
			_, _, err := Save(db, true, days, Optional{})
			require.ErrorIs(t, err, ErrInvalidSettings)
			assert.ErrorContains(t, err, "between 1 and "+map[bool]string{true: "30", false: "3 on SQLite"}[e == pgtest.Postgres])
		}
		s, err = Settings(db)
		require.NoError(t, err)
		assert.Equal(t, []any{false, limit}, []any{s.Enabled, s.RetentionDays}, "a refused save changes nothing")

		// Saving keeps the settings it does not name.
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Updates(map[string]any{"taxonomy_version_id": 9, "classifier_sample": 0.5}).Error)
		_, after, err = Save(db, true, 1, Optional{})
		require.NoError(t, err)
		assert.Equal(t, uint(9), after.TaxonomyVersionID)
		assert.Equal(t, 0.5, after.ClassifierSample)

		// A stored value the database does not allow works as its limit.
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("retention_days", 90).Error)
		days, err := retentionDays(t.Context(), db)
		require.NoError(t, err)
		assert.Equal(t, limit, days)
	})
}

func TestSettingsClassifier_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		add := func(name string, vendor models.Vendor, model, namespace string, active bool) *models.LLM {
			llm := &models.LLM{Name: name, Vendor: vendor, DefaultModel: model, Namespace: namespace, Active: active}
			require.NoError(t, db.Create(llm).Error)
			require.NoError(t, db.Model(llm).Update("active", active).Error)
			return llm
		}
		llm := add("classifier", models.OPENAI, "gpt-6-luna", "", true)
		half, all, none := 0.5, 1.0, uint(0)

		refused := func(name, why string, more Optional) {
			t.Helper()
			_, _, err := Save(db, true, 1, more)
			require.ErrorIs(t, err, ErrInvalidSettings, name)
			assert.ErrorContains(t, err, why, name)
		}
		missing := llm.ID + 1000
		refused("missing", "classifier_llm_id", Optional{ClassifierLLMID: &missing, ClassifierSample: &half})
		for _, bad := range []*models.LLM{
			add("inactive", models.OPENAI, "gpt-6-luna", "", false),
			add("in a namespace", models.OPENAI, "gpt-6-luna", "eu", true),
			add("chat model", models.OPENAI, "gpt-4o", "", true),
			add("no default model", models.SYSTEMONE, "", "", true),
		} {
			refused(bad.Name, "classifier_llm_id", Optional{ClassifierLLMID: &bad.ID, ClassifierSample: &half})
		}
		refused("no sample yet", "classifier_sample", Optional{ClassifierLLMID: &llm.ID})
		for _, sample := range []float64{-0.1, 0, 1.1} {
			refused("sample", "classifier_sample", Optional{ClassifierLLMID: &llm.ID, ClassifierSample: &sample})
		}
		s, err := Settings(db)
		require.NoError(t, err)
		assert.False(t, s.Enabled, "a refused save changes nothing")

		saved := func(more Optional) (*uint, float64) {
			t.Helper()
			_, after, err := Save(db, true, 1, more)
			require.NoError(t, err)
			return after.ClassifierLLMID, after.ClassifierSample
		}
		id, sample := saved(Optional{ClassifierLLMID: &llm.ID, ClassifierSample: &half})
		require.NotNil(t, id)
		assert.Equal(t, []any{llm.ID, 0.5}, []any{*id, sample})
		id, sample = saved(Optional{ClassifierSample: &all})
		require.NotNil(t, id)
		assert.Equal(t, []any{llm.ID, 1.0}, []any{*id, sample})
		zero := 0.0
		refused("no sample for the chosen one", "classifier_sample", Optional{ClassifierSample: &zero})

		// One that can't be used any more is no reason to refuse the rest.
		require.NoError(t, db.Model(llm).Update("active", false).Error)
		id, _ = saved(Optional{})
		require.NotNil(t, id, "kept when not named")
		assert.Equal(t, llm.ID, *id)
		id, sample = saved(Optional{ClassifierLLMID: &none})
		assert.Nil(t, id)
		assert.Equal(t, 1.0, sample)
	})
}

// Each of several saves at once reports what it replaced: their changes form a
// chain without a gap.
func TestSaveAtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	type change struct{ before, after int }
	changes := make([]change, 8)
	for _, err := range pgtest.Concurrently(8, func(i int) error {
		before, after, err := Save(db, true, 10+i, Optional{})
		changes[i] = change{before.RetentionDays, after.RetentionDays}
		return err
	}) {
		require.NoError(t, err)
	}
	next := map[int]int{}
	for _, c := range changes {
		next[c.before] = c.after
	}
	at, seen := defaultRetentionDays, 0
	for ; next[at] != 0; at = next[at] {
		seen++
	}
	assert.Equal(t, 8, seen, "%v", changes)
}

func partitions(t *testing.T, db *gorm.DB, table string) []string {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw(`SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
		WHERE i.inhparent = to_regclass(?) ORDER BY 1`, table).Scan(&names).Error)
	return names
}

func names(table string, from, to int) (out []string) {
	for d := from; d <= to; d++ {
		out = append(out, table+"_p"+today().AddDate(0, 0, d).Format("20060102"))
	}
	return out
}

// oldPartitions gives the raw tables partitions of the days from..to, counted
// from today, and stores a call in each.
func oldPartitions(t *testing.T, db *gorm.DB, from, to int) {
	t.Helper()
	for d := from; d <= to; d++ {
		day := today().AddDate(0, 0, d)
		for _, table := range rawTables {
			require.NoError(t, db.Exec("CREATE TABLE "+names(table, d, d)[0]+" PARTITION OF "+table+
				" FOR VALUES FROM ('"+day.Format(time.DateOnly)+" 00:00:00+00') TO ('"+day.AddDate(0, 0, 1).Format(time.DateOnly)+" 00:00:00+00')").Error)
		}
		store(t, db, callAt(day.Add(time.Hour), 2))
	}
}

// Partitions exist ahead while the ledger is still off, days past the retention
// go, and a changed retention applies at the next pass.
func TestRetention_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	oldPartitions(t, db, -12, -2)
	m, err := newMaintainer(db, leading(), beforeDayGoes)
	require.NoError(t, err)
	require.NoError(t, m.Pass(t.Context()))
	for _, table := range rawTables {
		have := partitions(t, db, table)
		// Whether day -8 is past 7 days and the grace depends on the hour.
		if have[0] == names(table, -8, -8)[0] {
			have = have[1:]
		}
		assert.Equal(t, names(table, -7, 7), have)
	}
	store(t, db, callAt(time.Now().UTC(), 1))

	_, _, err = Save(db, true, 2, Optional{})
	require.NoError(t, err)
	require.NoError(t, m.Pass(t.Context()))
	for _, table := range rawTables {
		have := partitions(t, db, table)
		assert.NotContains(t, have, names(table, -4, -4)[0])
		assert.Subset(t, have, names(table, -2, 7))
	}
}

// What runs before a day goes holds up only the days that have to go: when it
// is slow or fails, partitions ahead exist already and the rows are kept.
func TestBeforeDay_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	oldPartitions(t, db, -14, -10)
	calls := map[string]int{}
	fail := errors.New("not now")
	m, err := newMaintainer(db, leading(), func(_ context.Context, _ *gorm.DB, day time.Time) error {
		calls[day.Format(time.DateOnly)]++
		for _, table := range rawTables {
			assert.Subset(t, partitions(t, db, table), names(table, 0, 7))
		}
		return fail
	})
	require.NoError(t, err)
	require.ErrorIs(t, m.Pass(t.Context()), fail)
	require.Len(t, calls, 5)
	for _, table := range rawTables {
		assert.Subset(t, partitions(t, db, table), names(table, -14, -10), "kept")
	}
	fail = nil
	require.NoError(t, m.Pass(t.Context()))
	for day, n := range calls {
		assert.Equal(t, 4, n, "%s: twice for each table", day)
	}
	for _, table := range rawTables {
		assert.NotContains(t, partitions(t, db, table), names(table, -10, -10)[0])
	}
}

// Like every background loop, the retention does not wait out an outage.
func TestRetentionIsNotHeld_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	oldPartitions(t, db, -10, -10)
	pool, err := db.DB()
	require.NoError(t, err)
	held := db.Session(&gorm.Session{Context: t.Context()})
	held.Config.ConnPool = dbhold.New(pool, time.Second, nil, 1)
	held.Statement.ConnPool = held.Config.ConnPool
	ran := 0
	m, err := newMaintainer(held, leading(), func(_ context.Context, db *gorm.DB, _ time.Time) error {
		ran++
		assert.NotSame(t, held.Config.ConnPool, db.Statement.ConnPool)
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, m.Pass(t.Context()))
	assert.Equal(t, 2, ran)
}

func daysBefore(now time.Time, from, to int) []string {
	out := []string{}
	for d := from; d <= to; d++ {
		out = append(out, now.AddDate(0, 0, d).Format(time.DateOnly))
	}
	return out
}

func TestSweep_SQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	for d := -6; d <= 0; d++ {
		day := now.AddDate(0, 0, d).Truncate(24 * time.Hour)
		store(t, db, callAt(day, 1), callAt(day.Add(24*time.Hour-time.Millisecond), 1))
	}
	store(t, db, callAt(now.AddDate(0, 0, -5), 2*deleteBatch+1)) // more than a batch
	// The table's own default is above the limit of 3 days.
	require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 7}).Error)

	l := leading()
	var ran []string
	var fail error
	s := &sweeper{db: db, leader: l, now: func() time.Time { return now },
		beforeDay: func(_ context.Context, _ *gorm.DB, day time.Time) error {
			ran = append(ran, day.Format(time.DateOnly))
			return fail
		}}
	all := func(from int, why string) {
		t.Helper()
		for _, table := range rawTables {
			assert.Equal(t, daysBefore(now, from, 0), storedDays(t, db, table), "%s: %s", table, why)
		}
	}

	l.leads.Store(false)
	require.NoError(t, s.sweep(t.Context()))
	all(-6, "another replica leads")
	assert.Empty(t, ran)
	l.leads.Store(true)

	fail = errors.New("not now")
	require.ErrorIs(t, s.sweep(t.Context()), fail)
	all(-6, "the step before failed")

	fail, ran = nil, nil
	require.NoError(t, s.sweep(t.Context()))
	all(-3, "three days are kept")
	assert.Equal(t, daysBefore(now, -6, -4), ran, "oldest first, each day once")

	_, _, err := Save(db, false, 1, Optional{})
	require.NoError(t, err)
	require.NoError(t, s.sweep(t.Context()))
	all(-1, "a lower retention, with the ledger off")

	// A day is kept an hour longer than its retention.
	now = time.Date(2026, 5, 21, 0, 59, 0, 0, time.UTC)
	require.NoError(t, s.sweep(t.Context()))
	assert.Len(t, storedDays(t, db, "ledger_calls"), 2)
	now = now.Add(time.Minute)
	require.NoError(t, s.sweep(t.Context()))
	assert.Equal(t, []string{"2026-05-20"}, storedDays(t, db, "ledger_calls"))
}

// The retention is read again after the step before a day goes, and a lost
// lease or a canceled context ends the sweep before it deletes.
func TestSweepRechecks_SQLite(t *testing.T) {
	for name, tc := range map[string]struct {
		during  func(db *gorm.DB, l *leader, cancel func())
		wantErr error
	}{
		"retention raised": {during: func(db *gorm.DB, _ *leader, _ func()) { _, _, _ = Save(db, true, 3, Optional{}) }},
		"lease lost":       {during: func(_ *gorm.DB, l *leader, _ func()) { l.leads.Store(false) }},
		"canceled":         {during: func(_ *gorm.DB, _ *leader, cancel func()) { cancel() }, wantErr: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.OpenSQLite(t)
			_, _, err := Save(db, true, 1, Optional{})
			require.NoError(t, err)
			store(t, db, callAt(today().AddDate(0, 0, -3).Add(12*time.Hour), 1))
			l := leading()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &sweeper{db: db, leader: l, now: func() time.Time { return today().Add(12 * time.Hour) },
				beforeDay: func(context.Context, *gorm.DB, time.Time) error { tc.during(db, l, cancel); return nil }}
			require.ErrorIs(t, s.sweep(ctx), tc.wantErr)
			assert.Len(t, storedDays(t, db, "ledger_calls"), 1)
			assert.Len(t, storedDays(t, db, "ledger_blocks"), 1)
		})
	}
}

// A day that has only calls without blocks is not passed over.
func TestSweepEachDay_SQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	now := time.Now().UTC()
	store(t, db, callAt(now.AddDate(0, 0, -12), 0), callAt(now.AddDate(0, 0, -10), 1))
	var ran []string
	s := &sweeper{db: db, leader: leading(), now: func() time.Time { return now },
		beforeDay: func(_ context.Context, _ *gorm.DB, day time.Time) error {
			ran = append(ran, day.Format(time.DateOnly))
			return nil
		}}
	require.NoError(t, s.sweep(t.Context()))
	assert.Equal(t, []string{now.AddDate(0, 0, -12).Format(time.DateOnly), now.AddDate(0, 0, -10).Format(time.DateOnly)}, ran)
}

// leadsWhileBlocks loses the lease once the blocks are gone.
type leadsWhileBlocks struct {
	leader
	t  *testing.T
	db *gorm.DB
}

func (l *leadsWhileBlocks) IsLeader() bool { return len(storedDays(l.t, l.db, "ledger_blocks")) > 0 }

// A removal that stops halfway leaves calls without blocks, never blocks
// without their call.
func TestSweepBlocksFirst_SQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	store(t, db, callAt(today().AddDate(0, 0, -10), 1))
	s := &sweeper{db: db, leader: &leadsWhileBlocks{t: t, db: db}, now: time.Now, beforeDay: beforeDayGoes}
	require.NoError(t, s.sweep(t.Context()))
	assert.Empty(t, storedDays(t, db, "ledger_blocks"))
	assert.Len(t, storedDays(t, db, "ledger_calls"), 1)
}

func TestSweeperRunsAndStops_SQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	store(t, db, callAt(today().AddDate(0, 0, -10), 1))
	stop := startSweeper(&sweeper{db: db, leader: leading(), now: time.Now, beforeDay: beforeDayGoes})
	defer stop()
	assert.Eventually(t, func() bool { return len(storedDays(t, db, "ledger_calls")) == 0 }, 5*time.Second, 20*time.Millisecond)
	assert.NoError(t, pgtest.Within(t, 5*time.Second, "stop", func() error { stop(); return nil }))
}
