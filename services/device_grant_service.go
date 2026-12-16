package services

import (
	"crypto/rand"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The RFC 8628 device authorization grant (midsommar-clean-znqr.30).
const (
	// DeviceCodeGrantType is the grant_type a client polls the token
	// endpoint with.
	DeviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"
	// DeviceCodeTTL is how long a device and user code pair is valid.
	DeviceCodeTTL = 10 * time.Minute
	// DeviceCodeInterval is the least time between polls a client is
	// given; each slow_down adds DeviceCodeSlowDown (RFC 8628 section 3.5).
	DeviceCodeInterval = 5 * time.Second
	DeviceCodeSlowDown = 5 * time.Second

	// userCodeAlphabet has no vowels and no look-alike characters (RFC 8628
	// section 6.1): 20 characters, 8 of them per code (about 34.6 bits,
	// with entry rate-limited).
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	userCodeLen      = 8
)

// Errors of the device grant. The token endpoint answers each with the RFC
// 8628 section 3.5 error of the same name; ErrDeviceCodeInvalid is
// invalid_grant.
var (
	ErrDeviceAuthPending  = errors.New("authorization_pending")
	ErrDeviceSlowDown     = errors.New("slow_down")
	ErrDeviceAccessDenied = errors.New("access_denied")
	ErrDeviceCodeExpired  = errors.New("expired_token")
	ErrDeviceCodeInvalid  = errors.New("device code unknown, redeemed or issued to another client")
	// ErrUserCodeInvalid is a user code that is unknown, expired or already
	// approved or denied.
	ErrUserCodeInvalid = errors.New("user code unknown, expired or already used")
	// ErrDeviceGrantNoKey: codes are stored as keyed hashes only, so
	// without an encryption key none are issued.
	ErrDeviceGrantNoKey = errors.New("the device grant needs the encryption key (TYK_AI_SECRET_KEY) to hash its codes")
)

// DeviceAuthorizationStart is what the device authorization endpoint
// returns. The codes are never stored; only their hashes are.
type DeviceAuthorizationStart struct {
	DeviceCode string
	UserCode   string // formatted XXXX-XXXX
	ExpiresIn  time.Duration
	Interval   time.Duration
}

// DeviceGrantService runs the device grant over device_authorizations and
// issues the tokens through tokens.
type DeviceGrantService struct {
	db     *gorm.DB
	tokens *OAuthTokenService
	now    func() time.Time
}

// NewDeviceGrantService returns the service; tokens issues on redemption.
func NewDeviceGrantService(db *gorm.DB, tokens *OAuthTokenService) *DeviceGrantService {
	return &DeviceGrantService{db: db, tokens: tokens, now: time.Now}
}

// deviceCodeHash is the stored form of a code: keyed with the encryption
// key, or nothing (and false) without one, so a user code, which is short,
// cannot be found by trying every value against a copy of the database.
func deviceCodeHash(code string) (string, bool) {
	if secrets.LookupHashPrefix() != secrets.LookupHashKeyedPrefix {
		return "", false
	}
	return secrets.LookupHash(code), true
}

// NormalizeUserCode is the user code as stored: upper case, without the
// separator or spaces a user may type.
func NormalizeUserCode(code string) string {
	r := strings.NewReplacer("-", "", " ", "")
	return strings.ToUpper(r.Replace(strings.TrimSpace(code)))
}

func newUserCode() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(userCodeAlphabet)))
	for i := 0; i < userCodeLen; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(userCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// Start creates a device authorization for clientID (already
// authenticated by the caller) and scope. Expired rows are removed first.
func (s *DeviceGrantService) Start(clientID, scope string) (*DeviceAuthorizationStart, error) {
	now := s.now()
	if err := s.db.Where("expires_at < ?", now).Delete(&models.DeviceAuthorization{}).Error; err != nil {
		return nil, err
	}
	deviceCode, err := GenerateSecureRandomString(32)
	if err != nil {
		return nil, err
	}
	deviceHash, ok := deviceCodeHash(deviceCode)
	if !ok {
		return nil, ErrDeviceGrantNoKey
	}
	// A user code that collides with a live one is drawn again.
	for attempt := 0; attempt < 5; attempt++ {
		userCode, err := newUserCode()
		if err != nil {
			return nil, err
		}
		userHash, _ := deviceCodeHash(userCode)
		var taken int64
		if err := s.db.Model(&models.DeviceAuthorization{}).Where("user_code_hash = ?", userHash).Count(&taken).Error; err != nil {
			return nil, err
		}
		if taken > 0 {
			continue
		}
		row := models.DeviceAuthorization{
			DeviceCodeHash:  deviceHash,
			UserCodeHash:    userHash,
			ClientID:        clientID,
			Scope:           scope,
			Status:          models.DeviceAuthPending,
			IntervalSeconds: int(DeviceCodeInterval / time.Second),
			ExpiresAt:       now.Add(DeviceCodeTTL),
		}
		if err := s.db.Create(&row).Error; err != nil {
			return nil, err
		}
		return &DeviceAuthorizationStart{
			DeviceCode: deviceCode,
			UserCode:   userCode[:4] + "-" + userCode[4:],
			ExpiresIn:  DeviceCodeTTL,
			Interval:   DeviceCodeInterval,
		}, nil
	}
	return nil, errors.New("could not draw a unique user code")
}

// PendingByUserCode returns the pending, unexpired authorization of a user
// code, for the approval page; ErrUserCodeInvalid otherwise.
func (s *DeviceGrantService) PendingByUserCode(userCode string) (*models.DeviceAuthorization, error) {
	hash, ok := deviceCodeHash(NormalizeUserCode(userCode))
	if !ok {
		return nil, ErrDeviceGrantNoKey
	}
	var row models.DeviceAuthorization
	err := s.db.Where("user_code_hash = ? AND status = ? AND expires_at > ?", hash, models.DeviceAuthPending, s.now()).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrUserCodeInvalid
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// Approve records the user's approval of a pending user code, binding the
// tokens to userID and appID. Deny records a refusal. Either succeeds once
// per code; a code that is no longer pending or has expired gives
// ErrUserCodeInvalid.
func (s *DeviceGrantService) Approve(userCode string, userID, appID uint) error {
	return s.decide(userCode, map[string]any{"status": models.DeviceAuthApproved, "user_id": userID, "app_id": appID})
}

// ApproveSignIn is Approve for a sign-in client (znqr.32): it also records
// the agent type and the project the tokens are bound to (projectID nil:
// none).
func (s *DeviceGrantService) ApproveSignIn(userCode string, userID, appID uint, agentType string, projectID *uint) error {
	return s.decide(userCode, map[string]any{"status": models.DeviceAuthApproved, "user_id": userID, "app_id": appID,
		"agent_type": agentType, "project_id": projectID})
}

// Deny: see Approve.
func (s *DeviceGrantService) Deny(userCode string, userID uint) error {
	return s.decide(userCode, map[string]any{"status": models.DeviceAuthDenied, "user_id": userID})
}

func (s *DeviceGrantService) decide(userCode string, set map[string]any) error {
	hash, ok := deviceCodeHash(NormalizeUserCode(userCode))
	if !ok {
		return ErrDeviceGrantNoKey
	}
	res := s.db.Model(&models.DeviceAuthorization{}).
		Where("user_code_hash = ? AND status = ? AND expires_at > ?", hash, models.DeviceAuthPending, s.now()).
		Updates(set)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrUserCodeInvalid
	}
	return nil
}

// Poll answers one token request for deviceCode from clientID (already
// authenticated). It gives ErrDeviceAuthPending, ErrDeviceSlowDown (the
// interval is raised), ErrDeviceAccessDenied, ErrDeviceCodeExpired or
// ErrDeviceCodeInvalid, or, for an approved code, issues the tokens of a
// new family; check, when set, vets the approved row first (its user and
// App still active) and its error is returned as is. The code is redeemed
// in the transaction that stores the tokens, so it gives tokens once.
func (s *DeviceGrantService) Poll(deviceCode, clientID string, check func(*models.DeviceAuthorization) error) (*IssuedTokens, error) {
	hash, ok := deviceCodeHash(deviceCode)
	if !ok {
		return nil, ErrDeviceGrantNoKey
	}
	var row models.DeviceAuthorization
	err := s.db.Where("device_code_hash = ?", hash).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrDeviceCodeInvalid
	}
	if err != nil {
		return nil, err
	}
	if row.ClientID != clientID || row.Status == models.DeviceAuthRedeemed {
		return nil, ErrDeviceCodeInvalid
	}
	now := s.now()
	if !now.Before(row.ExpiresAt) {
		return nil, ErrDeviceCodeExpired
	}
	switch row.Status {
	case models.DeviceAuthDenied:
		return nil, ErrDeviceAccessDenied
	case models.DeviceAuthPending:
		return nil, s.pending(&row, now)
	}

	if check != nil {
		if err := check(&row); err != nil {
			return nil, err
		}
	}
	grant := tokenGrant{familyID: uuid.NewString(), clientID: row.ClientID, scope: row.Scope, appID: row.AppID, projectID: row.ProjectID}
	if row.UserID != nil {
		grant.userID = *row.UserID
	}
	var issued *IssuedTokens
	err = s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.DeviceAuthorization{}).
			Where("id = ? AND status = ?", row.ID, models.DeviceAuthApproved).
			Update("status", models.DeviceAuthRedeemed)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrDeviceCodeInvalid
		}
		var err error
		issued, err = s.tokens.issue(tx, grant)
		return err
	})
	if err != nil {
		return nil, err
	}
	return issued, nil
}

// pending records a poll of a pending code: slow_down, with the interval
// raised, when it comes sooner than the interval after the last one, else
// authorization_pending.
func (s *DeviceGrantService) pending(row *models.DeviceAuthorization, now time.Time) error {
	set := map[string]any{"last_polled_at": now}
	interval := time.Duration(row.IntervalSeconds) * time.Second
	slow := row.LastPolledAt != nil && now.Sub(*row.LastPolledAt) < interval
	if slow {
		set["interval_seconds"] = row.IntervalSeconds + int(DeviceCodeSlowDown/time.Second)
	}
	if err := s.db.Model(&models.DeviceAuthorization{}).Where("id = ?", row.ID).Updates(set).Error; err != nil {
		return err
	}
	if slow {
		return ErrDeviceSlowDown
	}
	return ErrDeviceAuthPending
}
