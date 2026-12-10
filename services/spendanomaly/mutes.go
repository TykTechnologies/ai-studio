package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// muteStartSlack is how far in the past a mute may start: a form submitted
// a moment after its start time is not refused (EC-41).
const muteStartSlack = time.Minute

// muteReasonMax bounds a mute's reason.
const muteReasonMax = 1000

// ErrInvalidMute is returned for a mute that cannot be stored; the message
// says which field and why.
var ErrInvalidMute = errors.New("invalid spend anomaly mute")

// ErrMuteCancelled is returned for a change to a cancelled mute.
var ErrMuteCancelled = errors.New("spend anomaly mute is cancelled")

// MuteRules are what a mute is validated against.
type MuteRules struct {
	// Now is the request time; a new start may be up to a minute before it.
	Now time.Time
	// TeamScopeActive allows Team mutes (TeamScopeActive).
	TeamScopeActive bool
}

// ValidateMute checks a mute's scope, period and reason. checkStart is
// false when the start is unchanged on an update: a running mute keeps its
// start in the past.
func (s *Store) ValidateMute(ctx context.Context, m models.SpendAnomalyMute, rules MuteRules, checkStart bool) error {
	return validateMute(s.db.WithContext(ctx), m, rules, checkStart)
}

// validateMute is ValidateMute on db (a transaction's, inside one).
func validateMute(db *gorm.DB, m models.SpendAnomalyMute, rules MuteRules, checkStart bool) error {
	if strings.TrimSpace(m.Reason) == "" {
		return fmt.Errorf("%w: a reason is required", ErrInvalidMute)
	}
	if len(m.Reason) > muteReasonMax {
		return fmt.Errorf("%w: the reason is longer than %d characters", ErrInvalidMute, muteReasonMax)
	}
	if m.StartsAt.IsZero() || m.EndsAt.IsZero() {
		return fmt.Errorf("%w: starts_at and ends_at are required", ErrInvalidMute)
	}
	if checkStart && m.StartsAt.Before(rules.Now.Add(-muteStartSlack)) {
		return fmt.Errorf("%w: starts_at is in the past", ErrInvalidMute)
	}
	if !m.EndsAt.After(m.StartsAt) {
		return fmt.Errorf("%w: ends_at must be after starts_at", ErrInvalidMute)
	}
	var table any
	switch ScopeType(m.ScopeType) {
	case ScopeOrg:
		if m.ScopeID != 0 {
			return fmt.Errorf("%w: the org scope has scope_id 0", ErrInvalidMute)
		}
		return nil
	case ScopeApp:
		table = &models.App{}
	case ScopeLLM:
		table = &models.LLM{}
	case ScopeTeam:
		if !rules.TeamScopeActive {
			return fmt.Errorf("%w: Team mutes need Enterprise Teams and a valid license", ErrInvalidMute)
		}
		table = &models.Group{}
	default:
		return fmt.Errorf("%w: scope_type must be app, llm, team or org", ErrInvalidMute)
	}
	var n int64
	if err := db.Model(table).Where("id = ?", m.ScopeID).Count(&n).Error; err != nil {
		return fmt.Errorf("check spend anomaly mute scope: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: no %s with id %d", ErrInvalidMute, m.ScopeType, m.ScopeID)
	}
	return nil
}

// CreateMute stores a mute and, in the same transaction, tells the holders
// of the scope's open anomalies: each emits cost.anomaly.status_changed
// (action muted, with the mute's reason, creator and period). The anomaly
// itself is left as it is; detection skips the scope while the mute lasts
// (EC-40). A scope without an open anomaly emits nothing (the mute itself
// is audited by the API). The caller validates the mute first.
func (s *Store) CreateMute(ctx context.Context, mute *models.SpendAnomalyMute) error {
	return s.tx(ctx, func(w *writer) error {
		if err := w.tx.Create(mute).Error; err != nil {
			return fmt.Errorf("create spend anomaly mute: %w", err)
		}
		return w.muted(*mute)
	})
}

// muted emits status_changed (muted) for the mute's scope's open anomalies.
func (w *writer) muted(mute models.SpendAnomalyMute) error {
	var open []models.SpendAnomaly
	if err := w.locked().Where("scope_type = ? AND scope_id = ? AND status IN ?",
		mute.ScopeType, mute.ScopeID, openStatuses).Order("id").Find(&open).Error; err != nil {
		return fmt.Errorf("load open spend anomalies: %w", err)
	}
	at := w.s.now().UTC()
	starts, ends := mute.StartsAt.UTC(), mute.EndsAt.UTC()
	for i := range open {
		change := &EventChange{
			Action: ActionMuted, ActorID: mute.CreatedBy, Reason: mute.Reason,
			StartsAt: &starts, EndsAt: &ends,
		}
		if err := w.emit(&open[i], TopicStatusChanged, change, at); err != nil {
			return err
		}
	}
	return nil
}

// UpdateMute changes a mute in one transaction with the row locked: change
// gets the stored mute and returns the mute to store, which is validated
// against rules (a start that did not change may be in the past). The
// scope cannot change. A cancelled mute is refused with ErrMuteCancelled
// unless revive is set (an external-ID apply declares the mute anew), which
// clears its cancellation. An error from change is returned as it is.
func (s *Store) UpdateMute(ctx context.Context, id uint, revive bool, rules MuteRules, change func(stored models.SpendAnomalyMute) (models.SpendAnomalyMute, error)) (models.SpendAnomalyMute, error) {
	var out models.SpendAnomalyMute
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stored models.SpendAnomalyMute
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&stored, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("load spend anomaly mute %d: %w", id, err)
		}
		if stored.CancelledAt != nil && !revive {
			return ErrMuteCancelled
		}
		next, err := change(stored)
		if err != nil {
			return err
		}
		if next.ScopeType != stored.ScopeType || next.ScopeID != stored.ScopeID {
			return fmt.Errorf("%w: a mute's scope cannot change", ErrInvalidMute)
		}
		if err := validateMute(tx, next, rules, !next.StartsAt.Equal(stored.StartsAt)); err != nil {
			return err
		}
		next.ID, next.CreatedAt, next.CreatedBy = stored.ID, stored.CreatedAt, stored.CreatedBy
		if revive {
			next.CancelledAt = nil
		}
		if err := tx.Save(&next).Error; err != nil {
			return fmt.Errorf("save spend anomaly mute %d: %w", id, err)
		}
		out = next
		return nil
	})
	return out, err
}

// CancelMute ends a mute now (cancelled_at): it no longer silences its scope,
// but still covers the time it was in force (MuteSource). Cancelling a
// cancelled mute changes nothing.
func (s *Store) CancelMute(ctx context.Context, id uint) (models.SpendAnomalyMute, error) {
	var out models.SpendAnomalyMute
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("load spend anomaly mute %d: %w", id, err)
		}
		if out.CancelledAt != nil {
			return nil
		}
		at := s.now().UTC()
		out.CancelledAt = &at
		if err := tx.Model(&out).Update("cancelled_at", at).Error; err != nil {
			return fmt.Errorf("cancel spend anomaly mute %d: %w", id, err)
		}
		return nil
	})
	return out, err
}

// MuteStore is the MuteSource on the mutes table.
type MuteStore struct {
	db *gorm.DB
}

var _ MuteSource = (*MuteStore)(nil)

// NewMuteStore returns the MuteSource on db.
func NewMuteStore(db *gorm.DB) *MuteStore { return &MuteStore{db: db} }

// Overlapping implements MuteSource: the mutes with starts_at < to and an
// effective end (ends_at, or cancelled_at when earlier) after both from and
// starts_at, with EndsAt set to that effective end.
func (m *MuteStore) Overlapping(ctx context.Context, from, to time.Time) ([]models.SpendAnomalyMute, error) {
	var out []models.SpendAnomalyMute
	from, to = from.UTC(), to.UTC()
	if err := m.db.WithContext(ctx).
		Where("starts_at < ? AND ends_at > ?", to, from).
		Where("cancelled_at IS NULL OR (cancelled_at > ? AND cancelled_at > starts_at)", from).
		Order("id").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list spend anomaly mutes: %w", err)
	}
	for i := range out {
		if c := out[i].CancelledAt; c != nil && c.Before(out[i].EndsAt) {
			out[i].EndsAt = *c
		}
	}
	return out, nil
}
