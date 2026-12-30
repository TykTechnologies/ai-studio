package services

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// Guardrail exceptions on the edge (features/GuardrailExceptions.md). The
// hub sends the approved exceptions of the Apps in the snapshot, each with
// the capability of its App; the edge holds them in memory (an edge always
// starts from a snapshot) and registers them as the guardrails' exception
// source, so they apply here exactly as on AI Studio: the same decide(), the
// same floor. The edge checks the floor again and drops an exception outside
// it (the hub never sends one), so the filter's own action applies. An
// exception retired or changed on the hub keeps applying here until the edge
// applies the next snapshot. A snapshot with none removes the source, so
// requests are screened exactly as before exceptions existed.
//
// The capability does not wait for a snapshot when it gets stricter: an App
// reaches the edge without a push, with its current capability
// (database.App.CurrentGuardrailCapability), and the stricter of the two
// applies. A looser one takes effect with the next snapshot.

// strictestCapability is the capability the guardrails apply for an App: the
// stricter of the pushed one, of the snapshot last applied, and the one the
// App was last stored with. It is read from the database for each request that
// needs it, so it holds after a restart and for edges that share a database.
// An App that is not there (a retired one is not), or a failed read, is acting.
func strictestCapability(ctx context.Context, db *gorm.DB, appID uint, pushed guardrails.Capability) guardrails.Capability {
	if pushed.Effective() == guardrails.CapabilityActing {
		return pushed // nothing is stricter
	}
	var stored []string
	if err := db.WithContext(ctx).Model(&database.App{}).Where("id = ?", appID).
		Pluck("current_guardrail_capability", &stored).Error; err != nil {
		log.Warn().Err(err).Uint("app_id", appID).Msg("Could not read an App's guardrail capability; treating it as acting")
		return guardrails.CapabilityActing
	}
	if len(stored) == 0 {
		return guardrails.CapabilityActing
	}
	if stored[0] == "" { // not known, which is not the same as unattested
		return pushed
	}
	return guardrails.Stricter(pushed, guardrails.Capability(stored[0]))
}

// edgeExceptionSource serves one applied snapshot's exceptions.
type edgeExceptionSource struct {
	db    *gorm.DB
	byApp map[uint]*guardrails.AppExceptions
}

// AppExceptions implements scripting.ExceptionSource. An exception outside
// the floor of a capability that got stricter since the snapshot is not left
// out: the guardrails ignore it, and record that they did.
func (s *edgeExceptionSource) AppExceptions(ctx context.Context, appID uint) *guardrails.AppExceptions {
	app := s.byApp[appID]
	if app == nil {
		return nil
	}
	return &guardrails.AppExceptions{
		Capability: strictestCapability(ctx, s.db, appID, app.Capability),
		Exceptions: app.Exceptions,
	}
}

// Hit implements scripting.ExceptionSource: the hit is reported to the hub
// in the next heartbeat.
func (s *edgeExceptionSource) Hit(id uint) {
	if id != 0 {
		GuardrailExceptionHits.addN(uint32(id), 1)
	}
}

// installGuardrailExceptions registers the snapshot's exceptions as the
// guardrails' exception source, or none when it has none.
func installGuardrailExceptions(db *gorm.DB, cfgs []*pb.GuardrailExceptionConfig) {
	src := &edgeExceptionSource{db: db, byApp: map[uint]*guardrails.AppExceptions{}}
	for _, c := range cfgs {
		if c == nil || c.Id == 0 || c.AppId == 0 || c.FilterId == 0 {
			continue
		}
		capability, err := guardrails.ParseCapability(c.AppCapability)
		if err != nil {
			// Unknown to this edge: the strictest.
			capability = guardrails.CapabilityActing
		}
		ch := guardrails.Channel(c.Channel)
		if err := guardrails.CheckException(capability, ch, c.Action); err != nil {
			log.Error().Err(err).Uint32("app_id", c.AppId).Uint32("exception_id", c.Id).
				Msg("Guardrail exception from the hub is outside its App's floor; not used")
			continue
		}
		app := src.byApp[uint(c.AppId)]
		if app == nil {
			app = &guardrails.AppExceptions{Capability: capability}
			src.byApp[uint(c.AppId)] = app
		}
		app.Exceptions = append(app.Exceptions, guardrails.Exception{
			ID: uint(c.Id), FilterID: uint(c.FilterId), Detector: c.Detector,
			Channel: ch, ToolName: c.ToolName, Action: c.Action, AlertEvent: c.AlertEvent,
		})
	}
	if len(src.byApp) == 0 {
		installedExceptions.Store(nil)
		scripting.SetExceptionSource(nil)
		return
	}
	installedExceptions.Store(src)
	scripting.SetExceptionSource(src)
}

// installedExceptions is the exception source of the snapshot last applied.
var installedExceptions atomic.Pointer[edgeExceptionSource]

// InstalledGuardrailExceptions returns how many guardrail exceptions this
// edge holds for an App, from the snapshot it last applied. It exists for
// tests, which have no other way to see this in-memory configuration (the
// last-known-good tests assert it is rebuilt); nothing at run time calls it.
func InstalledGuardrailExceptions(appID uint) int {
	if src := installedExceptions.Load(); src != nil {
		if app := src.byApp[appID]; app != nil {
			return len(app.Exceptions)
		}
	}
	return 0
}

// GuardrailExceptionHits counts the guardrail exceptions that applied since
// the last heartbeat, per exception (grpc.ExceptionHitSource), so the hub's
// hit counts count requests, not heartbeats with a hit (o4a.13).
var GuardrailExceptionHits = &exceptionHitCounts{}

// exceptionHitCounts is a count per exception id, bounded like the template
// matches: at most maxPendingTemplateMatches ids, each saturating.
type exceptionHitCounts struct {
	mu sync.Mutex
	n  map[uint32]uint32
}

func (c *exceptionHitCounts) addN(id, n uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addLocked(id, n)
}

func (c *exceptionHitCounts) addLocked(id, n uint32) {
	if c.n == nil {
		c.n = map[uint32]uint32{}
	}
	cur, ok := c.n[id]
	if !ok && len(c.n) >= maxPendingTemplateMatches {
		return
	}
	if cur+n < cur {
		n = ^uint32(0) - cur // saturate
	}
	c.n[id] = cur + n
}

// DrainCounts returns the hits per exception since the last call.
func (c *exceptionHitCounts) DrainCounts() map[uint32]uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.n
	c.n = nil
	return out
}

// RequeueCounts puts back counts a heartbeat failed to deliver.
func (c *exceptionHitCounts) RequeueCounts(counts map[uint32]uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, n := range counts {
		c.addLocked(id, n)
	}
}

// edgeCapabilitySource serves one applied snapshot's capability list
// (scripting.CapabilitySource), which counts in the checksum, so a
// capability attested, lowered or reset on the hub marks the edge pending.
type edgeCapabilitySource struct {
	db    *gorm.DB
	byApp map[uint]guardrails.Capability
}

// AppCapability implements scripting.CapabilitySource.
func (s *edgeCapabilitySource) AppCapability(ctx context.Context, appID uint) guardrails.Capability {
	return strictestCapability(ctx, s.db, appID, s.byApp[appID])
}

// installGuardrailCapabilities registers the snapshot's capabilities, or
// none (every app unattested). An unknown value is left out (acting).
func installGuardrailCapabilities(db *gorm.DB, cfgs []*pb.AppGuardrailCapabilityConfig) {
	src := &edgeCapabilitySource{db: db, byApp: map[uint]guardrails.Capability{}}
	for _, c := range cfgs {
		if c == nil || c.AppId == 0 {
			continue
		}
		capability, err := guardrails.ParseCapability(c.Capability)
		if err != nil || capability == guardrails.CapabilityUnattested {
			continue
		}
		src.byApp[uint(c.AppId)] = capability
	}
	if len(src.byApp) == 0 {
		scripting.SetCapabilitySource(nil)
		return
	}
	scripting.SetCapabilitySource(src)
}
