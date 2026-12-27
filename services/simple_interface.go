package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// ErrBudgetCheckUnavailable marks a CheckBudget error that is not a budget
// decision: the check itself could not run (for example the store was busy).
// The request is still refused, but the gateway answers 503 rather than a 403
// "Budget limit exceeded" that would send the client looking at a budget with
// room to spare. Wrap it with %w.
var ErrBudgetCheckUnavailable = errors.New("budget check unavailable")

// ErrCredentialCheckUnavailable marks a GetCredentialBySecret or token auth
// error that is not a verdict on the credential: it could not be checked (the
// microgateway's control plane was unreachable, or failed while looking it up;
// no usable keys of the token's issuer). The gateway
// answers a retryable 503 rather than a 401 that tells the client its key is
// wrong. Wrap it with %w.
var ErrCredentialCheckUnavailable = errors.New("credential check unavailable")

// ErrCredentialKnownBad marks a GetCredentialBySecret or
// GetValidAccessTokenByToken error that is a verdict on the credential itself:
// unknown, expired, revoked or switched off, so that a repeat cannot succeed.
// On its LLM routes the gateway then tells the client not to repeat the
// request. Never mark an error that can go away by itself. Wrap it with %w.
var ErrCredentialKnownBad = errors.New("credential known to be bad")

// CredentialInvalidMessage is the control plane's answer to an edge for a key
// it does not know, or that is switched off. Edges compare the text.
const CredentialInvalidMessage = "Invalid token"

// ErrTokenUserUnavailable is an ErrCredentialCheckUnavailable: the groups of
// a token's user could not be brought up to date with the token. Whoever
// returns it logs the reason. The gateways do not log it again: their one
// limited warning would then hide another credential check that fails.
var ErrTokenUserUnavailable = fmt.Errorf("the groups of the token's user could not be checked with the control plane: %w", ErrCredentialCheckUnavailable)

// ErrAppInactive marks a GetCredentialBySecret error for a credential whose
// App is switched off. The gateway answers 403 "app is inactive", as it does
// when it finds the inactive App itself. Wrap it with %w.
var ErrAppInactive = errors.New(AppInactiveMessage)

// AppInactiveMessage is the refusal for an App whose live switch is off. The
// control plane sends it as the error message of a rejected token validation,
// which is how a microgateway tells an inactive App from an unknown token.
const AppInactiveMessage = "app is inactive"

// BudgetServiceInterface defines budget operations needed by the application.
// This interface allows implementations to use databases, files, or other storage backends.
type BudgetServiceInterface interface {
	CheckBudget(app *models.App, llm *models.LLM) (float64, float64, error)
	AnalyzeBudgetUsage(app *models.App, llm *models.LLM)
}

// CredentialBySecretContext is implemented by a ServiceInterface whose
// credential lookup can carry the request's context: on the microgateway a
// token cache miss calls the hub, and with the request's context that RPC
// joins the request's trace. The proxy uses it when the service has it, and
// GetCredentialBySecret otherwise.
type CredentialBySecretContext interface {
	GetCredentialBySecretContext(ctx context.Context, secret string) (*models.Credential, error)
}

// ServiceInterface defines the core operations needed by the application.
// This interface abstracts the data layer, allowing implementations to use databases,
// files, APIs, or any other backend while providing the same functionality.
//
// This unified interface consolidates functionality from the original ServiceInterface
// and GatewayServiceInterface to eliminate duplication and confusion.
type ServiceInterface interface {
	// LLM Management
	GetActiveLLMs() ([]models.LLM, error)
	GetLLMByID(id uint) (*models.LLM, error)
	GetLLMSettingsByID(id uint) (*models.LLMSettings, error)

	// Datasource Management
	GetActiveDatasources() ([]models.Datasource, error)
	GetDatasourceByID(id uint) (*models.Datasource, error)

	// Authentication & Authorization
	GetCredentialBySecret(secret string) (*models.Credential, error)
	AuthenticateUser(email, password string) (*models.User, error)
	GetUserByAPIKey(apiKey string) (*models.User, error)
	GetUserByEmail(email string) (*models.User, error)
	GetUserByID(id uint, preload ...string) (*models.User, error)
	AddUserToGroup(userID, groupID uint) error

	// OAuth Authentication (returns errors for implementations that don't support OAuth)
	GetValidAccessTokenByToken(token string) (*models.AccessToken, error)
	GetOAuthClient(clientID string) (*models.OAuthClient, error)

	// App Management
	GetAppByID(id uint) (*models.App, error)
	GetAppByCredentialID(credID uint) (*models.App, error)

	// Tool Management
	GetToolByID(id uint) (*models.Tool, error)
	GetToolBySlug(slug string) (*models.Tool, error)
	CallToolOperation(toolID uint, operationID string, params map[string][]string, payload map[string]interface{}, headers map[string][]string) (interface{}, error)

	// Analytics & Pricing
	GetModelPriceByModelNameAndVendor(modelName, vendor string) (*models.ModelPrice, error)

	// Filter Management (for scripting support)
	GetFilterByID(id uint) (*models.Filter, error)
	GetAllFilters(pageSize int, pageNumber int, all bool) ([]models.Filter, int64, int, error)
}
