package spendanomaly

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/simonfxr/pubsub"
)

// The object deletion topics (services.TopicAppDeleted and friends; not
// imported, to keep this package free of package services) and the scope
// each one removes.
var deletionTopics = map[string]ScopeType{
	"system.app.deleted":   ScopeApp,
	"system.llm.deleted":   ScopeLLM,
	"system.group.deleted": ScopeTeam,
}

// ResolveScopeRemoved resolves the scope's open anomalies in every currency
// with reason scope_removed; their name snapshots are kept (EC-18).
func (s *Store) ResolveScopeRemoved(ctx context.Context, scope Key) (int, error) {
	var n int
	err := s.tx(ctx, func(w *writer) error {
		var err error
		n, err = w.resolveOpen(ResolveScopeRemoved, s.now().UTC(),
			"scope_type = ? AND scope_id = ?", string(scope.Type), scope.ID)
		return err
	})
	return n, err
}

// SweepRemovedScopes resolves the open anomalies of Apps, LLMs and Teams
// that no longer exist (deleted, or soft-deleted). It backs the deletion
// subscriber, whose events are lost when Studio stops before handling them;
// the scheduler runs it every run.
func (s *Store) SweepRemovedScopes(ctx context.Context) (int, error) {
	tables := []struct {
		scope ScopeType
		model any
	}{
		{ScopeApp, &models.App{}},
		{ScopeLLM, &models.LLM{}},
		{ScopeTeam, &models.Group{}},
	}
	var n int
	err := s.tx(ctx, func(w *writer) error {
		at := s.now().UTC()
		for _, t := range tables {
			var ids []uint
			if err := w.tx.Model(&models.SpendAnomaly{}).Distinct("scope_id").
				Where("scope_type = ? AND status IN ?", string(t.scope), openStatuses).
				Pluck("scope_id", &ids).Error; err != nil {
				return fmt.Errorf("list open %s anomalies: %w", t.scope, err)
			}
			if len(ids) == 0 {
				continue
			}
			var live []uint
			if err := w.tx.Model(t.model).Where("id IN ?", ids).Pluck("id", &live).Error; err != nil {
				return fmt.Errorf("check %s scopes: %w", t.scope, err)
			}
			gone := missing(ids, live)
			if len(gone) == 0 {
				continue
			}
			k, err := w.resolveOpen(ResolveScopeRemoved, at, "scope_type = ? AND scope_id IN ?", string(t.scope), gone)
			if err != nil {
				return err
			}
			n += k
		}
		return nil
	})
	return n, err
}

// SweepEdition resolves the open Team anomalies with reason edition_changed
// when the Team scope is not active (Teams are Enterprise and need a valid
// license, EC-34). The scheduler runs it every run.
func (s *Store) SweepEdition(ctx context.Context, teamScopeActive bool) (int, error) {
	if teamScopeActive {
		return 0, nil
	}
	var n int
	err := s.tx(ctx, func(w *writer) error {
		var err error
		n, err = w.resolveOpen(ResolveEditionChanged, s.now().UTC(), "scope_type = ?", string(ScopeTeam))
		return err
	})
	return n, err
}

// SubscribeDeletions resolves a deleted App's, LLM's or Team's open
// anomalies when its system.*.deleted event arrives. Copies relayed from
// another replica are skipped: the replica that deleted the object handles
// its own event. It returns the function that unsubscribes.
func (s *Store) SubscribeDeletions(ctx context.Context, bus eventbridge.Bus) (stop func()) {
	var subs []*pubsub.Subscription
	for topic, scope := range deletionTopics {
		subs = append(subs, bus.Subscribe(topic, func(ev eventbridge.Event) {
			if ev.RelayedFrom != "" {
				return
			}
			var p struct {
				ObjectID uint `json:"object_id"`
			}
			if err := json.Unmarshal(ev.Payload, &p); err != nil || p.ObjectID == 0 {
				logger.Log.Warn().Str("topic", ev.Topic).Msg("Spend anomalies: deletion event without an object id")
				return
			}
			if _, err := s.ResolveScopeRemoved(ctx, Key{Type: scope, ID: p.ObjectID}); err != nil {
				// The sweep resolves it on the next run.
				logger.Log.Warn().Err(err).Str("topic", ev.Topic).Uint("object_id", p.ObjectID).
					Msg("Spend anomalies: could not resolve a removed scope's anomalies")
			}
		}))
	}
	return func() {
		for _, sub := range subs {
			bus.Unsubscribe(sub)
		}
	}
}

// missing returns the ids not in live.
func missing(ids, live []uint) []uint {
	have := make(map[uint]bool, len(live))
	for _, id := range live {
		have[id] = true
	}
	var out []uint
	for _, id := range ids {
		if !have[id] {
			out = append(out, id)
		}
	}
	return out
}
