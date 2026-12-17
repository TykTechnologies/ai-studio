package services

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Token user links on the edge (TAS-84 znqr.27, identity contract R12):
// which Studio user each verified token subject is, for the users this
// edge can serve. The control plane sends them with the token binding
// table (TokenBindingTable.user_links): whole in a full table, and in a
// delta when they changed. They are held with the table, stored before
// use and loaded at start.

// userLinkKey names a subject of an issuer.
type userLinkKey struct {
	issuerID uint32
	subject  string
}

// UserLink is the user a subject is linked to.
type UserLink struct {
	IssuerKey        string
	UserID           uint
	DefaultProjectID uint
}

// userLinks is the links held, and their hash ("" when none were ever
// sent: an edge that has not heard from a control plane that sends them).
type userLinks struct {
	links map[userLinkKey]UserLink
	hash  string
}

// loadUserLinks reads the stored links.
func loadUserLinks(db *gorm.DB) (userLinks, error) {
	var rows []database.TokenUserLink
	if err := db.Find(&rows).Error; err != nil {
		return userLinks{}, fmt.Errorf("load the token user links: %w", err)
	}
	if len(rows) == 0 {
		return userLinks{}, nil
	}
	pbs := make([]*pb.TokenUserLink, 0, len(rows))
	for _, r := range rows {
		pbs = append(pbs, &pb.TokenUserLink{IssuerId: r.IssuerID, IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: r.UserID, DefaultProjectId: r.DefaultProjectID})
	}
	return newUserLinks(pbs), nil
}

func newUserLinks(links []*pb.TokenUserLink) userLinks {
	links = tokenbinding.UserLinks(links)
	m := make(map[userLinkKey]UserLink, len(links))
	for _, l := range links {
		m[userLinkKey{l.IssuerId, l.Subject}] = UserLink{IssuerKey: l.IssuerKey, UserID: uint(l.UserId), DefaultProjectID: uint(l.DefaultProjectId)}
	}
	return userLinks{links: m, hash: tokenbinding.UserLinksHash(links)}
}

// ApplyUserLinks holds the token user links sent with a table
// (grpc.UserLinksSink): set false (a full table from a control plane that
// sends none) drops them, so no token acts as a user. Like the table, they
// are in use at once and then stored; a failed store is returned, and the
// links held are used anyway.
func (s *TokenBindingStore) ApplyUserLinks(set bool, links []*pb.TokenUserLink) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	next := userLinks{}
	if set {
		next = newUserLinks(links)
	}
	s.mu.Lock()
	s.users = next
	s.mu.Unlock()
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&database.TokenUserLink{}).Error; err != nil {
			return err
		}
		if len(next.links) == 0 {
			return nil
		}
		rows := make([]database.TokenUserLink, 0, len(next.links))
		for k, l := range next.links {
			rows = append(rows, database.TokenUserLink{IssuerID: k.issuerID, Subject: k.subject, IssuerKey: l.IssuerKey, UserID: uint32(l.UserID), DefaultProjectID: uint32(l.DefaultProjectID)})
		}
		return tx.CreateInBatches(rows, 100).Error
	})
	if err = database.NoteWrite(database.WriteConfiguration, err); err != nil {
		return fmt.Errorf("store the token user links (they are used, but a restart before the next change loads the previous ones): %w", err)
	}
	return nil
}

// UserLinksHash is the hash of the token user links held ("" when none
// were ever sent), compared with HeartbeatResponse.user_links_hash.
func (s *TokenBindingStore) UserLinksHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users.hash
}

// LookupUser returns the user a subject of an issuer is linked to.
func (s *TokenBindingStore) LookupUser(issuerID uint32, subject string) (UserLink, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	l, ok := s.users.links[userLinkKey{issuerID, subject}]
	return l, ok
}
