package partition

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPeriods(t *testing.T) {
	// 23:30 on 28 February in New York is 1 March in UTC.
	ny := time.FixedZone("NY", -5*3600)
	p := Day.periodAt(time.Date(2027, 2, 28, 23, 30, 0, 0, ny))
	assert.Equal(t, period{at("2027-03-01T00:00:00Z"), at("2027-03-02T00:00:00Z")}, p)
	assert.Equal(t, "calls_p20270301", Day.partitionName("calls", p))
	assert.Equal(t, at("2027-02-28T00:00:00Z"), Day.previous(p).from)

	m := Month.periodAt(at("2027-01-31T12:00:00Z"))
	assert.Equal(t, period{at("2027-01-01T00:00:00Z"), at("2027-02-01T00:00:00Z")}, m)
	assert.Equal(t, period{at("2027-02-01T00:00:00Z"), at("2027-03-01T00:00:00Z")}, Month.next(m))
	assert.Equal(t, period{at("2026-12-01T00:00:00Z"), at("2027-01-01T00:00:00Z")}, Month.previous(m))
	assert.Equal(t, "calls_p202701", Month.partitionName("calls", m))
	assert.Equal(t, "FOR VALUES FROM ('2027-01-01 00:00:00+00') TO ('2027-02-01 00:00:00+00')", m.bound())
}

func TestExpired(t *testing.T) {
	p := Day.periodAt(at("2027-01-01T00:00:00Z")) // ends 2 January, 00:00
	assert.False(t, p.expired(at("2027-01-09T00:59:59Z"), 7), "inside the retention and the grace")
	assert.True(t, p.expired(at("2027-01-09T01:00:00Z"), 7))
	assert.False(t, p.expired(at("2127-01-09T01:00:00Z"), 0), "0 keeps everything")
	assert.False(t, p.expired(at("2027-01-09T01:00:00Z"), maxRetentionDays), "no overflow at the limit")
}

func TestManagedPeriod(t *testing.T) {
	day := "FOR VALUES FROM ('2027-01-05 00:00:00+00') TO ('2027-01-06 00:00:00+00')"
	_, ok := Day.managedPeriod("calls", "calls_p20270105", day)
	assert.True(t, ok)
	for name, c := range map[string]struct {
		g           Granularity
		name, bound string
	}{
		"other name":           {Day, "calls_old", day},
		"another table's":      {Day, "blocks_p20270105", day},
		"suffixed":             {Day, "calls_p20270105x", day},
		"not a date":           {Day, "calls_p20271305", day},
		"another day's bounds": {Day, "calls_p20270104", day},
		"wider bounds":         {Day, "calls_p20270105", "FOR VALUES FROM ('2027-01-05 00:00:00+00') TO ('2027-01-07 00:00:00+00')"},
		"default":              {Day, "calls_p20270105", "DEFAULT"},
		"no bounds":            {Day, "calls_p20270105", ""},
		"daily under monthly":  {Month, "calls_p20270105", day},
		"short name":           {Day, "c", day},
	} {
		_, ok := c.g.managedPeriod("calls", c.name, c.bound)
		assert.False(t, ok, name)
	}
}

func keep(days int) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return days, nil }
}

func TestRegisterValidates(t *testing.T) {
	m := &Maintainer{}
	for name, bad := range map[string]Table{
		"empty name":     {Granularity: Day, Retention: keep(1)},
		"quoted name":    {Name: `a"b`, Granularity: Day, Retention: keep(1)},
		"qualified name": {Name: "public.calls", Granularity: Day, Retention: keep(1)},
		"long name":      {Name: strings.Repeat("a", 54), Granularity: Day, Retention: keep(1)},
		"no granularity": {Name: "calls", Retention: keep(1)},
		"no retention":   {Name: "calls", Granularity: Day},
		"negative ahead": {Name: "calls", Granularity: Day, Ahead: -1, Retention: keep(1)},
		"absurd ahead":   {Name: "calls", Granularity: Day, Ahead: maxAhead + 1, Retention: keep(1)},
	} {
		assert.Error(t, m.Register(bad), name)
	}
	require.NoError(t, m.Register(Table{Name: "calls", Granularity: Day, Retention: keep(1)}))
	assert.Error(t, m.Register(Table{Name: "calls", Granularity: Month, Retention: keep(1)}), "registered twice")
}

func TestRetentionIsChecked(t *testing.T) {
	ctx := context.Background()
	for _, days := range []int{-1, maxRetentionDays + 1, 1 << 40} {
		_, err := Table{Retention: keep(days)}.retention(ctx)
		assert.Error(t, err, days)
	}
	_, err := Table{Retention: func(context.Context) (int, error) { return 5, errors.New("no settings") }}.retention(ctx)
	assert.ErrorContains(t, err, "no settings")
	days, err := Table{Retention: keep(0)}.retention(ctx)
	require.NoError(t, err)
	assert.Zero(t, days)
}

func TestNewNeedsPostgres(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	_, err := New(db, &fakeLeader{})
	assert.ErrorIs(t, err, ErrPostgresOnly)
	_, err = New(db, nil)
	assert.ErrorContains(t, err, "leader")
	_, err = New(nil, &fakeLeader{})
	assert.ErrorContains(t, err, "database")
}
