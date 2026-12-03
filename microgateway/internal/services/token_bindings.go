package services

import (
	"fmt"
	"sync"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TokenBindingStore is the edge's token binding table (TAS-51,
// pkg/tokenbinding): which issuer client authenticates as which App. The
// control plane sends it on its stream, in full or as deltas; each table
// applied is stored (database.TokenBinding) before it is used, and loaded
// at start, so a restarted edge refuses a revoked client from its first
// request, before the control plane answers.
type TokenBindingStore struct {
	db *gorm.DB

	// applyMu serialises Apply; mu guards the table, held only to read it
	// or swap it, so lookups never wait on the database.
	applyMu sync.Mutex
	mu      sync.RWMutex
	table tokenbinding.Table
	hash  string
}

// NewTokenBindingStore loads the stored table.
func NewTokenBindingStore(db *gorm.DB) (*TokenBindingStore, error) {
	var rows []database.TokenBinding
	if err := db.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load the token binding table: %w", err)
	}
	t := make(tokenbinding.Table, len(rows))
	for _, r := range rows {
		t[tokenbinding.Key{IssuerID: r.IssuerID, TenantID: r.TenantID, ClientID: r.ClientID}] = r.AppID
	}
	return &TokenBindingStore{db: db, table: t, hash: t.Hash()}, nil
}

// Hash is the hash of the table held.
func (s *TokenBindingStore) Hash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hash
}

// Lookup returns the App a client is bound to.
func (s *TokenBindingStore) Lookup(issuerID uint32, tenantID, clientID string) (appID uint32, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	appID, ok = s.table[tokenbinding.Key{IssuerID: issuerID, TenantID: tenantID, ClientID: clientID}]
	return appID, ok
}

// Apply applies a table or delta from the control plane and stores the
// result. tokenbinding.ErrNeedFull: the delta is for another table; the
// caller asks for the full table, and the table held is kept. A table that
// cannot be stored is used anyway (a revocation must not wait for disk
// space) and the error returned; the next table stored replaces it whole.
func (s *TokenBindingStore) Apply(msg *pb.TokenBindingTable) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	// Only Apply changes the table, so it is safe to read unlocked here.
	next, err := tokenbinding.Apply(s.table, s.hash, msg)
	if err != nil {
		return err
	}
	// In use at once (a revocation must not wait on the disk), then stored.
	hash := next.Hash()
	s.mu.Lock()
	s.table, s.hash = next, hash
	s.mu.Unlock()

	rows := make([]database.TokenBinding, 0, len(next))
	for k, app := range next {
		rows = append(rows, database.TokenBinding{IssuerID: k.IssuerID, TenantID: k.TenantID, ClientID: k.ClientID, AppID: app})
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&database.TokenBinding{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.CreateInBatches(rows, 100).Error
	})
	if err = database.NoteWrite(database.WriteConfiguration, err); err != nil {
		return fmt.Errorf("store the token binding table (it is used, but a restart before the next change loads the previous one): %w", err)
	}
	return nil
}
