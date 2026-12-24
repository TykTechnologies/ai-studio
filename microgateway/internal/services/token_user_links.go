package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Token user links on the edge (TAS-84 znqr.27, identity contract R12):
// which Studio user each verified token subject is, for the users this
// edge can serve. The control plane sends them with the token binding
// table (TokenBindingTable.user_links): whole in a full table, and in a
// delta when they changed. They are held with the table, stored before
// use and loaded at start. Each carries the user's entitlements (TAS-84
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
	// Groups is the last token the user's groups followed (znqr.312); nil
	// when none has. Shared: never modified.
	Groups *UserGroups
	// Disabled: the user is disabled, so the subject's tokens are refused.
	Disabled bool
}

// UserGroups is the last token a user's groups followed (TokenUserGroups):
// its issuer (0: another sign-in has set the groups since), the groups its
// claim mapped to, sorted, and when it was issued.
type UserGroups struct {
	IssuerID uint32   `json:"issuer_id"`
	GroupIDs []uint32 `json:"group_ids"`
	IssuedAt int64    `json:"issued_at"`
}

func (g *UserGroups) equal(o *UserGroups) bool {
	if g == nil || o == nil {
		return g == o
	}
	return g.IssuerID == o.IssuerID && g.IssuedAt == o.IssuedAt && slices.Equal(g.GroupIDs, o.GroupIDs)
}

// issuedAt is g's time, 0 when there is none.
func issuedAt(g *UserGroups) int64 {
	if g == nil {
		return 0
	}
	return g.IssuedAt
}

// userGroups is g as held.
func userGroups(g *pb.TokenUserGroups) *UserGroups {
	if g == nil {
		return nil
	}
	return &UserGroups{IssuerID: g.IssuerId, GroupIDs: g.GroupIds, IssuedAt: g.IssuedAt}
}

// userLinks is the links held, and their hash ("" when none were ever
// sent: an edge that has not heard from a control plane that sends them).
type userLinks struct {
	links map[userLinkKey]UserLink
	// byUser is the keys in links of each user, so that a change of one user
	// does not read the others' links.
	byUser map[uint][]userLinkKey
	// answered is, by user, when the control plane had read the links of its
	// last answer about the user (SyncTokenUserResponse.read_at). A list that
	// it began to read no later leaves what is held of the user (keep).
	answered map[uint]time.Time
	// entitlements is each linked user's entitlements, none for a disabled
	// user.
	entitlements map[uint]*delegation.Entitlements
	hash         string
	// groupsHash is the hash of the groups the links carry, "" like hash.
	groupsHash string
	// legacy: the control plane sent no entitlements
	// (TokenBindingTable.entitlements_set false). Its links are the users
	// with a member App, and no user's entitlements are known.
	legacy bool
}

// withoutKey is keys without k.
func withoutKey(keys []userLinkKey, k userLinkKey) []userLinkKey {
	return slices.DeleteFunc(keys, func(o userLinkKey) bool { return o == k })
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
	answered := map[uint]time.Time{}
	legacy := false
	for _, r := range rows {
		groups, at := decodeUserGroups(r.Groups)
		if !at.IsZero() {
			answered[uint(r.UserID)] = at
		}
		pbs = append(pbs, &pb.TokenUserLink{IssuerId: r.IssuerID, IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: r.UserID, DefaultProjectId: r.DefaultProjectID,
			HasMemberApp: r.HasMemberApp, Disabled: r.Disabled, Entitlements: decodeEntitlements(r.Entitlements), Groups: groups})
		if !r.EntitlementsSet {
			legacy = true
		}
	}
	u := newUserLinks(pbs, legacy)
	u.answered = answered
	return u, nil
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

// storedUserGroups is TokenUserLink.Groups: the link's groups, and when the
// control plane answered about its user (userLinks.answered), Unix
// nanoseconds.
type storedUserGroups struct {
	Groups     *UserGroups `json:"groups,omitempty"`
	AnsweredAt int64       `json:"answered_at,omitempty"`
}

// decodeUserGroups reads a stored record; one that does not decode is none,
// so the user's next token is taken to the control plane.
func decodeUserGroups(s string) (groups *pb.TokenUserGroups, answered time.Time) {
	var r storedUserGroups
	if s == "" || json.Unmarshal([]byte(s), &r) != nil {
		return nil, time.Time{}
	}
	if r.AnsweredAt != 0 {
		answered = time.Unix(0, r.AnsweredAt)
	}
	if g := r.Groups; g != nil {
		groups = &pb.TokenUserGroups{IssuerId: g.IssuerID, GroupIds: g.GroupIDs, IssuedAt: g.IssuedAt}
	}
	return groups, answered
}

// encodeUserGroups is g and answered as stored.
func encodeUserGroups(g *UserGroups, answered time.Time) string {
	r := storedUserGroups{Groups: g}
	if !answered.IsZero() {
		r.AnsweredAt = answered.UnixNano()
	}
	if r == (storedUserGroups{}) {
		return ""
	}
	b, err := json.Marshal(r)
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
	byUser := make(map[uint][]userLinkKey, len(links))
	ents := make(map[uint]*delegation.Entitlements, len(links))
	for _, l := range links {
		k := userLinkKey{l.IssuerId, l.Subject}
		byUser[uint(l.UserId)] = append(byUser[uint(l.UserId)], k)
		m[k] = UserLink{IssuerKey: l.IssuerKey, UserID: uint(l.UserId), DefaultProjectID: uint(l.DefaultProjectId),
			HasMemberApp: l.HasMemberApp || legacy, Disabled: l.Disabled, Groups: userGroups(l.Groups)}
		if l.Disabled {
			continue
		}
		if _, ok := ents[uint(l.UserId)]; !ok && !legacy {
			ents[uint(l.UserId)] = tokenbinding.Entitlements(l.Entitlements)
		}
	}
	if legacy {
		return userLinks{links: m, byUser: byUser, entitlements: ents, hash: tokenbinding.LegacyUserLinksHash(links), groupsHash: tokenbinding.UserGroupsHash(links), legacy: true}
	}
	return userLinks{links: m, byUser: byUser, entitlements: ents, hash: tokenbinding.UserLinksHash(links), groupsHash: tokenbinding.UserGroupsHash(links)}
}

// drop removes a user's links and entitlements.
func (u *userLinks) drop(id uint) {
	for _, k := range u.byUser[id] {
		delete(u.links, k)
	}
	delete(u.byUser, id)
	delete(u.entitlements, id)
}

// dropLink removes a link, and the entitlements of its user when it was the
// last one.
func (u *userLinks) dropLink(k userLinkKey) {
	id := u.links[k].UserID
	delete(u.links, k)
	if u.byUser[id] = withoutKey(u.byUser[id], k); len(u.byUser[id]) == 0 {
		u.drop(id)
	}
}

// keep has u, a list that the control plane began to read at readAt, leave
// what held has of each user it has answered about since: the list may be
// from before that answer. What it has of the other users is used, except a
// subject that is such a user's. A user the list has as disabled is disabled
// all the same, as that only takes access away.
func (u *userLinks) keep(held *userLinks, readAt time.Time) {
	u.answered = held.answered
	// First: below, a subject that has moved takes its former user's link.
	off := map[uint]bool{}
	for _, l := range u.links {
		if l.Disabled {
			off[l.UserID] = true
		}
	}
	for id, at := range held.answered {
		if readAt.After(at) {
			continue
		}
		disabled := off[id]
		u.drop(id)
		for _, k := range held.byUser[id] {
			l := held.links[k]
			l.Disabled = l.Disabled || disabled
			if l.Disabled {
				l.HasMemberApp, l.DefaultProjectID = false, 0
			}
			u.dropLink(k)
			u.links[k] = l
			u.byUser[id] = append(u.byUser[id], k)
		}
		if e, ok := held.entitlements[id]; ok && !disabled {
			u.entitlements[id] = e
		}
		u.hash, u.groupsHash = replacedLinksHash, replacedLinksHash
	}
}

// ApplyUserLinks holds the token user links sent with a table
// (grpc.UserLinksSink): set false (a full table from a control plane that
// sends none) drops them, so no token acts as a user. Like the table, they
// are in use at once and then stored; a failed store is returned, and the
// links held are used anyway.
func (s *TokenBindingStore) ApplyUserLinks(set bool, links []*pb.TokenUserLink) error {
	return s.ApplyUserLinksFrom(set, true, links, time.Time{})
}

// ApplyUserLinksFrom is ApplyUserLinks for a message that says whether its
// links carry the entitlements (TokenBindingTable.entitlements_set) and when
// the control plane began to read them (user_links_read_at). A list from
// before its last answer about a user (ReplaceUser) leaves what is held of
// that user, but for a disabled one. A zero readAt is an older control plane,
// or an unlicensed namespace: the whole list is used, whatever was answered.
func (s *TokenBindingStore) ApplyUserLinksFrom(set, withEntitlements bool, links []*pb.TokenUserLink, readAt time.Time) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	next := userLinks{}
	if set {
		next = newUserLinks(links, !withEntitlements)
	}
	s.mu.Lock()
	if !readAt.IsZero() {
		next.keep(&s.users, readAt)
	}
	s.users = next
	s.usersSeq++
	s.usersListSeq, s.userSeq = s.usersSeq, nil
	s.mu.Unlock()
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&database.TokenUserLink{}).Error; err != nil {
			return err
		}
		if len(next.links) == 0 {
			return nil
		}
		return tx.CreateInBatches(next.rows(), 100).Error
	})
	s.linksUnstored = err != nil
	if err = database.NoteWrite(database.WriteConfiguration, err); err != nil {
		return fmt.Errorf("store the token user links (they are used, but a restart before the next change loads the previous ones): %w", err)
	}
	return nil
}

// rows is the links as stored.
func (u userLinks) rows() []database.TokenUserLink {
	rows := make([]database.TokenUserLink, 0, len(u.links))
	encoded := make(map[uint]string, len(u.entitlements)) // once per user, not per link
	for k, l := range u.links {
		e, ok := encoded[l.UserID]
		if !ok {
			e = encodeEntitlements(u.entitlements[l.UserID])
			encoded[l.UserID] = e
		}
		rows = append(rows, database.TokenUserLink{IssuerID: k.issuerID, Subject: k.subject, IssuerKey: l.IssuerKey, UserID: uint32(l.UserID), DefaultProjectID: uint32(l.DefaultProjectID),
			HasMemberApp: l.HasMemberApp, Disabled: l.Disabled, Entitlements: e, EntitlementsSet: !u.legacy, Groups: encodeUserGroups(l.Groups, u.answered[l.UserID])})
	}
	return rows
}

// errUserLinksChanged: links of the user were applied after the control plane
// was asked, or of a user who holds one of its subjects now, so its answer may
// be older than what is held, and is not used.
var errUserLinksChanged = errors.New("the user's links changed while the control plane was asked")

// replacedLinksHash is the hash held when the links are not one list of the
// control plane: ReplaceUser has changed them, or a list has left a user's.
// No control plane sends it, so if no push follows, the next heartbeat asks
// for the whole list.
const replacedLinksHash = "replaced"

// UserLinksSeq is what ReplaceUser needs of the time before the control plane
// was asked.
func (s *TokenBindingStore) UserLinksSeq() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.usersSeq
}

// ReplaceUser holds links, every link of one user as the control plane read
// them for an answer (SyncTokenUser), in place of those held for that user and
// for the same subjects. asked is UserLinksSeq from before the question: when
// a list, or an answer about the user or about one who holds or gave up one of
// the subjects, was applied since, the links are dropped with
// errUserLinksChanged. They could bring back what that change
// took away, such as the link of a disabled user (znqr.363). readAt is when
// the control plane had read the links, for the lists that come later
// (ApplyUserLinksFrom); it takes the place of an earlier answer's, also when
// the control plane's clock was set back between the two. As in
// ApplyUserLinksFrom, a failed store is returned and the links are used.
func (s *TokenBindingStore) ReplaceUser(asked uint64, links []*pb.TokenUserLink, readAt time.Time) error {
	if len(links) == 0 || readAt.IsZero() {
		return errors.New("the control plane's answer has no links or no time")
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	next := newUserLinks(links, false)
	s.mu.Lock()
	changed := s.usersListSeq > asked
	for id := range next.byUser {
		changed = changed || s.userSeq[id] > asked
	}
	for k := range next.links { // who holds the subject may have got it since
		if held, ok := s.users.links[k]; ok {
			changed = changed || s.userSeq[held.UserID] > asked
		}
	}
	if changed {
		s.mu.Unlock()
		return errUserLinksChanged
	}
	s.usersSeq++
	if s.userSeq == nil {
		s.userSeq = map[uint]uint64{}
	}
	if s.users.answered == nil {
		s.users.answered = map[uint]time.Time{}
	}
	next.answered = map[uint]time.Time{}
	for id := range next.byUser {
		s.userSeq[id] = s.usersSeq
		s.users.answered[id], next.answered[id] = readAt, readAt
	}
	s.users.hash, s.users.groupsHash = replacedLinksHash, replacedLinksHash
	if s.users.links == nil {
		s.users.links, s.users.byUser, s.users.entitlements = map[userLinkKey]UserLink{}, map[uint][]userLinkKey{}, map[uint]*delegation.Entitlements{}
	}
	for id := range next.byUser {
		s.users.drop(id)
	}
	for k := range next.links {
		if old, ok := s.users.links[k]; ok { // another user's until now
			s.users.dropLink(k)
			s.userSeq[old.UserID] = s.usersSeq // an answer that still has it is late
		}
	}
	maps.Copy(s.users.links, next.links)
	maps.Copy(s.users.byUser, next.byUser)
	maps.Copy(s.users.entitlements, next.entitlements)
	s.mu.Unlock()
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id IN ?", slices.Collect(maps.Keys(next.byUser))).Delete(&database.TokenUserLink{}).Error; err != nil {
			return err
		}
		// A subject that was another user's keeps its row.
		return tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(next.rows(), 100).Error
	})
	if err = database.NoteWrite(database.WriteConfiguration, err); err != nil {
		s.linksUnstored = true // until a whole list is stored
		return fmt.Errorf("store a token user's links: %w", err)
	}
	return nil
}

// UserGroupsHash is the hash of the groups the links held carry ("" when no
// links were ever sent), compared with HeartbeatResponse.user_groups_hash.
func (s *TokenBindingStore) UserGroupsHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users.groupsHash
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
