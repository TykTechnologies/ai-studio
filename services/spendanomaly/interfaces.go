package spendanomaly

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// Clock is the time source of every part. Parts take it as a now field and
// default it to time.Now; tests and the harness pass a fixed or advancing
// clock.
type Clock func() time.Time

// Lifecycle commits a run: it opens, escalates, updates and resolves
// anomalies per the state machine, writes their outbox events, and advances
// the run's watermark, all in one transaction. An error leaves nothing
// committed, and the same window is evaluated again on the next tick.
// A run with two candidates for one CandidateKey breaks the contract (the
// evaluator keeps one, by MetricPrecedes): Apply refuses it with an error
// before writing anything.
type Lifecycle interface {
	Apply(ctx context.Context, run RunResult) error
}

// Runner rolls up and runs every evaluation due at an instant, synchronously
// (the scheduler's tick, and the harness's evaluate endpoint). One instant
// can be due for an hourly, a daily and an early signal run.
type Runner interface {
	RunAt(ctx context.Context, at time.Time) ([]RunResult, error)
}

// MuteSource lists the mutes in force at some time in [from, to). A mute is
// in force over [starts_at, min(ends_at, cancelled_at)): a cancelled mute
// still covers the time before its cancellation, which was not evaluated
// and stays out of the baselines (EC-20), and one cancelled before it
// started covers nothing. Each mute is returned with EndsAt set to that
// effective end. A scope with any of them is not evaluated for that window.
type MuteSource interface {
	Overlapping(ctx context.Context, from, to time.Time) ([]models.SpendAnomalyMute, error)
}

// SettingsSource reads the detection settings: the stored row, or the
// defaults (enabled, medium sensitivity, no overrides) when there is none.
type SettingsSource interface {
	Settings(ctx context.Context) (models.SpendAnomalySettings, error)
}

// FloorProvider gives the floors in effect per currency: the scaled floor
// recomputed on every run, or the administrator's override. InEffect
// returns the floors of the last run, for GET settings.
type FloorProvider interface {
	Floors(ctx context.Context, currency string) (Floors, error)
	InEffect(ctx context.Context) (map[string]Floors, error)
}

// Publisher puts an outbox event on the bus. The outbox publisher marks the
// row published only when it returns nil; an error keeps it for a retry.
type Publisher interface {
	Publish(ctx context.Context, event eventbridge.Event) error
}
