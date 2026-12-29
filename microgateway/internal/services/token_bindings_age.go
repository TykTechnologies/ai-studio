package services

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// How old the table, the user links and the agent lists may be (TAS-84
// znqr.430). An edge cut off from its control plane learns of no change to
// them, so past EDGE_CREDENTIAL_SYNC_MAX_AGE it answers a token that is
// looked up in them with a retryable 503, as it does for its other
// credentials, until the control plane confirms them again.

// tokenBindingsTopic is the sync_states row with the last confirmation. Its
// sequence_number authenticates the time (controlContactTag): the agents and
// SPIFFE bindings are stored sealed, and whoever can write the database must
// not be able to keep an old list in use. Without a snapshot store, which
// every edge has, neither those lists nor the time are stored.
const tokenBindingsTopic = "token.bindings"

// confirmedSaveInterval is the least time between two writes of it.
const confirmedSaveInterval = time.Minute

// SetMaxAge limits how long the store is used after its last confirmation;
// 0, the default, is no limit. Call it before the store is used.
func (s *TokenBindingStore) SetMaxAge(d time.Duration) { s.maxAge = d }

// Confirm notes that the control plane has just said that what the edge
// holds is current: with a full table, or a heartbeat with the same hashes.
func (s *TokenBindingStore) Confirm() { s.confirmAt(time.Now()) }

func (s *TokenBindingStore) confirmAt(now time.Time) {
	s.confirmed.Store(now.UnixNano())
	if s.lists == nil || s.lists.sealer == nil {
		return
	}
	// The time is of what is stored: when a write failed or is still to be
	// made, a restart loads something older, which was not confirmed now. So
	// it is written after those, in the background like them.
	s.lists.whenStored(func(ctx context.Context) { s.storeConfirmed(ctx, now) })
}

func (s *TokenBindingStore) storeConfirmed(ctx context.Context, now time.Time) {
	// By the wall clock, as it is stored. One set back since the last write
	// is written at once: the row's time may be in the future now.
	now = now.UTC().Round(0)
	if since := now.Sub(s.confirmedSaved); since >= 0 && since < s.saveInterval() {
		return
	}
	row := database.SyncState{Topic: tokenBindingsTopic, LastSyncAt: now.Truncate(time.Second)}
	row.SequenceNumber = controlContactTag(s.lists.sealer.contactKey, tokenBindingsTopic, row.LastSyncAt)
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "topic"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_sync_at", "sequence_number", "updated_at"}),
	}).Create(&row).Error
	if err = database.NoteWrite(database.WriteControlContact, err); err != nil {
		log.Warn().Err(err).Msg("Failed to store when the control plane last confirmed the token binding table; storing it at the next confirmation")
		return
	}
	s.confirmedSaved = now
}

// saveInterval is confirmedSaveInterval, shorter for a very short limit.
func (s *TokenBindingStore) saveInterval() time.Duration {
	if tenth := s.maxAge / 10; tenth > 0 && tenth < confirmedSaveInterval {
		return tenth
	}
	return confirmedSaveInterval
}

func (s *TokenBindingStore) loadConfirmed() error {
	if s.lists == nil || s.lists.sealer == nil {
		return nil
	}
	var state database.SyncState
	if err := s.db.Where("topic = ?", tokenBindingsTopic).Limit(1).Find(&state).Error; err != nil {
		return fmt.Errorf("read when the token binding table was confirmed: %w", err)
	}
	if state.LastSyncAt.IsZero() {
		return nil
	}
	if state.SequenceNumber != controlContactTag(s.lists.sealer.contactKey, tokenBindingsTopic, state.LastSyncAt) {
		log.Warn().Time("recorded", state.LastSyncAt).
			Msg("The recorded time of the token binding table's last confirmation is not authentic (it was changed in the database, or written under another ENCRYPTION_KEY): ignoring it")
		return nil
	}
	s.confirmed.Store(state.LastSyncAt.UnixNano())
	return nil
}

// tooOld is coresvc.ErrCredentialCheckUnavailable when the store may not be
// used at now: the last confirmation is longer ago than the limit, there was
// none, or its age is not known, as the clock was set back since
// (controlContactSkew).
func (s *TokenBindingStore) tooOld(now time.Time) error {
	if s.maxAge <= 0 {
		return nil
	}
	ns := s.confirmed.Load()
	if ns == 0 {
		return fmt.Errorf("%w: the control plane has not confirmed the token binding table yet", coresvc.ErrCredentialCheckUnavailable)
	}
	last := time.Unix(0, ns)
	if last.After(now.Add(controlContactSkew)) {
		return fmt.Errorf("%w: the control plane last confirmed the token binding table at %s, which is in the future: the clock was set back",
			coresvc.ErrCredentialCheckUnavailable, last.UTC().Format(time.RFC3339))
	}
	if now.Sub(last) > s.maxAge {
		return fmt.Errorf("%w: the control plane last confirmed the token binding table at %s, longer ago than EDGE_CREDENTIAL_SYNC_MAX_AGE",
			coresvc.ErrCredentialCheckUnavailable, last.UTC().Format(time.RFC3339))
	}
	return nil
}

// ServedApp returns the App a client is bound to; ok is false when it is not
// bound, or its App is switched off. An error (tooOld) means the table is too
// old to say.
func (s *TokenBindingStore) ServedApp(issuerID uint32, tenantID, clientID string) (appID uint32, ok bool, err error) {
	if err := s.tooOld(time.Now()); err != nil {
		return 0, false, err
	}
	b, ok := s.Lookup(issuerID, tenantID, clientID)
	if !ok || b.Off {
		return 0, false, nil
	}
	return b.AppID, true, nil
}

// bindingsReady is tooOld for the authenticator's store, logged now and then.
func (a *TokenAuthenticator) bindingsReady() error {
	if a.bindings == nil {
		return nil
	}
	err := a.bindings.tooOld(a.now())
	if err != nil && a.warnings.Allow("token-bindings-too-old") {
		log.Warn().Err(err).Msg("Token auth: refusing tokens until the control plane confirms the token binding table")
	}
	return err
}
