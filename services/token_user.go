package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// User resolution of verified token subjects (identity contract R12): a
// subject of a token issuer is the Studio user linked to it
// (models.UserExternalIdentity), created on its first request when the
// issuer has just-in-time provisioning on. The issuer's groups claim, when
// set, decides the user's groups on every resolution, so a changed mapping
// applies on the next request; the newest token's groups count. Edges reach
// it through the hub; token authentication itself is Enterprise, so in
// Community Edition nothing calls it and its API routes answer 402.

// TokenUserRequest names a verified subject: the issuer and the subject id
// its adapter yields (sub, or oid for Entra). Email, Name and Groups are
// the values of the issuer's email, name and groups claims, as the token
// carried them. The email only names a new user; it never finds one.
type TokenUserRequest struct {
	IssuerID uint
	Subject  string
	Email    string
	Name     string
	Groups   []string
	// KeepGroups: the token says nothing about the user's groups
	// (tokenauth.TokenGroups.Keep); IssuedAt is its iat in Unix seconds, 0
	// when it has none.
	KeepGroups bool
	IssuedAt   int64
	// LinkedOnly resolves only a subject that has a user: no user is created
	// for another one, whatever the issuer's just-in-time provisioning says.
	LinkedOnly bool
	// Served: an edge has served the token already, with the groups of the
	// user's record. When the record has the token's groups, only how new they
	// are is noted: an administrator's change of the groups stays.
	Served bool
}

// TokenUserStatus is what ResolveTokenUser decided.
type TokenUserStatus int

const (
	// TokenUserResolved: the subject is User's (Created when just-in-time
	// provisioning made the user now).
	TokenUserResolved TokenUserStatus = iota
	// TokenUserNotProvisioned: no user is linked to the subject and none was
	// created (contract error subject_not_provisioned).
	TokenUserNotProvisioned
	// TokenUserRefused: the subject's user may not use Studio (disabled, a
	// service account), or the issuer is unknown or disabled.
	TokenUserRefused
	// TokenUserTokenRefused: the token would change the user's groups, but
	// does not say when it was issued (contract error invalid_token).
	TokenUserTokenRefused
)

// TokenUserResult is the outcome of ResolveTokenUser. Reason says why a
// subject was not resolved, for logs and audit; it is never sent to the
// caller.
type TokenUserResult struct {
	Status  TokenUserStatus
	User    *models.User
	Created bool
	Reason  string
}

// ErrExternalIdentityTaken: the issuer's subject is linked to another user
// (409).
var ErrExternalIdentityTaken = errors.New("the subject is already linked to another user")

// tokenUserLocks serializes the first resolution of a subject within this
// replica; across replicas the unique index on issuer and subject decides.
var tokenUserLocks sync.Map

// lockTokenUser takes the lock of a subject and returns what releases it, or
// ctx's error when ctx ends first.
func lockTokenUser(ctx context.Context, issuerID uint, subject string) (unlock func(), err error) {
	l, _ := tokenUserLocks.LoadOrStore(strconv.FormatUint(uint64(issuerID), 10)+"\x00"+subject, make(chan struct{}, 1))
	lock := l.(chan struct{})
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ResolveTokenUser returns the Studio user of a verified subject. A linked
// user is returned with its groups brought in line with the issuer's groups
// claim (when the issuer manages groups; syncTokenUserGroups). An unlinked
// subject is refused as not provisioned unless the issuer has just-in-time
// provisioning on; then
// a user is created from the email and name claims and linked, and an
// audit record is written. A new user needs an email that no user holds:
// an existing account is never taken over by email, an administrator links
// it instead.
func (s *Service) ResolveTokenUser(ctx context.Context, req TokenUserRequest) (*TokenUserResult, error) {
	req.Subject = strings.TrimSpace(req.Subject)
	if req.Subject == "" {
		return &TokenUserResult{Status: TokenUserNotProvisioned, Reason: "the token names no subject"}, nil
	}
	// Everything but provisioning ends with ctx: a caller holds a slot
	// meanwhile. A new user is created and linked whatever happens to ctx, as
	// one without its link would block the email for good.
	db := s.DB.WithContext(ctx)
	var issuer models.TokenIssuer
	if err := db.First(&issuer, req.IssuerID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return &TokenUserResult{Status: TokenUserRefused, Reason: "unknown issuer"}, nil
	} else if err != nil {
		return nil, err
	}
	if !issuer.Enabled {
		return &TokenUserResult{Status: TokenUserRefused, Reason: fmt.Sprintf("issuer %q is disabled", issuer.Slug)}, nil
	}

	unlock, err := lockTokenUser(ctx, issuer.ID, req.Subject)
	if err != nil {
		return nil, err
	}
	defer unlock()

	user, stale, err := s.linkedTokenUser(db, &issuer, req.Subject)
	if err != nil {
		return nil, err
	}
	if stale {
		// Linked under another value of the issuer (a $SECRET/ issuer URL
		// whose value changed): the subject id may name someone else.
		// Neither the linked user nor a new one: an administrator relinks.
		logger.Warnf("Token user resolution: a subject of token issuer %q is linked under another issuer value; refused until an administrator relinks it", issuer.Slug)
		return &TokenUserResult{Status: TokenUserNotProvisioned, Reason: fmt.Sprintf("the subject was linked under another value of issuer %q's URL, subject claim or adapter; an administrator relinks it", issuer.Slug)}, nil
	}
	created := false
	if user == nil {
		if req.LinkedOnly {
			return &TokenUserResult{Status: TokenUserNotProvisioned, Reason: fmt.Sprintf("no user is linked to the subject of issuer %q", issuer.Slug)}, nil
		}
		if !issuer.JITProvisioning {
			return &TokenUserResult{Status: TokenUserNotProvisioned, Reason: fmt.Sprintf("no user is linked to the subject of issuer %q and just-in-time provisioning is off", issuer.Slug)}, nil
		}
		var reason string
		if user, created, reason, err = s.provisionTokenUser(ctx, &issuer, req); err != nil || user == nil {
			if err == nil {
				return &TokenUserResult{Status: TokenUserNotProvisioned, Reason: reason}, nil
			}
			return nil, err
		}
	}
	switch {
	case user.Disabled:
		return &TokenUserResult{Status: TokenUserRefused, Reason: "the user is disabled"}, nil
	case user.IsServiceAccount():
		return &TokenUserResult{Status: TokenUserRefused, Reason: "the subject is linked to a service account"}, nil
	}
	refusal, err := s.syncTokenUserGroups(db, user, &issuer, req, created)
	if err != nil {
		return nil, err
	}
	if refusal != "" {
		return &TokenUserResult{Status: TokenUserTokenRefused, Reason: refusal}, nil
	}
	return &TokenUserResult{Status: TokenUserResolved, User: user, Created: created}, nil
}

// linkedTokenUser loads the user linked to an issuer's subject, with its
// groups; nil when there is none. stale reports a link made under another
// key of the issuer (models.UserExternalIdentity.MatchesLinkKey): it
// resolves to no user, and its user is not returned.
func (s *Service) linkedTokenUser(db *gorm.DB, issuer *models.TokenIssuer, subject string) (user *models.User, stale bool, err error) {
	link, err := models.FindExternalIdentity(db, issuer.ID, subject)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !link.MatchesLinkKey(issuer) {
		return nil, true, nil
	}
	var u models.User
	err = db.Preload("Groups").First(&u, link.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// The user is gone but its link was left (a delete outside
		// DeleteUser): drop it, so the subject is unlinked.
		if err := db.Delete(link).Error; err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &u, false, nil
}

// provisionTokenUser creates and links the user of an unlinked subject
// (just-in-time provisioning). It returns a nil user and the reason when
// the token cannot make one. created is false for the user of another replica
// that was first: its groups may already be a newer token's.
func (s *Service) provisionTokenUser(ctx context.Context, issuer *models.TokenIssuer, req TokenUserRequest) (user *models.User, created bool, reason string, err error) {
	key := issuer.LinkKey()
	if key == "" {
		return nil, false, fmt.Sprintf("the URL of issuer %q does not resolve", issuer.Slug), nil
	}
	email := strings.TrimSpace(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		return nil, false, fmt.Sprintf("just-in-time provisioning needs an email in the %q claim", issuer.EmailClaim), nil
	}
	unique, err := models.IsEmailUnique(s.DB, email, 0)
	if err != nil {
		return nil, false, "", err
	}
	if !unique {
		// Another replica may have provisioned the subject since the caller
		// looked for its link: its user.
		existing, stale, err := s.linkedTokenUser(s.DB, issuer, req.Subject)
		if err != nil {
			return nil, false, "", err
		}
		if existing != nil && !stale {
			return existing, false, "", nil
		}
		return nil, false, "a user with the token's email exists; an administrator links the subject to that user", nil
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = email
	}
	// The user signs in through tokens (or SSO); the password only
	// satisfies the account model and is never disclosed.
	password, err := randomPassword()
	if err != nil {
		return nil, false, "", err
	}
	// The user and its link are stored together: a user without the link
	// would hold the email, and the subject could never be provisioned.
	var stored uint
	user, err = s.createUser(UserDTO{
		Email:         email,
		Name:          name,
		Password:      password,
		ShowChat:      true,
		ShowPortal:    s.EntitlementsService().CanGrant(s.DB, entitlements.Seat{Email: email, Portal: true}),
		EmailVerified: true,
	}, models.AuthSourceToken, func(tx *gorm.DB, user *models.User) error {
		stored = user.ID
		return tx.Create(&models.UserExternalIdentity{UserID: user.ID, IssuerID: issuer.ID, Subject: req.Subject,
			Source: models.ExternalIdentityLinkedByJIT, IssuerKey: key}).Error
	})
	if err != nil {
		// Another replica provisioned the subject first: its user. (This
		// one's, when a later step failed: the next token finds it.)
		if existing, stale, lerr := s.linkedTokenUser(s.DB, issuer, req.Subject); lerr == nil && existing != nil && !stale && existing.ID != stored {
			return existing, false, "", nil
		}
		var he helpers.ErrorResponse
		if errors.As(err, &he) && he.StatusCode < 500 {
			// Refused by the account rules (the allowed sign-up domains, a
			// plugin): not provisioned, with the reason.
			return nil, false, "the user could not be created: " + he.Message, nil
		}
		return nil, false, "", fmt.Errorf("provision token user: %w", err)
	}
	s.emitTokenUserLinksChanged(user.ID)
	if err := s.DB.Preload("Groups").First(user, user.ID).Error; err != nil {
		return nil, false, "", err
	}
	logger.Infof("Provisioned user %d for a subject of token issuer %q", user.ID, issuer.Slug)
	s.auditTokenUserCreated(ctx, issuer, user)
	return user, true, "", nil
}

// auditTokenUserCreated records a just-in-time provisioned user in the
// audit trail (a no-op in Community Edition). The subject is not recorded,
// only the user and the issuer.
func (s *Service) auditTokenUserCreated(ctx context.Context, issuer *models.TokenIssuer, user *models.User) {
	a := s.Audit()
	if a == nil {
		return
	}
	id := strconv.FormatUint(uint64(user.ID), 10)
	rec := &models.AuditRecord{
		RequestID:    fmt.Sprintf("token-user-%d-%d", user.ID, time.Now().UnixNano()),
		Timestamp:    time.Now().UTC(),
		UserEmail:    "system",
		UserName:     "Token authentication",
		UserAgent:    "tyk-ai-studio-token-auth",
		Action:       "User provisioned from a token",
		Method:       "SYSTEM",
		URL:          "token-auth://issuers/" + issuer.Slug + "/users/" + id,
		Route:        "token-auth/jit-provisioning",
		Status:       201,
		ResourceType: "user",
		ResourceID:   id,
		ResourceName: user.Email,
	}
	if b, err := json.Marshal(map[string]any{"issuer_id": issuer.ID, "issuer": issuer.Slug, "user_id": user.ID}); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Token user provisioning: audit record for user %d dropped: %v", user.ID, err)
	}
}

// AuditIssuerUserLinksDropped records in the audit trail (a no-op in
// Community Edition) that an edit of the issuer's URL, subject claim or
// adapter dropped the user links of its subjects
// (models.TokenIssuer.AfterUpdate); n is how many went. Nothing is
// recorded when none did.
func (s *Service) AuditIssuerUserLinksDropped(ctx context.Context, issuer *models.TokenIssuer, n int64, by uint) {
	a := s.Audit()
	if a == nil || n <= 0 {
		return
	}
	id := strconv.FormatUint(uint64(issuer.ID), 10)
	rec := &models.AuditRecord{
		RequestID:    fmt.Sprintf("token-issuer-links-%d-%d", issuer.ID, time.Now().UnixNano()),
		Timestamp:    time.Now().UTC(),
		UserID:       by,
		UserEmail:    "system",
		UserName:     "Token authentication",
		UserAgent:    "tyk-ai-studio-token-auth",
		Action:       "User links dropped after an issuer change",
		Method:       "SYSTEM",
		URL:          "token-auth://issuers/" + issuer.Slug + "/user-links",
		Route:        "token-auth/issuer-user-links",
		Status:       200,
		ResourceType: "token_issuer",
		ResourceID:   id,
		ResourceName: issuer.Name,
	}
	if b, err := json.Marshal(map[string]any{"issuer_id": issuer.ID, "issuer": issuer.Slug, "links_dropped": n, "changed_by": by}); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Token issuer %d: audit record of %d dropped user link(s) lost: %v", issuer.ID, n, err)
	}
}

// syncTokenUserGroups brings the user's groups in line with the token's
// groups claim when the issuer manages groups (models.TokenIssuer.TokenUserGroups,
// plus the Default group), as SSO login does. Groups that no longer exist
// are skipped, and so are teams the user would join over the licensed admin
// seats.
//
// Tokens of one user carry different groups: one issued before the
// identity provider changed them is still valid after. The newest token's
// groups count (models.UserTokenGroups); an older one changes nothing. So a
// token that would change the groups must say when it was issued: without
// an iat, or with one in the future, it is refused, with the reason
// returned. A user the token just created has no groups to protect.
func (s *Service) syncTokenUserGroups(db *gorm.DB, user *models.User, issuer *models.TokenIssuer, req TokenUserRequest, created bool) (refusal string, err error) {
	if !issuer.ManagesGroups() || (req.KeepGroups && !created) {
		return "", nil
	}
	for range 3 {
		refusal, err = s.applyTokenUserGroups(db, user, issuer, req, created)
		if !errors.Is(err, errTokenGroupsMoved) {
			return refusal, err
		}
		if err := db.Preload("Groups").First(user, user.ID).Error; err != nil {
			return "", err
		}
	}
	return "", err
}

// errTokenGroupsMoved: another token was applied to the user since the record
// was read, so what was decided by it does not count.
var errTokenGroupsMoved = errors.New("the user's token groups changed meanwhile")

// applyTokenUserGroups is one try of syncTokenUserGroups.
func (s *Service) applyTokenUserGroups(db *gorm.DB, user *models.User, issuer *models.TokenIssuer, req TokenUserRequest, created bool) (refusal string, err error) {
	mapped := issuer.TokenUserGroups(req.Groups)
	rec, err := models.FindUserTokenGroups(db, user.ID)
	if err != nil {
		return "", err
	}
	same := rec.Same(issuer.ID, mapped)
	var want []uint
	inLine := same && req.Served
	if !inLine {
		if want, err = s.tokenUserGroupIDs(db, user, mapped); err != nil {
			return "", err
		}
		inLine = models.SameIDs(user.ExtractGroupIDs(), want)
	}
	at := min(req.IssuedAt, time.Now().Unix())
	if inLine && same {
		// Nothing changes but how new a token with these groups is. Edges
		// are not told: they learn it when they next ask.
		if at <= rec.IssuedAt {
			return "", nil
		}
		if advanced, err := models.AdvanceUserTokenGroups(db, rec, at); err != nil {
			return "", err
		} else if !advanced {
			return "", errTokenGroupsMoved
		}
		return "", nil
	}
	next := models.UserTokenGroups{UserID: user.ID, IssuerID: issuer.ID, Groups: mapped, IssuedAt: req.IssuedAt}
	switch settings, err := models.GetTokenAuthSettings(db); {
	case err != nil:
		return "", err
	case same:
		next.IssuedAt = max(rec.IssuedAt, at)
	case created && req.KeepGroups:
		// The token says nothing about the groups: the next that does
		// decides them, whenever it was issued.
		next.IssuedAt = 0
	case req.IssuedAt == 0 || req.IssuedAt > time.Now().Unix()+int64(settings.TokenLeewaySeconds):
		if !created && !inLine {
			if req.IssuedAt == 0 {
				return "the token's groups differ from the user's and it has no iat claim", nil
			}
			return "the token's groups differ from the user's and its iat is in the future", nil
		}
		if rec != nil {
			return "", nil // the groups are the token's already
		}
		next.IssuedAt = at
	case rec != nil && req.IssuedAt < rec.IssuedAt:
		return "", nil
	}

	recorded, changed := false, false
	if err := s.inUserChangeOn(db, func(tx *gorm.DB) error {
		// First: it locks the user's record until the transaction ends, so
		// of two tokens the newer one's groups are written last.
		var err error
		if recorded, err = models.RecordUserTokenGroups(tx, next); err != nil || !recorded {
			return err
		}
		var current []uint
		if err := tx.Table("user_groups").Where("user_id = ?", user.ID).Pluck("group_id", &current).Error; err != nil {
			return err
		}
		if models.SameIDs(current, want) {
			return nil
		}
		changed = true
		ids := make([]string, len(want))
		for i, id := range want {
			ids[i] = strconv.FormatUint(uint64(id), 10)
		}
		return user.SetGroupMemberships(tx, ids...)
	}); err != nil {
		return "", fmt.Errorf("update token user groups: %w", err)
	}
	if recorded && (changed || !same) {
		// Edges compare a token's groups with the record.
		s.emitTokenUserLinksChanged(user.ID)
	}
	return "", db.Preload("Groups").First(user, user.ID).Error
}

// tokenUserGroupIDs is the groups a user gets for mapped (what a token's
// groups claim maps to): those that exist and the licensed seats allow, and
// the Default group.
func (s *Service) tokenUserGroupIDs(db *gorm.DB, user *models.User, mapped []uint) ([]uint, error) {
	want := mapped
	if len(want) > 0 {
		var existing []uint
		if err := db.Model(&models.Group{}).Where("id IN ?", want).Pluck("id", &existing).Error; err != nil {
			return nil, err
		}
		want = existing
	}
	want, err := s.applyDefaultGroup(db, want)
	if err != nil {
		return nil, err
	}
	return s.grantableHostGroups(db, user.ID, user.Email, user.ExtractGroupIDs(), want), nil
}

// ListUserExternalIdentities lists the token subjects linked to a user.
func (s *Service) ListUserExternalIdentities(userID uint) ([]models.UserExternalIdentity, error) {
	return models.ListUserExternalIdentities(s.DB, userID)
}

// LinkUserExternalIdentity links an issuer's subject to a user, so a
// verified token of that subject acts as the user. The user must exist and
// be a person (not a service account), the issuer must exist, and the
// subject must not be linked already (ErrExternalIdentityTaken, also when
// it is this user's).
func (s *Service) LinkUserExternalIdentity(userID, issuerID uint, subject string) (*models.UserExternalIdentity, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return nil, helpers.NewBadRequestError("subject is required")
	}
	if len(subject) > 255 {
		return nil, helpers.NewBadRequestError("subject is longer than 255 characters")
	}
	var user models.User
	if err := s.DB.First(&user, userID).Error; err != nil {
		return nil, err
	}
	if user.IsServiceAccount() {
		return nil, helpers.NewBadRequestError("a service account cannot be linked to a token subject")
	}
	var issuer models.TokenIssuer
	if err := s.DB.First(&issuer, issuerID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, helpers.NewBadRequestError("issuer not found")
	} else if err != nil {
		return nil, err
	}
	key := issuer.LinkKey()
	if key == "" {
		return nil, helpers.NewBadRequestError("the issuer URL does not resolve")
	}
	unlock, err := lockTokenUser(context.Background(), issuerID, subject)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if _, err := models.FindExternalIdentity(s.DB, issuerID, subject); err == nil {
		return nil, ErrExternalIdentityTaken
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	link := &models.UserExternalIdentity{UserID: userID, IssuerID: issuerID, Subject: subject, Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: key}
	if err := s.DB.Create(link).Error; err != nil {
		// Linked by another replica since the check.
		if _, ferr := models.FindExternalIdentity(s.DB, issuerID, subject); ferr == nil {
			return nil, ErrExternalIdentityTaken
		}
		return nil, err
	}
	s.emitTokenUserLinksChanged(userID)
	return link, nil
}

// UnlinkUserExternalIdentity removes one of a user's links
// (gorm.ErrRecordNotFound when the user has no such link).
func (s *Service) UnlinkUserExternalIdentity(userID, linkID uint) error {
	res := s.DB.Where("id = ? AND user_id = ?", linkID, userID).Delete(&models.UserExternalIdentity{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	s.emitTokenUserLinksChanged(userID)
	return nil
}

// emitTokenUserLinksChanged tells every replica that a subject was linked
// to userID or unlinked, so edges get their namespace's links again
// (TAS-84 znqr.27).
func (s *Service) emitTokenUserLinksChanged(userID uint) {
	if s.SystemEvents != nil {
		s.SystemEvents.EmitTokenUserLinksChanged(userID, 0)
	}
}
