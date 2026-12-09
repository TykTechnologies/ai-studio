package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrNotFound is returned for an anomaly that does not exist.
var ErrNotFound = errors.New("spend anomaly not found")

// ErrInvalidTransition is returned for an action the anomaly's status does
// not allow (acknowledging an acknowledged anomaly, acting on a resolved
// one).
var ErrInvalidTransition = errors.New("spend anomaly: action not allowed in this status")

// Acknowledge marks an open anomaly acknowledged and emits
// cost.anomaly.status_changed with the actor and reason. Detection keeps
// updating it, escalating and resolving it.
func (s *Store) Acknowledge(ctx context.Context, id, actorID uint, reason string) (*models.SpendAnomaly, error) {
	return s.act(ctx, id, actorID, reason, ActionAcknowledged, []string{models.SpendAnomalyStatusOpen})
}

// MarkExpected closes an open or acknowledged anomaly as expected, keeps its
// window out of later baselines, and emits cost.anomaly.status_changed.
func (s *Store) MarkExpected(ctx context.Context, id, actorID uint, reason string) (*models.SpendAnomaly, error) {
	return s.act(ctx, id, actorID, reason, ActionExpected, openStatuses)
}

// Resolve resolves an open or acknowledged anomaly (reason manual) and emits
// cost.anomaly.resolved with the actor and reason.
func (s *Store) Resolve(ctx context.Context, id, actorID uint, reason string) (*models.SpendAnomaly, error) {
	return s.act(ctx, id, actorID, reason, ActionResolved, openStatuses)
}

func (s *Store) act(ctx context.Context, id, actorID uint, reason string, action Action, from []string) (*models.SpendAnomaly, error) {
	var a models.SpendAnomaly
	err := s.tx(ctx, func(w *writer) error {
		if err := w.locked().Take(&a, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("load spend anomaly %d: %w", id, err)
		}
		if !slices.Contains(from, a.Status) {
			return fmt.Errorf("%w: %s is %s", ErrInvalidTransition, string(action), a.Status)
		}
		at := s.now().UTC()
		a.ActorID, a.ActionReason = actorID, reason
		change := &EventChange{Action: action, ActorID: actorID, Reason: reason}
		switch action {
		case ActionAcknowledged:
			a.Status = models.SpendAnomalyStatusAcknowledged
		case ActionExpected:
			a.Status = models.SpendAnomalyStatusExpected
			if err := w.exclude(Key{Type: ScopeType(a.ScopeType), ID: a.ScopeID},
				Window{Granularity: Granularity(a.Granularity), Start: a.WindowStart}, models.SpendExclusionExpected); err != nil {
				return err
			}
		case ActionResolved:
			return w.resolve(&a, ResolveManual, change, at)
		}
		if err := w.save(&a); err != nil {
			return err
		}
		return w.emit(&a, TopicStatusChanged, change, at)
	})
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// resolveOpen resolves every open or acknowledged anomaly matching where
// with reason (scope removal, edition change). Rows are locked in id order,
// so two sweeps over overlapping scopes do not deadlock; one resolved by a
// concurrent writer is skipped (one cost.anomaly.resolved per anomaly).
func (w *writer) resolveOpen(reason ResolveReason, at time.Time, where string, args ...any) (int, error) {
	var open []models.SpendAnomaly
	q := w.locked().Where("status IN ?", openStatuses).Where(where, args...).Order("id")
	if err := q.Find(&open).Error; err != nil {
		return 0, fmt.Errorf("load open spend anomalies: %w", err)
	}
	for i := range open {
		if err := w.resolve(&open[i], reason, nil, at); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}
