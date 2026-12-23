package services

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Token user links on the edge (TAS-84 znqr.27, identity contract R12):
// which Studio user each verified token subject is, for the users this
// edge can serve. The control plane sends them with the token binding
// table (TokenBindingTable.user_links): whole in a full table, and in a
// delta when they changed. They are held with the table, stored in the
// background and loaded at start. Each carries the user's entitlements (TAS-84
// znqr.25), which narrow what an agent acting for the user, or the user's
// own token, may reach (EntitlementsOf).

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
	// HasMemberApp: the user has a project member App this edge may
	// serve, so a token can act as the user (R12).
	HasMemberApp bool
	// Disabled: the user is disabled, so the subject's tokens are refused.
	Disabled bool
}

// userLinks is the links held, and their hash ("" when none were ever
// sent: an edge that has not heard from a control plane that sends them).
type userLinks struct {
	links map[userLinkKey]UserLink
	// entitlements is each linked user's entitlements, none for a disabled
	// user.
	entitlements map[uint]*delegation.Entitlements
	hash         string
	// legacy: the control plane sent no entitlements
	// (TokenBindingTable.entitlements_set false). Its links are the users
	// with a member App, and no user's entitlements are known.
	legacy bool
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
	legacy := false
	for _, r := range rows {
		pbs = append(pbs, &pb.TokenUserLink{IssuerId: r.IssuerID, IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: r.UserID, DefaultProjectId: r.DefaultProjectID,
			HasMemberApp: r.HasMemberApp, Disabled: r.Disabled, Entitlements: decodeEntitlements(r.Entitlements)})
		if !r.EntitlementsSet {
			legacy = true
		}
	}
	return newUserLinks(pbs, legacy), nil
}

// decodeEntitlements reads stored entitlements; none, or ones that do not
// decode, entitle to nothing.
func decodeEntitlements(s string) *pb.UserEntitlements {
	var e delegation.Entitlements
	if s == "" || json.Unmarshal([]byte(s), &e) != nil {
		return nil
	}
	return tokenbinding.EntitlementsPB(&e)
}

// encodeEntitlements is e as stored.
func encodeEntitlements(e *delegation.Entitlements) string {
	if e == nil {
		return ""
	}
	b, err := json.Marshal(e)
	if err != nil {
		return ""
	}
	return string(b)
}

// newUserLinks holds links; legacy: from a control plane that sent no
// entitlements, whose links are the users with a member App (as it
// filtered them), hashed as it hashes them.
func newUserLinks(links []*pb.TokenUserLink, legacy bool) userLinks {
	links = tokenbinding.UserLinks(links)
	m := make(map[userLinkKey]UserLink, len(links))
	ents := make(map[uint]*delegation.Entitlements, len(links))
	for _, l := range links {
		m[userLinkKey{l.IssuerId, l.Subject}] = UserLink{IssuerKey: l.IssuerKey, UserID: uint(l.UserId), DefaultProjectID: uint(l.DefaultProjectId),
			HasMemberApp: l.HasMemberApp || legacy, Disabled: l.Disabled}
		if l.Disabled {
			continue
		}
		if _, ok := ents[uint(l.UserId)]; !ok && !legacy {
			ents[uint(l.UserId)] = tokenbinding.Entitlements(l.Entitlements)
		}
	}
	if legacy {
		return userLinks{links: m, entitlements: ents, hash: tokenbinding.LegacyUserLinksHash(links), legacy: true}
	}
	return userLinks{links: m, entitlements: ents, hash: tokenbinding.UserLinksHash(links)}
}

// ApplyUserLinks holds the token user links sent with a table
// (grpc.UserLinksSink): set false (a full table from a control plane that
// sends none) drops them, so no token acts as a user. Like the table, they
// are in use when it returns and stored in the background; the error is
// always nil.
func (s *TokenBindingStore) ApplyUserLinks(set bool, links []*pb.TokenUserLink) error {
	return s.ApplyUserLinksFrom(set, true, links)
}

// ApplyUserLinksFrom is ApplyUserLinks for a message that says whether its
// links carry the entitlements (TokenBindingTable.entitlements_set).
func (s *TokenBindingStore) ApplyUserLinksFrom(set, withEntitlements bool, links []*pb.TokenUserLink) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	next := userLinks{}
	if set {
		next = newUserLinks(links, !withEntitlements)
	}
	s.mu.Lock()
	// The hash covers what is stored; no links are stored as no rows.
	changed := next.hash != s.users.hash && len(next.links)+len(s.users.links) > 0
	s.users = next
	s.mu.Unlock()
	if changed {
		s.lists.store("the token user links", s.storeUserLinks)
	}
	return nil
}

// storeUserLinks stores the links held, as storeTable does the table.
func (s *TokenBindingStore) storeUserLinks(ctx context.Context) error {
	db := s.db.WithContext(ctx)
	if s.storedUsers == nil {
		stored, err := loadUserLinks(db)
		if err != nil {
			return err
		}
		s.storedUsers = &stored
	}
	s.mu.RLock()
	next := s.users // replaced whole, never changed
	s.mu.RUnlock()
	change := changeOf(s.storedUsers.links, next.links, s.storedUsers.rows(), next.rows())
	unknown, err := inTransaction(db, func(tx *gorm.DB) error {
		return change.write(tx, []string{"issuer_id", "subject"}, func(k userLinkKey) []interface{} {
			return []interface{}{k.issuerID, k.subject}
		}, []string{"issuer_key", "user_id", "default_project_id", "has_member_app", "entitlements", "entitlements_set", "disabled"})
	})
	switch {
	case err == nil:
		s.storedUsers = &next
	case unknown:
		s.storedUsers = nil
	}
	return err
}

// rows returns the row of each link.
func (u *userLinks) rows() func(userLinkKey, UserLink) database.TokenUserLink {
	encoded := make(map[uint]string, len(u.entitlements)) // once per user, not per link
	return func(k userLinkKey, l UserLink) database.TokenUserLink {
		e, ok := encoded[l.UserID]
		if !ok {
			e = encodeEntitlements(u.entitlements[l.UserID])
			encoded[l.UserID] = e
		}
		return database.TokenUserLink{IssuerID: k.issuerID, Subject: k.subject, IssuerKey: l.IssuerKey, UserID: uint32(l.UserID), DefaultProjectID: uint32(l.DefaultProjectID),
			HasMemberApp: l.HasMemberApp, Disabled: l.Disabled, Entitlements: e, EntitlementsSet: !u.legacy}
	}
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

// EntitlementsKnown reports whether the control plane sends the users'
// entitlements (false: one that predates them; a delegated request is
// then answered 503, as no user's entitlements can be checked).
func (s *TokenBindingStore) EntitlementsKnown() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.users.legacy
}

// EntitlementsOf returns the entitlements of a linked user (TAS-84
// znqr.25). ok is false for a user this edge holds no link of: the caller
// refuses, never lets the request through.
func (s *TokenBindingStore) EntitlementsOf(userID uint) (e *delegation.Entitlements, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok = s.users.entitlements[userID]
	return e, ok
}
