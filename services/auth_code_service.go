package services

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AuthCodeService handles business logic for authorization codes.
type AuthCodeService struct {
	db *gorm.DB
}

// NewAuthCodeService creates a new AuthCodeService.
func NewAuthCodeService(db *gorm.DB) *AuthCodeService {
	return &AuthCodeService{db: db}
}

// GenerateSecureRandomString generates a secure random string of given length.
func GenerateSecureRandomString(length int) (string, error) {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

// CreateAuthCodeArgs holds arguments for creating an authorization code.
type CreateAuthCodeArgs struct {
	ClientID            string
	UserID              uint
	RedirectURI         string
	Scope               string
	ExpiresIn           time.Duration // How long the code is valid for
	CodeChallenge       string
	CodeChallengeMethod string
	AppID               *uint // Selected app ID for MCP OAuth
}

// CreateAuthCode generates, stores, and returns a new authorization code.
func (s *AuthCodeService) CreateAuthCode(args CreateAuthCodeArgs) (*models.AuthCode, string, error) {
	codeValue, err := GenerateSecureRandomString(32) // Generate a 64-character hex string
	if err != nil {
		return nil, "", err
	}

	// Only the hash is stored (models.HashOAuthSecret); the value goes to
	// the client once, in the redirect.
	authCode := &models.AuthCode{
		Code:                models.HashOAuthSecret(codeValue),
		ClientID:            args.ClientID,
		UserID:              args.UserID,
		RedirectURI:         args.RedirectURI,
		Scope:               args.Scope,
		ExpiresAt:           time.Now().Add(args.ExpiresIn),
		CodeChallenge:       args.CodeChallenge,
		CodeChallengeMethod: args.CodeChallengeMethod,
		Used:                false,
		AppID:               args.AppID,
	}

	if err := s.db.Create(authCode).Error; err != nil {
		return nil, "", err
	}
	return authCode, codeValue, nil
}

// GetValidAuthCodeByCode retrieves an authorization code by its value,
// checking for expiry and if it has already been used.
func (s *AuthCodeService) GetValidAuthCodeByCode(codeValue string) (*models.AuthCode, error) {
	var authCode models.AuthCode
	err := s.db.Where("code = ?", models.HashOAuthSecret(codeValue)).First(&authCode).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("authorization code not found")
		}
		return nil, err
	}

	if authCode.Used {
		return nil, errors.New("authorization code has already been used")
	}

	if time.Now().After(authCode.ExpiresAt) {
		return nil, errors.New("authorization code has expired")
	}

	return &authCode, nil
}

// ErrAuthCodeNotRedeemable is returned by MarkAuthCodeAsUsed when the code
// does not exist, has expired, or was already used (possibly by a
// concurrent request).
var ErrAuthCodeNotRedeemable = errors.New("authorization code already used, expired or unknown")

// MarkAuthCodeAsUsed redeems an authorization code. It is a single
// conditional UPDATE, so of any number of concurrent redemptions of the same
// code exactly one succeeds; the rest get ErrAuthCodeNotRedeemable. (It used
// to read the code and then Save it, and two requests could both pass the
// read.)
func (s *AuthCodeService) MarkAuthCodeAsUsed(codeValue string) error {
	return markAuthCodeUsed(s.db, codeValue, "")
}

// markAuthCodeUsed is MarkAuthCodeAsUsed on db, recording familyID (the
// token family the code is redeemed for) on the code when it is set.
func markAuthCodeUsed(db *gorm.DB, codeValue, familyID string) error {
	updates := map[string]interface{}{"used": true}
	if familyID != "" {
		updates["family_id"] = familyID
	}
	res := db.Model(&models.AuthCode{}).
		Where("code = ? AND used = ? AND expires_at > ?", models.HashOAuthSecret(codeValue), false, time.Now()).
		Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrAuthCodeNotRedeemable
	}
	return nil
}
