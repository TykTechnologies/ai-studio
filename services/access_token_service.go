package services

import (
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrLLMScopeNotSignIn refuses the llm scope to a token that is neither a
// sign-in client's nor a workload's (CheckLLMScope).
var ErrLLMScopeNotSignIn = errors.New("the llm scope is issued only to the sign-in clients of coding agents")

// CheckLLMScope is the one rule for the llm scope (znqr.32): only a
// sign-in client's token, which carries its sign-in binding, and the token
// of a Workload Authorization Grant (grant, TAS-154) may hold it.
// CreateAccessToken applies it to every token minted, whatever the grant
// (authorization code, refresh, device, jwt-bearer); a grant may also
// apply it earlier, to refuse before it changes anything.
func CheckLLMScope(scope, grant string, signIn models.SignInBinding) error {
	if oauthscope.Grants(scope, oauthscope.LLM) && signIn.AgentType == "" && grant != models.AccessTokenGrantWAG {
		return ErrLLMScopeNotSignIn
	}
	return nil
}

// AccessTokenService handles business logic for access tokens.
type AccessTokenService struct {
	db *gorm.DB
}

// NewAccessTokenService creates a new AccessTokenService.
func NewAccessTokenService(db *gorm.DB) *AccessTokenService {
	return &AccessTokenService{db: db}
}

// CreateAccessTokenArgs holds arguments for creating an access token.
type CreateAccessTokenArgs struct {
	ClientID  string
	UserID    uint
	Scope     string
	ExpiresIn time.Duration // How long the token is valid for
	// AppID binds the token to the app chosen at consent. A token minted without
	// it authorises no resource at the gateway.
	AppID *uint
	// FamilyID is the token family (OAuthTokenService) the token belongs
	// to, so a reused code or refresh token revokes it.
	FamilyID string
	// Grant and Identity are stored as models.AccessToken.Grant and
	// Identity (an ID-JAG's or a WAG's token; "" otherwise).
	Grant    string
	Identity string
	// SignIn is the binding of a sign-in client's token (znqr.32).
	SignIn models.SignInBinding
}

// AccessTokenPrefix starts every access token CreateAccessToken mints. An
// edge asks the control plane only about bearer tokens of this shape (it
// does not hold a token minted after its last configuration snapshot).
const AccessTokenPrefix = "mcpat_"

// CreateAccessToken generates, stores, and returns a new access token.
// The actual token value is also returned for immediate use.
func (s *AccessTokenService) CreateAccessToken(args CreateAccessTokenArgs) (*models.AccessToken, string, error) {
	if err := CheckLLMScope(args.Scope, args.Grant, args.SignIn); err != nil {
		return nil, "", err
	}
	// Generate a secure random string for the token value.
	// Length can be adjusted; e.g., 32 bytes for a 64-character hex string.
	tokenValue, err := GenerateSecureRandomString(32)
	if err != nil {
		return nil, "", err
	}
	tokenValue = AccessTokenPrefix + tokenValue

	// Only the hash is stored (models.HashOAuthSecret); the value goes to
	// the client once.
	accessToken := &models.AccessToken{
		Token:     models.HashOAuthSecret(tokenValue),
		ClientID:  args.ClientID,
		UserID:    args.UserID,
		Scope:     args.Scope,
		ExpiresAt: time.Now().Add(args.ExpiresIn),
		AppID:     args.AppID,
		FamilyID:  args.FamilyID,
		Grant:     args.Grant,
		Identity:  args.Identity,

		SignInBinding: args.SignIn,
	}

	if err := s.db.Create(accessToken).Error; err != nil {
		return nil, "", err
	}
	return accessToken, tokenValue, nil
}

// What GetValidAccessTokenByToken returns for a token that is not valid. Any
// other error means that the lookup failed.
var (
	ErrAccessTokenNotFound = errors.New("access token not found")
	ErrAccessTokenExpired  = errors.New("access token has expired")
)

// GetValidAccessTokenByToken retrieves an access token by its value and checks if it's valid (not expired).
func (s *AccessTokenService) GetValidAccessTokenByToken(tokenValue string) (*models.AccessToken, error) {
	var accessToken models.AccessToken
	err := s.db.Where("token = ?", models.HashOAuthSecret(tokenValue)).First(&accessToken).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAccessTokenNotFound
		}
		return nil, err
	}

	if time.Now().After(accessToken.ExpiresAt) {
		return nil, ErrAccessTokenExpired
	}

	return &accessToken, nil
}
