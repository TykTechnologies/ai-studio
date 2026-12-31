package retention

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// testClock is Studio's clock, which can be wrong by ahead, and how long Studio
// has run.
type testClock struct {
	ahead  time.Duration
	uptime time.Duration
}

func (c *testClock) read() reading {
	return reading{wall: time.Now().UTC().Add(c.ahead), uptime: c.uptime}
}

// run lets Studio run for a while: the clock moves with it, but the database's
// doesn't.
func (c *testClock) run(d time.Duration) { c.ahead += d; c.uptime += d }

// startStudio starts a process with a clock that is ahead by that much.
func startStudio(t *testing.T, db *gorm.DB, ahead time.Duration) (*Service, *testClock) {
	t.Helper()
	events(t, db)
	c := &testClock{ahead: ahead, uptime: time.Second}
	s := sealService(db)
	s.clock = c.read
	s.watch = newClockWatch(c.read())
	return s, c
}

const day24 = 24 * time.Hour

func TestReadClock(t *testing.T) {
	a := readClock()
	time.Sleep(20 * time.Millisecond)
	b := readClock()
	assert.WithinDuration(t, time.Now(), b.wall, time.Second)
	assert.GreaterOrEqual(t, b.uptime-a.uptime, 20*time.Millisecond)
	assert.InDelta(t, b.uptime-a.uptime, b.wall.Sub(a.wall), float64(time.Second))
}

// A jump ahead stops the passes for a day, and is noticed although the time that
// Studio has run says nothing of it.
func TestPass_ClockJumps(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	s, c := startStudio(t, db, 0)
	require.NoError(t, s.lookForNewest(ctx))
	pass := func() error { _, err := s.pass(ctx); return err }
	require.NoError(t, pass())
	c.run(10 * time.Minute)
	require.NoError(t, pass(), "ten minutes later")
	c.run(10 * time.Minute)
	c.ahead += maxClockDifference - time.Second
	require.NoError(t, pass(), "a small correction")
	c.run(10 * time.Minute)
	c.ahead -= 40 * day24
	require.NoError(t, pass(), "back: less has expired")

	c.run(10 * time.Minute)
	c.ahead += 40 * day24
	err := pass()
	require.ErrorIs(t, err, ErrClock)
	assert.ErrorContains(t, err, "it jumped ahead by 960h0m")
	c.run(clockHold - time.Minute)
	require.ErrorIs(t, pass(), ErrClock)
	c.run(time.Minute)
	require.NoError(t, pass(), "a day later")
}

// The clock is wrong when Studio starts. On Postgres the database's is as well:
// they are on the same host.
func TestPass_WrongClockAtStart_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		tables := []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents}
		pass := func(s *Service) error { _, err := s.pass(ctx); return err }
		start := func() *Service {
			s, _ := startStudio(t, db, 0)
			require.NoError(t, s.lookForNewest(ctx))
			return s
		}
		require.NoError(t, pass(start()), "a new installation")

		// The clocks can't be moved here, so the records are.
		stored := func(ago time.Duration) {
			t.Helper()
			for _, table := range tables {
				require.NoError(t, db.Exec("DELETE FROM "+string(table)).Error)
				storeEvent(t, db, table, time.Now().Add(-ago), time.Now().Add(-ago))
			}
			r := record(time.Now().Add(-ago))
			r.CreatedAt = r.TimeStamp
			require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
			store(t, db, r)
		}
		stored(maxIdle - time.Hour)
		require.NoError(t, pass(start()), "used in the last week")
		stored(365 * day24)
		s := start()
		err := pass(s)
		require.ErrorIs(t, err, ErrClock)
		assert.ErrorContains(t, err, "365 days after the newest record")
		assert.Equal(t, s.clock().uptime+clockHold, s.watch.heldUntil)

		// Records of this process, or from a clock that was ahead, don't end it.
		future := record(time.Now())
		future.CreatedAt = time.Now().Add(365 * day24)
		store(t, db, future)
		require.ErrorIs(t, pass(start()), ErrClock)
		s, _ = startStudio(t, db, 0)
		time.Sleep(5 * time.Millisecond)
		store(t, db, record(time.Now()))
		require.ErrorIs(t, pass(s), ErrClock, "this process has stored one")

		// Any data set shows that the clock was right.
		for _, table := range tables {
			stored(365 * day24)
			storeEvent(t, db, table, time.Now(), time.Now().Add(-time.Hour))
			require.NoError(t, pass(start()), table)
		}
	})
}

// lookedLate stands for a Studio whose clock, and the database's, are 30 days
// ahead. They can't be moved here, so the records are older instead: the newest is
// 30 days old, and one of 50 days stands for one that is really 20 days old. The
// clock of s starts behind by uptime, as run moves it: once s has run that long, it
// agrees with the database's, which a pass on Postgres needs.
func lookedLate(t *testing.T, db *gorm.DB, uptime time.Duration) (s *Service, c *testClock, left func() int64) {
	t.Helper()
	purger(t, db, nil)
	require.NoError(t, db.Exec("DELETE FROM proxy_logs").Error)
	storeEvent(t, db, logs, ago(50), ago(50))
	storeEvent(t, db, logs, ago(30), ago(30))
	s, c = startStudio(t, db, -uptime)
	keep(db, chats, nil)
	return s, c, func() (n int64) {
		t.Helper()
		require.NoError(t, db.Model(&models.ProxyLog{}).Count(&n).Error)
		return n
	}
}

func never() bool { return false }

// Every replica looks when it starts, so the day to correct the clock begins with
// a warning also when the first pass that may delete comes later. For an unused
// installation whose clock is right, that day is normally over by then.
func TestPurge_WrongClockAtStart_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		for name, first := range map[string]struct {
			leads func() bool
			days  *int
		}{
			"standby":            {never, ptr(40)},
			"no period":          {always, nil},
			"standby, no period": {never, nil},
		} {
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				s, c, left := lookedLate(t, db, clockHold+time.Minute)
				keep(db, logs, first.days)
				_, err := s.Purge(ctx, first.leads)
				require.NoError(t, err)
				assert.Contains(t, s.watch.logged, "days after the newest record")

				keep(db, logs, ptr(40))
				c.run(clockHold - time.Minute)
				_, err = s.Purge(ctx, always)
				require.ErrorIs(t, err, ErrClock, "it leads and has a period before the day is over")
				require.ErrorContains(t, err, "days after the newest record")
				assert.EqualValues(t, 2, left())
				c.run(2 * time.Minute)
				_, err = s.Purge(ctx, always)
				require.NoError(t, err)
				assert.EqualValues(t, 1, left())
			})
		}
	})
}

// The day begins when the doubt is found, however long Studio has run by then.
func TestPurge_LooksUntilItSucceeds_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s, c, left := lookedLate(t, db, 2*clockHold+2*time.Hour)
		keep(db, logs, ptr(40))
		broken, fails := errors.New("no answer"), true
		require.NoError(t, db.Callback().Query().Before("*").Register("test:unread", func(tx *gorm.DB) {
			if _, ok := tx.Statement.Model.(*models.ProxyLog); ok && fails {
				_ = tx.AddError(broken)
			}
		}))
		for _, leads := range []func() bool{never, always} {
			_, err := s.Purge(ctx, leads)
			require.ErrorIs(t, err, broken)
		}
		keep(db, logs, nil)
		_, err := s.Purge(ctx, always)
		require.ErrorIs(t, err, broken, "also when everything is kept")
		keep(db, logs, ptr(40))

		c.run(clockHold + time.Hour)
		fails = false
		_, err = s.Purge(ctx, always)
		require.ErrorIs(t, err, ErrClock)
		require.ErrorContains(t, err, "days after the newest record") // not that the clocks differ
		c.run(clockHold - time.Minute)
		_, err = s.Purge(ctx, always)
		require.ErrorIs(t, err, ErrClock)
		require.ErrorContains(t, err, "days after the newest record") // not that the clocks differ
		assert.EqualValues(t, 2, left())
		c.run(time.Hour + time.Minute)
		_, err = s.Purge(ctx, always)
		require.NoError(t, err)
		assert.EqualValues(t, 1, left())
	})
}

func TestPass_ClocksDiffer_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 2)
	ctx := context.Background()
	for ahead, ok := range map[time.Duration]bool{
		0: true, maxClockDifference - time.Minute: true, -maxClockDifference + time.Minute: true,
		maxClockDifference + time.Minute: false, -maxClockDifference - time.Minute: false,
	} {
		s, c := startStudio(t, db, ahead)
		_, err := s.pass(ctx)
		if ok {
			require.NoError(t, err, ahead)
			continue
		}
		require.ErrorIs(t, err, ErrClock, ahead)
		c.ahead = 0
		if ahead < 0 { // corrected, which is a jump ahead
			s.watch.last = c.read()
		}
		_, err = s.pass(ctx)
		require.NoError(t, err, "corrected")
	}
}

// Each time that the clocks differ counts once, also when it is for the same reason.
func TestPass_ClocksDifferAgain_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 2)
	h := metrics.Init()
	s, c := startStudio(t, db, 0)
	for i, want := range []string{"1", "2"} {
		for _, ahead := range []time.Duration{-time.Hour, -time.Hour, 0} {
			c.ahead = ahead
			s.watch.last = c.read() // or the correction is a jump ahead
			_, err := s.pass(context.Background())
			assert.Equal(t, ahead != 0, errors.Is(err, ErrClock), "%d: %v", i, err)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		assert.Regexp(t, `(?m)^aistudio_retention_failures_total\{dataset="all".*\} `+want+`$`, rec.Body.String())
	}
}

// A jump while a pass runs doesn't make anything expire, nor does it shorten the
// wait after a seal.
func TestPass_ClockJumpsDuringPass(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	s, c := startStudio(t, db, -30*day24) // the database's clock is as if it had jumped already
	expired, day := ago(100), ago(50)
	old(t, db, expired, 1)
	old(t, db, day, 1)
	keep(db, models.RetentionProxyLogs, ptr(40))
	storeEvent(t, db, models.RetentionProxyLogs, day, day)
	old(t, db, ago(31), 1) // Studio is in use
	p, err := s.pass(ctx)
	require.NoError(t, err)
	settled, err := p.Settle(ctx)
	require.NoError(t, err)
	require.NoError(t, p.Seal(ctx, expired, settled))

	c.ahead += 30 * day24
	c.uptime += reportTime - 10*time.Second
	require.ErrorIs(t, p.Seal(ctx, day, settled), ErrNotExpired)
	n, err := p.deleteEventsBatch(ctx, models.RetentionProxyLogs, ago(40), &position{}, nil)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Zero(t, deleteDay(t, p, expired))
	c.uptime += 11 * time.Second
	assert.Equal(t, 1, deleteDay(t, p, expired))
}
