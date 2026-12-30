package retention

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A clock that is ahead makes recent records look expired. So
//   - on Postgres, Studio's clock and the database's must agree, and each
//     statement uses the earlier of the two;
//   - nothing is deleted for clockHold after the clock jumped ahead while Studio
//     ran, or when it starts long after the newest record there is. SQLite has
//     only Studio's clock, and Postgres can be on the same host;
//   - a pass takes the time once, and adds how long it has run.
//
// What this does not notice: a clock that is less than maxIdle ahead when Studio
// starts; one that is still wrong after clockHold; and one that is wrong at a
// second start, as by then there are records with the wrong time. An installation
// that is unused for longer than maxIdle at a time and restarted every day never
// gets past the hold. Nor does one whose host is suspended every day for longer
// than maxClockDifference: the uptime stands still meanwhile, so each time looks
// like a jump.
const (
	// maxClockDifference is how far Studio's clock and the database's may
	// differ, and how far Studio's may jump ahead between two passes.
	maxClockDifference = 5 * time.Minute
	// maxIdle is how old the newest record may be when Studio starts.
	maxIdle = 7 * 24 * time.Hour
	// clockHold is how long nothing is deleted after a doubt about the clock:
	// time to correct it.
	clockHold = 24 * time.Hour
)

// ErrClock is returned when a clock can't be trusted, so nothing may be deleted.
var ErrClock = errors.New("nothing is deleted, as the clock may be wrong")

// reading is what Studio's clock says, and how long Studio has run, which a
// change of the clock doesn't alter.
type reading struct {
	wall   time.Time
	uptime time.Duration
}

var processStart = time.Now()

func readClock() reading {
	now := time.Now()
	return reading{wall: now.Round(0).UTC(), uptime: now.Sub(processStart)}
}

// clockWatch is what the passes of a Service remember about the clock.
type clockWatch struct {
	mu            sync.Mutex
	started, last reading
	looked        bool          // for the newest record
	heldUntil     time.Duration // uptime
	reason        string
	differs       bool // from the database's
}

func newClockWatch(now reading) *clockWatch { return &clockWatch{started: now, last: now} }

// hold is called with watch locked.
func (s *Service) hold(until time.Duration, reason string) {
	w := s.watch
	w.heldUntil, w.reason = max(w.heldUntil, until), reason
	logger.Warnf("Retention: nothing is deleted until Studio has run for another %s, as the clock may be wrong: %s", (until - s.clock().uptime).Round(time.Minute), reason)
}

// Start looks for the newest record of the data sets. Call it before this
// process writes any, as those have the time of its clock. If it fails, the next
// pass tries again.
func (s *Service) Start(ctx context.Context) error {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	return s.lookForNewest(ctx)
}

func (s *Service) lookForNewest(ctx context.Context) error {
	w := s.watch
	if w.looked {
		return nil
	}
	until := w.started.uptime + clockHold
	if s.clock().uptime < until { // else the hold would be over
		newest, err := newestRecord(s.db.WithContext(ctx), w.started.wall)
		if err != nil {
			return err
		}
		if idle := w.started.wall.Sub(newest); !newest.IsZero() && idle > maxIdle {
			s.hold(until, fmt.Sprintf("Studio started at %s, %d days after the newest record was stored", w.started.wall.Format(time.RFC3339), int(idle.Hours()/24)))
		}
	}
	w.looked = true
	return nil
}

// newestRecord returns when the last record of any data set was stored, up to
// now: a record from a clock that was ahead says nothing. It is zero when there
// is none.
func newestRecord(db *gorm.DB, now time.Time) (newest time.Time, err error) {
	for _, model := range []any{&models.LLMChatRecord{}, &models.ProxyLog{}, &models.ComplianceEvent{}} {
		var at []time.Time
		err := db.Unscoped().Model(model).Where(models.TimeRange(db, "created_at", time.Time{}, now)).
			Order("id DESC").Limit(1).Pluck("created_at", &at).Error
		if err != nil {
			return time.Time{}, err
		}
		if len(at) > 0 && at[0].After(newest) {
			newest = at[0]
		}
	}
	return newest, nil
}

// pass returns a Service for one pass. Its time is that of the pass's start plus
// how long the pass has run, so a jump of the clock doesn't move it. It is
// ErrClock when the clock can't be trusted.
func (s *Service) pass(ctx context.Context) (*Service, error) {
	w := s.watch
	w.mu.Lock()
	defer w.mu.Unlock()
	start := s.clock()
	jump := start.wall.Sub(w.last.wall) - (start.uptime - w.last.uptime)
	w.last = start
	if jump > maxClockDifference {
		s.hold(start.uptime+clockHold, fmt.Sprintf("the clock jumped ahead by %s, to %s", jump.Round(time.Second), start.wall.Format(time.RFC3339)))
	}
	if err := s.lookForNewest(ctx); err != nil {
		return nil, err
	}
	if start.uptime < w.heldUntil {
		return nil, fmt.Errorf("%w: %s", ErrClock, w.reason)
	}
	p := *s
	// A statement that waited for a failover could run when another replica is
	// the leader.
	p.db = dbhold.Unheld(s.db)
	p.now = func() time.Time { return start.wall.Add(s.clock().uptime - start.uptime) }
	if err := p.compareClocks(ctx); err != nil {
		return nil, err
	}
	return &p, nil
}

// compareClocks compares Studio's clock with the database's.
func (s *Service) compareClocks(ctx context.Context) error {
	if !isPostgres(s.db) {
		return nil
	}
	before := s.now()
	var database time.Time
	if err := s.db.WithContext(ctx).Raw("SELECT clock_timestamp()").Scan(&database).Error; err != nil {
		return err
	}
	// The database's reading is from between the two of Studio.
	difference := max(before.Sub(database), database.Sub(s.now()))
	differs := difference > maxClockDifference
	if differs && !s.watch.differs {
		logger.Warnf("Retention: nothing is deleted until the clocks agree: Studio's says %s, and the database's %s", before.Format(time.RFC3339), database.UTC().Format(time.RFC3339))
	}
	s.watch.differs = differs
	if differs {
		return fmt.Errorf("%w: Studio's differs from the database's by %s", ErrClock, difference.Round(time.Second))
	}
	return nil
}

func isPostgres(db *gorm.DB) bool { return db.Dialector.Name() == "postgres" }
