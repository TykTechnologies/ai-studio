package services

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// RefreshTokenPrefix starts every refresh token the MCP OAuth token
// endpoint issues.
const RefreshTokenPrefix = "mcprt_"

// ErrRefreshTokenInvalid is returned for a refresh token that is unknown,
// expired or issued to another client. invalid_grant; nothing is revoked.
var ErrRefreshTokenInvalid = errors.New("refresh token unknown, expired or issued to another client")

// ErrRefreshProjectMembershipEnded is returned for a refresh token bound to a
// project (a sign-in token, znqr.32) whose user is no longer an active
// member of it, or whose project is archived or deleted. Its token family
// is revoked: the binding must not outlive the membership.
var ErrRefreshProjectMembershipEnded = errors.New("the user is no longer a member of the token's project; its token family is revoked")

// ErrRefreshTokenReused is returned for a refresh token that was already
// exchanged or revoked. Its family has been revoked. invalid_grant.
var ErrRefreshTokenReused = errors.New("refresh token already used; its token family is revoked")

// ErrRefreshTokenRevoked is the ErrRefreshTokenReused of a token whose family
// had been revoked before (an earlier reuse, a sign-out, a disabled App), so
// nothing was left to revoke. Of several requests with one used token, one
// gets ErrRefreshTokenReused alone.
var ErrRefreshTokenRevoked = fmt.Errorf("%w (before this request)", ErrRefreshTokenReused)

// ErrRefreshTokenRefused is returned for a refresh token of Claude Code's
// sign-in client that was already exchanged. Its family stays, marked: see
// markedSignIns. invalid_grant. ErrRefreshTokenRefusedAgain is the
// ErrRefreshTokenRefused of a token that was refused before; of several
// requests with one used token, one gets ErrRefreshTokenRefused alone.
var (
	ErrRefreshTokenRefused      = errors.New("refresh token already used; its sign-in stays")
	ErrRefreshTokenRefusedAgain = fmt.Errorf("%w (refused before)", ErrRefreshTokenRefused)
)

// reuseWindow is how long after a refused refresh token a new sign-in of the
// same user with the same client revokes the sign-in the token belongs to.
// It covers a session that was left open over a weekend and was refused in the
// background.
const reuseWindow = 72 * time.Hour

// replacementTTL is how long the replacement for a sign-in revoked in this way
// stays open: longer than most users stay away from one of their machines.
const replacementTTL = 14 * 24 * time.Hour

// ErrSignInEnded is returned for a refresh token of a sign-in client whose
// sign-in is older than the maximum lifetime (WithSignInLifetime). The user
// signs in again; nothing is revoked. invalid_grant.
var ErrSignInEnded = errors.New("the sign-in has reached its maximum lifetime")

// OAuthTokenService issues the tokens of the MCP OAuth token endpoint
// (C-H1): a short-lived access token and a refresh token, in a family that
// starts at an authorization code. Each refresh rotates the refresh token.
// Presenting a used refresh token or a used code again revokes the whole
// family: its refresh tokens are marked revoked and its access tokens are
// deleted.
//
// Claude Code's sign-in client is the exception for refresh tokens. Claude
// Code's sessions share one sign-in but each holds its tokens in memory, so a
// session that was idle presents a used one, is refused and then takes the
// current one from the credential file. So the family stays and is marked.
// Only a user whose client has no current token left signs in again, which
// revokes it. So does a sign-in on another machine, and the user then has to
// sign in on the first one again. That sign-in replaces the revoked one and
// revokes nothing, else the machines would sign each other out in turn.
type OAuthTokenService struct {
	db         *gorm.DB
	accessTTL  time.Duration
	refreshTTL time.Duration
	// signInLifetime bounds how long a sign-in client's family can be
	// renewed (WithSignInLifetime); 0: no bound.
	signInLifetime time.Duration
	events         eventbridge.Bus
}

// NewOAuthTokenService returns an OAuthTokenService minting access tokens
// valid for accessTTL and refresh tokens valid for refreshTTL.
func NewOAuthTokenService(db *gorm.DB, accessTTL, refreshTTL time.Duration) *OAuthTokenService {
	return &OAuthTokenService{db: db, accessTTL: accessTTL, refreshTTL: refreshTTL}
}

// WithEvents has RevokeFamily raise oauth.tokens.revoked on bus, so edges
// delete the revoked access tokens they hold (eventbridge.OAuthTokensRevoked).
func (s *OAuthTokenService) WithEvents(bus eventbridge.Bus) *OAuthTokenService {
	s.events = bus
	return s
}

// WithSignInLifetime bounds the token families of sign-in clients to max,
// counted from the family's first refresh token: no refresh token of a
// family is valid longer, and a refresh after it gives ErrSignInEnded.
func (s *OAuthTokenService) WithSignInLifetime(max time.Duration) *OAuthTokenService {
	s.signInLifetime = max
	return s
}

// IssuedTokens is what the token endpoint returns to the client. The values
// are never stored; only their hashes are.
type IssuedTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration
	Scope        string
	// User names the user of a sign-in, always in the same way (signInUser). Other
	// clients don't get it.
	User string
	// EndedSignIns are the earlier sign-ins that this one revoked.
	EndedSignIns []EndedSignIn
	// KeptSignIns are the ones it would have revoked, had it not replaced one.
	KeptSignIns []KeptSignIn

	// policyClient is set for an agent that gets its settings from Studio.
	policyClient *models.PolicyClient
}

// signInUser names a user for tyk-ai, which keeps what two users of one machine did
// apart. It is made only from the internal number of the user, never from a name or
// an e-mail address: without a key, or with a short one (secrets.LookupHash), the
// number could be guessed from it.
func signInUser(id uint) string {
	return secrets.LookupHash("sign-in user " + strconv.FormatUint(uint64(id), 10))
}

// EndedSignIn is a sign-in that a new one of the same user and client
// revoked, because a used refresh token of it had been refused shortly before.
type EndedSignIn struct {
	// Token is the refresh token refused last; its ReuseRefusedAt is set, and
	// ReplacementUntil when the sign-in can be replaced.
	Token models.RefreshToken
	// By is the token family of the new sign-in.
	By string

	accessTokens []models.AccessToken // the deleted ones
}

// KeptSignIn is a sign-in that a new one of the same user and client left
// alone, although a used refresh token of it had been refused shortly before:
// the new one replaces a revoked one.
type KeptSignIn struct {
	// Token is the refresh token refused last; its ReuseRefusedAt is set.
	Token models.RefreshToken
	// By is the token family of the new sign-in, Replaces of the revoked one.
	By, Replaces string
}

// tokenGrant is what a family's tokens are bound to.
type tokenGrant struct {
	familyID string
	clientID string
	userID   uint
	appID    *uint
	scope    string
	// projectID is the project a sign-in client's tokens are bound to
	// (znqr.32); issue reads the agent type and policy itself.
	projectID *uint
	// started is when the family's first tokens were issued; zero: now.
	started time.Time
}

// RedeemAuthCode redeems code (looked up and checked by the caller as
// authCode) and issues the first tokens of a new family. The code is
// marked used, with the family, in the same transaction that stores the
// tokens. A code that is already used, expired or unknown gives
// ErrAuthCodeNotRedeemable; the caller then calls RevokeReusedAuthCode.
func (s *OAuthTokenService) RedeemAuthCode(codeValue string, authCode *models.AuthCode) (*IssuedTokens, error) {
	grant := tokenGrant{
		familyID: uuid.NewString(),
		clientID: authCode.ClientID,
		userID:   authCode.UserID,
		appID:    authCode.AppID,
		scope:    authCode.Scope,

		projectID: authCode.ProjectID,
	}
	var issued *IssuedTokens
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := markAuthCodeUsed(tx, codeValue, grant.familyID); err != nil {
			return err
		}
		var err error
		issued, err = s.signIn(tx, grant)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.signedIn(issued)
	return issued, nil
}

// signIn issues the first tokens of grant's new family on tx. It uses up a
// replacement of its user and client, or else revokes their marked families.
// The caller calls signedIn once tx has committed.
func (s *OAuthTokenService) signIn(tx *gorm.DB, grant tokenGrant) (*IssuedTokens, error) {
	now, err := databaseNow(tx)
	if err != nil {
		return nil, err
	}
	replaces, err := takeReplacement(tx, grant, now)
	if err != nil {
		return nil, fmt.Errorf("looking for a sign-in to replace: %w", err)
	}
	marked, err := markedSignIns(tx, grant, now)
	if err != nil {
		return nil, fmt.Errorf("reading the sign-ins with a refused refresh token: %w", err)
	}
	var ended []EndedSignIn
	var kept []KeptSignIn
	if replaces != "" {
		for _, rt := range marked {
			kept = append(kept, KeptSignIn{Token: rt, By: grant.familyID, Replaces: replaces})
		}
	} else if ended, err = endSignIns(tx, marked, grant.familyID, now); err != nil {
		return nil, fmt.Errorf("revoking the sign-ins with a refused refresh token: %w", err)
	}
	issued, err := s.issue(tx, grant)
	if err != nil {
		return nil, err
	}
	issued.EndedSignIns, issued.KeptSignIns = ended, kept
	return issued, nil
}

// signedIn does what follows a committed signIn.
func (s *OAuthTokenService) signedIn(issued *IssuedTokens) {
	for _, e := range issued.EndedSignIns {
		s.afterRevoke(e.accessTokens, "family_id = ?", e.Token.FamilyID)
	}
	recordPolicyToken(s.db, issued.policyClient)
}

// takeReplacement uses up, on tx, one open replacement of grant's user and
// client, and returns the revoked family it stands for, "" when there is none.
// The conditional update has each replacement serve one sign-in.
func takeReplacement(tx *gorm.DB, grant tokenGrant, now time.Time) (string, error) {
	var open []models.RefreshToken
	if err := tx.Select("id", "family_id").
		Where("user_id = ? AND client_id = ? AND replacement_until > ?", grant.userID, grant.clientID, now).
		Order("replacement_until, id").Find(&open).Error; err != nil {
		return "", err
	}
	for _, rt := range open {
		res := tx.Model(&models.RefreshToken{}).
			Where("id = ? AND replacement_until IS NOT NULL", rt.ID).Update("replacement_until", nil)
		if res.Error != nil {
			return "", res.Error
		}
		if res.RowsAffected > 0 {
			return rt.FamilyID, nil
		}
	}
	return "", nil
}

// markedSignIns returns, for every family of grant's user and client of which
// a used refresh token was refused within reuseWindow, the token refused last.
// A session that is refused goes on with the current token when its client has
// it. If the user has to sign in again, it did not: somebody else may hold it.
func markedSignIns(tx *gorm.DB, grant tokenGrant, now time.Time) ([]models.RefreshToken, error) {
	var refused []models.RefreshToken
	if err := tx.Where("user_id = ? AND client_id = ? AND reuse_refused_at >= ? AND revoked_at IS NULL",
		grant.userID, grant.clientID, now.Add(-reuseWindow)).
		Order("family_id, reuse_refused_at DESC").Find(&refused).Error; err != nil {
		return nil, err
	}
	return slices.CompactFunc(refused, func(a, b models.RefreshToken) bool { return a.FamilyID == b.FamilyID }), nil
}

// endSignIns revokes, on tx, the families of marked for the new sign-in by,
// and opens a replacement for each that could still be renewed. The user
// loses nothing with one that had run out.
func endSignIns(tx *gorm.DB, marked []models.RefreshToken, by string, now time.Time) ([]EndedSignIn, error) {
	if len(marked) == 0 {
		return nil, nil
	}
	families := make([]string, len(marked))
	for i, rt := range marked {
		families[i] = rt.FamilyID
	}
	// All at once, in the order in which RevokeUser and RevokeApps lock them.
	if err := lockUnrevoked(tx, "family_id IN ?", families); err != nil {
		return nil, err
	}
	renewable, err := renewableFamilies(tx, families, now)
	if err != nil {
		return nil, err
	}
	var ended []EndedSignIn
	for _, rt := range marked {
		accessTokens, n, err := revokeIn(tx, "family_id = ?", rt.FamilyID)
		if err != nil {
			return nil, err
		}
		if n == 0 { // another request revoked it meanwhile
			continue
		}
		if renewable[rt.FamilyID] {
			until := now.Add(replacementTTL)
			if err := tx.Model(&models.RefreshToken{}).Where("id = ?", rt.ID).Update("replacement_until", until).Error; err != nil {
				return nil, err
			}
			rt.ReplacementUntil = &until
		}
		ended = append(ended, EndedSignIn{Token: rt, By: by, accessTokens: accessTokens})
	}
	return ended, nil
}

// renewableFamilies returns those of families that have a refresh token left
// that is neither used, revoked nor expired. The caller holds their locks.
func renewableFamilies(tx *gorm.DB, families []string, now time.Time) (map[string]bool, error) {
	var unused []models.RefreshToken
	if err := tx.Select("family_id", "expires_at").
		Where("family_id IN ? AND used_at IS NULL AND revoked_at IS NULL", families).Find(&unused).Error; err != nil {
		return nil, err
	}
	renewable := make(map[string]bool, len(families))
	for _, rt := range unused {
		// Not in SQL: expires_at is in local time, and SQLite compares text.
		if now.Before(rt.ExpiresAt) {
			renewable[rt.FamilyID] = true
		}
	}
	return renewable, nil
}

// databaseNow is the database's clock on Postgres, so that replicas compare
// times by one clock; SQLite serves one process. In UTC.
func databaseNow(db *gorm.DB) (time.Time, error) {
	now := time.Now()
	if db.Dialector.Name() == "postgres" {
		if err := db.Raw("SELECT clock_timestamp()").Scan(&now).Error; err != nil {
			return time.Time{}, err
		}
	}
	return now.UTC(), nil
}

// RevokeReusedAuthCode revokes the family of an authorization code that
// was presented again after it was redeemed (RFC 6749 section 4.1.2). A
// code that is unknown, unused or carries no family revokes nothing.
// It returns a refresh token of the code's family, for the log and the audit
// trail, nil when there is none; revoked is false when the family had been
// revoked before. Of several requests with one code, one gets revoked true.
func (s *OAuthTokenService) RevokeReusedAuthCode(codeValue string) (rt *models.RefreshToken, revoked bool, err error) {
	var authCode models.AuthCode
	err = s.db.Where("code = ?", models.HashOAuthSecret(codeValue)).First(&authCode).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !authCode.Used || authCode.FamilyID == "" {
		return nil, false, nil
	}
	_, n, err := s.revoke("family_id = ?", authCode.FamilyID)
	if err != nil {
		return nil, false, err
	}
	var first models.RefreshToken
	err = s.db.Where("family_id = ?", authCode.FamilyID).Order("id").Take(&first).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &first, n > 0, nil
}

// FindRefreshToken returns the refresh token with value refreshValue,
// whatever its state, or ErrRefreshTokenInvalid when there is none.
func (s *OAuthTokenService) FindRefreshToken(refreshValue string) (*models.RefreshToken, error) {
	var rt models.RefreshToken
	err := s.db.Where("token_hash = ?", models.HashOAuthSecret(refreshValue)).First(&rt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrRefreshTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	return &rt, nil
}

// Refresh exchanges refreshValue, a token of rt (from FindRefreshToken,
// already checked by the caller against the client, user and App), for a
// new access token and refresh token in the same family.
//
// The exchange is one conditional UPDATE, so of concurrent exchanges of one
// token exactly one succeeds. A token that was already used or revoked
// revokes its family and gives ErrRefreshTokenReused, or, for Claude Code's
// sign-in client, is refused and marks it (ErrRefreshTokenRefused); an expired
// one gives
// ErrRefreshTokenInvalid and revokes nothing, and so does one whose sign-in
// has reached its maximum lifetime (ErrSignInEnded).
func (s *OAuthTokenService) Refresh(refreshValue string, rt *models.RefreshToken) (*IssuedTokens, error) {
	if rt.UsedAt != nil || rt.RevokedAt != nil {
		return nil, s.used(rt)
	}
	now := time.Now()
	var started time.Time
	if s.signInLifetime > 0 && rt.AgentType != "" {
		var err error
		if started, err = s.familyStart(rt.FamilyID); err != nil {
			return nil, err
		}
		if !now.Before(started.Add(s.signInLifetime)) {
			return nil, ErrSignInEnded
		}
	}
	if !now.Before(rt.ExpiresAt) {
		return nil, ErrRefreshTokenInvalid
	}
	if err := s.checkProject(rt); err != nil {
		return nil, err
	}
	var issued *IssuedTokens
	errLostRace := errors.New("refresh token exchanged concurrently")
	err := s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.RefreshToken{}).
			Where("token_hash = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?", models.HashOAuthSecret(refreshValue), now).
			Update("used_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errLostRace
		}
		var err error
		issued, err = s.issue(tx, tokenGrant{
			familyID: rt.FamilyID,
			clientID: rt.ClientID,
			userID:   rt.UserID,
			appID:    rt.AppID,
			scope:    rt.Scope,

			projectID: rt.ProjectID,
			started:   started,
		})
		return err
	})
	if errors.Is(err, errLostRace) {
		// Another request exchanged (or revoked) it between the read and
		// the UPDATE: the token has been presented twice.
		return nil, s.used(rt)
	}
	if err != nil {
		return nil, err
	}
	recordPolicyToken(s.db, issued.policyClient)
	return issued, nil
}

// familyStart is when familyID's first refresh token was issued. A family
// keeps the rows of its used tokens.
func (s *OAuthTokenService) familyStart(familyID string) (time.Time, error) {
	var first models.RefreshToken
	if err := s.db.Select("created_at").Where("family_id = ?", familyID).Order("id").Take(&first).Error; err != nil {
		return time.Time{}, fmt.Errorf("reading when the sign-in began: %w", err)
	}
	return first.CreatedAt, nil
}

// checkProject revokes the family of rt, and gives
// ErrRefreshProjectMembershipEnded, when rt is bound to a project its user is
// no longer an active member of.
func (s *OAuthTokenService) checkProject(rt *models.RefreshToken) error {
	if rt.ProjectID == nil {
		return nil
	}
	member, err := models.IsSignInProjectMember(s.db, rt.UserID, *rt.ProjectID)
	if err != nil || member {
		return err
	}
	if _, err := s.RevokeFamily(rt.FamilyID); err != nil {
		return fmt.Errorf("revoking the token family of a refresh token whose project membership ended: %w", err)
	}
	return ErrRefreshProjectMembershipEnded
}

// used answers a refresh token that cannot be exchanged any more: a used one of
// Claude Code's sign-in client marks its family, any other revokes it. The
// database decides which it is, not rt, which may have been read before.
func (s *OAuthTokenService) used(rt *models.RefreshToken) error {
	if rt.AgentType != models.AgentTypeClaudeCode {
		return s.reused(rt.FamilyID)
	}
	if rt.RevokedAt != nil {
		return ErrRefreshTokenRevoked
	}
	if err := s.checkProject(rt); err != nil {
		return err
	}
	now, err := databaseNow(s.db)
	if err != nil {
		return fmt.Errorf("marking the sign-in of a used refresh token: %w", err)
	}
	refuse := func(where string) (bool, error) {
		res := s.db.Model(&models.RefreshToken{}).
			Where("id = ? AND used_at IS NOT NULL AND revoked_at IS NULL", rt.ID).Where(where).
			Update("reuse_refused_at", now)
		if res.Error != nil {
			return false, fmt.Errorf("marking the sign-in of a used refresh token: %w", res.Error)
		}
		return res.RowsAffected > 0, nil
	}
	if first, err := refuse("reuse_refused_at IS NULL"); err != nil {
		return err
	} else if first {
		return ErrRefreshTokenRefused
	}
	// The latest refusal counts: the client may be refused in the background
	// long before the user is back and signs in.
	if again, err := refuse("reuse_refused_at IS NOT NULL"); err != nil {
		return err
	} else if again {
		return ErrRefreshTokenRefusedAgain
	}
	return ErrRefreshTokenRevoked
}

// reused revokes familyID after a reused refresh token and returns
// ErrRefreshTokenReused, ErrRefreshTokenRevoked when it was revoked before, or
// the revocation's error. No family is nothing to revoke, as in RevokeFamily.
func (s *OAuthTokenService) reused(familyID string) error {
	if familyID == "" {
		return ErrRefreshTokenRevoked
	}
	_, n, err := s.revoke("family_id = ?", familyID)
	if err != nil {
		return fmt.Errorf("revoking the token family of a reused refresh token: %w", err)
	}
	if n == 0 {
		return ErrRefreshTokenRevoked
	}
	return ErrRefreshTokenReused
}

// RevokeToken revokes tokenValue, an access or refresh token issued to
// clientID, with every token of its family (RFC 7009: revoking a refresh
// token also revokes the access tokens of its grant, and an access token's
// grant goes with it). hint (token_type_hint) is only the order of the
// lookups. A token that is unknown, already revoked or another client's
// revokes nothing and is not an error: the endpoint answers 200 either way.
func (s *OAuthTokenService) RevokeToken(clientID, tokenValue, hint string) error {
	if tokenValue == "" {
		return nil
	}
	hash := models.HashOAuthSecret(tokenValue)
	findRefresh := func() (bool, error) {
		var rt models.RefreshToken
		err := s.db.Where("token_hash = ?", hash).Take(&rt).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if rt.ClientID == clientID {
			_, err = s.RevokeFamily(rt.FamilyID)
		}
		return true, err
	}
	findAccess := func() (bool, error) {
		var at models.AccessToken
		err := s.db.Where("token = ?", hash).Take(&at).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if at.ClientID != clientID {
			return true, nil
		}
		if at.FamilyID != "" {
			_, err = s.RevokeFamily(at.FamilyID)
			return true, err
		}
		// A token issued before families existed has no refresh token.
		if err := s.db.Unscoped().Where("token = ?", hash).Delete(&models.AccessToken{}).Error; err != nil {
			return true, err
		}
		if h, ok := strings.CutPrefix(hash, models.OAuthSecretHashPrefix); ok && time.Now().Before(at.ExpiresAt) {
			s.publishRevoked([]string{h})
		}
		return true, nil
	}
	order := []func() (bool, error){findAccess, findRefresh}
	if hint == "refresh_token" || strings.HasPrefix(tokenValue, RefreshTokenPrefix) {
		order = []func() (bool, error){findRefresh, findAccess}
	}
	for _, find := range order {
		if found, err := find(); found || err != nil {
			return err
		}
	}
	return nil
}

// RevokeFamily revokes every token of familyID: its refresh tokens are
// marked revoked and its access tokens are deleted. It returns the stored
// hashes (models.HashOAuthSecret) of the access tokens it deleted, and
// tells the edges (WithEvents) about those that had not expired yet.
func (s *OAuthTokenService) RevokeFamily(familyID string) ([]string, error) {
	if familyID == "" {
		return nil, nil
	}
	hashes, _, err := s.revoke("family_id = ?", familyID)
	return hashes, err
}

// RevokeApps revokes every token issued for the Apps appIDs, as
// RevokeFamily does for one family: the grants of an App whose credential
// was deactivated, regenerated or deleted (TAS-89 QA D2).
func (s *OAuthTokenService) RevokeApps(appIDs []uint) ([]string, error) {
	if len(appIDs) == 0 {
		return nil, nil
	}
	hashes, _, err := s.revoke("app_id IN ?", appIDs)
	return hashes, err
}

// RevokeClient revokes every token issued to the OAuth client clientID, as
// RevokeFamily does for one family: the tokens of an issuer (WAGClientID)
// that no longer accepts Workload Authorization Grants.
func (s *OAuthTokenService) RevokeClient(clientID string) ([]string, error) {
	if clientID == "" {
		return nil, nil
	}
	hashes, _, err := s.revoke("client_id = ?", clientID)
	return hashes, err
}

// WAGClientID is the client id of the internal OAuth client that the tokens
// issued for the WAGs of token issuer issuerID belong to.
func WAGClientID(issuerID uint) string {
	return fmt.Sprintf("%s%d", models.WAGClientIDPrefix, issuerID)
}

// RevokeUser revokes every token issued to userID, as RevokeFamily does
// for one family: a disabled or deleted user's grants. Edges do not know a
// user is disabled, so the tokens they hold must go.
func (s *OAuthTokenService) RevokeUser(userID uint) ([]string, error) {
	hashes, _, err := s.revoke("user_id = ?", userID)
	return hashes, err
}

// revoke marks the refresh tokens matching where revoked and deletes the
// matching access tokens, then tells the edges about the live ones. It
// returns the hashes of the access tokens and how many refresh tokens it
// revoked.
func (s *OAuthTokenService) revoke(where string, args ...interface{}) ([]string, int64, error) {
	var deleted []models.AccessToken
	var refreshTokens int64
	err := s.db.Transaction(func(tx *gorm.DB) (err error) {
		deleted, refreshTokens, err = revokeIn(tx, where, args...)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return s.afterRevoke(deleted, where, args...), refreshTokens, nil
}

// revokeIn is the part of revoke inside the transaction tx: it returns the
// access tokens it deleted, for afterRevoke once tx has committed, and how many
// refresh tokens it revoked.
func revokeIn(tx *gorm.DB, where string, args ...interface{}) (deleted []models.AccessToken, refreshTokens int64, err error) {
	// Until none is left: a refresh that commits while the update waits
	// for it adds a token that the update does not see.
	for {
		if err := lockUnrevoked(tx, where, args...); err != nil {
			return nil, 0, err
		}
		res := tx.Model(&models.RefreshToken{}).
			Where(where, args...).Where("revoked_at IS NULL").
			Update("revoked_at", time.Now())
		if res.Error != nil {
			return nil, 0, res.Error
		}
		if res.RowsAffected == 0 {
			break
		}
		refreshTokens += res.RowsAffected
	}
	if err := lockedByID(tx).Unscoped().Select("id", "token", "expires_at").
		Where(where, args...).Find(&deleted).Error; err != nil {
		return nil, 0, err
	}
	if err := tx.Unscoped().Where(where, args...).Delete(&models.AccessToken{}).Error; err != nil {
		return nil, 0, err
	}
	return deleted, refreshTokens, nil
}

// lockUnrevoked locks the refresh tokens matching where that are not revoked.
func lockUnrevoked(tx *gorm.DB, where string, args ...interface{}) error {
	var ids []uint
	return lockedByID(tx).Model(&models.RefreshToken{}).
		Where(where, args...).Where("revoked_at IS NULL").Pluck("id", &ids).Error
}

// lockedByID has a query on tx lock the rows it returns, in the order of their
// ids. An UPDATE or DELETE locks rows in the order it finds them, so on
// Postgres two revocations of the same tokens could wait for each other. SQLite
// has one writer at a time.
func lockedByID(tx *gorm.DB) *gorm.DB {
	if tx.Dialector.Name() == "postgres" {
		tx = tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx.Order("id")
}

// afterRevoke tells the edges about the live ones of the deleted access tokens
// and takes the sign-ins off the policy status, after revokeIn's transaction
// has committed. It returns the hashes of the access tokens.
func (s *OAuthTokenService) afterRevoke(deleted []models.AccessToken, where string, args ...interface{}) []string {
	hashes := make([]string, 0, len(deleted))
	var live []string
	now := time.Now()
	for _, t := range deleted {
		hashes = append(hashes, t.Token)
		if h, ok := strings.CutPrefix(t.Token, models.OAuthSecretHashPrefix); ok && now.Before(t.ExpiresAt) {
			live = append(live, h)
		}
	}
	s.publishRevoked(live)
	// The rows of revoked refresh tokens stay, so they name the sign-ins.
	families := s.db.Model(&models.RefreshToken{}).Select("family_id").Where(where, args...)
	if err := s.db.Where("family_id IN (?)", families).Delete(&models.PolicyClient{}).Error; err != nil {
		logger.Log.Warn().Err(err).Msg("policy status: revoked sign-ins stay listed until they expire")
	}
	return hashes
}

// publishRevoked raises oauth.tokens.revoked for the edges. It is best
// effort: an edge that misses it drops the tokens at its next snapshot.
func (s *OAuthTokenService) publishRevoked(hexHashes []string) {
	if s.events == nil || len(hexHashes) == 0 {
		return
	}
	err := eventbridge.PublishDown(s.events, "control", eventbridge.OAuthTokensRevokedTopic,
		eventbridge.OAuthTokensRevoked{Hashes: hexHashes})
	if err != nil {
		logger.Log.Warn().Err(err).Msg("oauth.tokens.revoked: the event could not be raised; edges drop the tokens at their next snapshot or the tokens' expiry")
	}
}

// issue stores a new access token and refresh token for grant on tx.
//
// A sign-in client's tokens (znqr.32) are bound to its agent type, the
// grant's project and the policy pack assigned to both now (so a refresh
// picks up a changed assignment), and the access token lives as long as
// the client says.
func (s *OAuthTokenService) issue(tx *gorm.DB, grant tokenGrant) (*IssuedTokens, error) {
	accessTTL := s.accessTTL
	binding, signIn, err := signInBinding(tx, grant)
	if err != nil {
		return nil, err
	}
	if signIn != nil {
		accessTTL = signIn.AccessTokenTTL()
	}
	_, accessValue, err := NewAccessTokenService(tx).CreateAccessToken(CreateAccessTokenArgs{
		ClientID:  grant.clientID,
		UserID:    grant.userID,
		Scope:     grant.scope,
		ExpiresIn: accessTTL,
		AppID:     grant.appID,
		FamilyID:  grant.familyID,
		SignIn:    binding,
	})
	if err != nil {
		return nil, err
	}
	refreshValue, err := GenerateSecureRandomString(32)
	if err != nil {
		return nil, err
	}
	refreshValue = RefreshTokenPrefix + refreshValue
	now := time.Now()
	expiresAt := now.Add(s.refreshTTL)
	if signIn != nil && s.signInLifetime > 0 {
		started := grant.started
		if started.IsZero() {
			started = now
		}
		if end := started.Add(s.signInLifetime); end.Before(expiresAt) {
			expiresAt = end
		}
	}
	if err := tx.Create(&models.RefreshToken{
		TokenHash: models.HashOAuthSecret(refreshValue),
		FamilyID:  grant.familyID,
		ClientID:  grant.clientID,
		UserID:    grant.userID,
		AppID:     grant.appID,
		Scope:     grant.scope,
		ExpiresAt: expiresAt,

		SignInBinding: binding,
	}).Error; err != nil {
		return nil, err
	}
	issued := &IssuedTokens{
		AccessToken:  accessValue,
		RefreshToken: refreshValue,
		ExpiresIn:    accessTTL,
		Scope:        grant.scope,
	}
	if signIn != nil {
		issued.User = signInUser(grant.userID)
	}
	if slices.Contains(managedAgentTypes, binding.AgentType) {
		issued.policyClient = &models.PolicyClient{
			FamilyID: grant.familyID, UserID: grant.userID, AgentType: binding.AgentType, ProjectID: binding.ProjectID,
			AssignedPackID: binding.PolicyID, AssignedVersion: binding.PolicyVersion,
			TokenIssuedAt: now, TokenTTLSeconds: int(accessTTL.Seconds()), ExpiresAt: expiresAt,
		}
	}
	return issued, nil
}

// signInBinding is the binding of grant's tokens when its client is a
// sign-in client (returned too), else the zero binding and nil. The policy
// is the assignment that applies now; none leaves it empty.
func signInBinding(tx *gorm.DB, grant tokenGrant) (models.SignInBinding, *models.OAuthClient, error) {
	var client models.OAuthClient
	err := tx.Where("client_id = ?", grant.clientID).Take(&client).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return models.SignInBinding{}, nil, nil
	}
	if err != nil {
		return models.SignInBinding{}, nil, err
	}
	if !client.IsSignInClient() {
		return models.SignInBinding{}, nil, nil
	}
	b := models.SignInBinding{AgentType: client.AgentType, ProjectID: grant.projectID}
	policy, err := models.ResolveAgentPolicy(tx, client.AgentType, grant.projectID, grant.userID)
	switch {
	case err == nil:
		b.PolicyID, b.PolicyVersion = policy.PackID, policy.PackVersion
	case errors.Is(err, models.ErrAgentPolicyNotPublished):
		// A broken assignment must not lock users out: the token records
		// no policy. Serving the policy is what has to fail.
		logger.Warn(fmt.Sprintf("Sign-in token for %s issued without a policy: %v", client.AgentType, err))
	case !errors.Is(err, models.ErrAgentPolicyAssignmentNotFound):
		return models.SignInBinding{}, nil, err
	}
	return b, &client, nil
}
