package retention

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A clock that is ahead makes recent records look expired. So
//   - on Postgres, Studio's clock and the database's must agree, and each
//     statement uses the earlier of the two;
//   - nothing is deleted for clockHold after the clock jumped ahead while Studio
//     ran, or when it started long after the newest record there was. Every
//     replica looks for that when it starts, so that the hold is normally over
//     before it leads or a period is set. SQLite has only Studio's clock, and
//     Postgres can be on the same host;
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
	reason        string        // of the hold
	logged        string        // the last reason that was logged
	counted       string        // the last reason that was counted as a failure
	// Not of the clock, but also logged only when they change.
	older    string                                // replicas
	raised   map[models.RetentionDataset]int       // to a minimum
	kept     map[models.RetentionDataset]int64     // records without a time
	keptAt   map[models.RetentionDataset]time.Time // the cutoff when they were last counted
	finished map[models.RetentionDataset]time.Time // the cutoff of the last run that got to its end, not of chat records
	stopped  map[models.RetentionDataset]stopped   // where the next pass goes on
	checked  checked                               // of chat records
	halved   int                                   // how often, of a batch: see batchSize
}

func newClockWatch(now reading) *clockWatch {
	return &clockWatch{started: now, last: now, raised: map[models.RetentionDataset]int{}, kept: map[models.RetentionDataset]int64{},
		keptAt: map[models.RetentionDataset]time.Time{}, finished: map[models.RetentionDataset]time.Time{}, stopped: map[models.RetentionDataset]stopped{}}
}

// log returns ErrClock with the reason, and logs it once.
func (w *clockWatch) log(reason string) error {
	err := fmt.Errorf("%w: %s", ErrClock, reason)
	if w.logged != reason {
		w.logged = reason
		logger.Warnf("Retention: %v", err)
	}
	return err
}

// doubt is log for a pass that may delete nothing. It also counts that as a
// failure, once: a hold lasts for a day, also after a normal restart.
func (w *clockWatch) doubt(reason string) error {
	if w.counted != reason {
		w.counted = reason
		metrics.RecordRetentionFailure(context.Background(), wholePass)
	}
	return w.log(reason)
}

// lookAtStart is lookForNewest for a caller that doesn't hold the lock.
func (s *Service) lookAtStart(ctx context.Context) error {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	return s.lookForNewest(ctx)
}

// lookForNewest looks once for the newest record of the data sets from before the
// Service was created: those of this process have the time of its clock. When it
// fails, nothing is deleted and the next pass tries again. The hold starts when it
// is logged, which is the first that anyone hears of it.
func (s *Service) lookForNewest(ctx context.Context) error {
	w := s.watch
	if w.looked {
		return nil
	}
	newest, err := newestRecord(s.db.WithContext(ctx), w.started.wall)
	if err != nil {
		return err
	}
	if idle := w.started.wall.Sub(newest); !newest.IsZero() && idle > maxIdle {
		w.heldUntil = s.clock().uptime + clockHold
		w.reason = fmt.Sprintf("Studio started at %s, %d days after the newest record was stored. It waits for %s from when this is first logged", w.started.wall.Format(time.RFC3339), int(idle.Hours()/24), clockHold)
		_ = w.log(w.reason)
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
		w.heldUntil = start.uptime + clockHold
		w.reason = fmt.Sprintf("it jumped ahead by %s, to %s. Studio waits for %s from then", jump.Round(time.Second), start.wall.Format(time.RFC3339), clockHold)
	}
	if err := s.lookForNewest(ctx); err != nil {
		return nil, err
	}
	if start.uptime < w.heldUntil {
		return nil, w.doubt(w.reason)
	}
	p := s.unheld()
	p.now = func() time.Time { return start.wall.Add(s.clock().uptime - start.uptime) }
	if err := p.compareClocks(ctx); err != nil {
		return nil, err
	}
	w.logged, w.counted = "", ""
	return p, nil
}

// unheld returns a Service whose statements fail while the database fails over.
// One that waited could run when another replica is the leader.
func (s *Service) unheld() *Service {
	p := *s
	p.db = dbhold.Unheld(s.db)
	return &p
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
	if difference > maxClockDifference {
		return s.watch.doubt("Studio's clock and the database's differ by more than " + maxClockDifference.String())
	}
	return nil
}

func isPostgres(db *gorm.DB) bool { return db.Dialector.Name() == "postgres" }
