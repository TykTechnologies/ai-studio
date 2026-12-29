// Package tokenauth is Studio's service for native token authentication
// (TAS-51; models in models/token_auth.go): token issuers, the validation and
// auto-provisioning settings, template mappings, the token-auth attachment
// of gateway endpoints and the client bindings of Apps. The API handlers
// are core; the service is Enterprise, registered from the enterprise
// module's init (RegisterEnterpriseFactory). Without it every route
// answers 402.
package tokenauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Errors the service returns; the API maps them to status codes.
var (
	// ErrNotFound: the issuer, mapping, binding or endpoint does not exist
	// (404).
	ErrNotFound = errors.New("not found")
	// ErrInvalid is wrapped by validation errors (400).
	ErrInvalid = errors.New("invalid")
)

// Invalidf returns a validation error (400) with the message.
func Invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// InUseError refuses deleting an issuer that bindings or endpoints still
// use (409); Users names them ("App Billing", "LLM gpt-4o").
type InUseError struct {
	Users []string
}

func (e *InUseError) Error() string {
	return "the issuer is still used by " + strings.Join(e.Users, ", ")
}

// ClientTakenError refuses binding a client another App holds (409). The
// API names the App only to a caller who may read it (WorkspaceID is the
// App's stored Workspace).
type ClientTakenError struct {
	AppID       uint
	AppName     string
	WorkspaceID uint
}

func (e *ClientTakenError) Error() string {
	return fmt.Sprintf("the client is already bound to App %q (id %d)", e.AppName, e.AppID)
}

// Binding is an App's client: the issuer and the token's tenant and client
// id claims.
type Binding struct {
	IssuerID uint
	TenantID string
	ClientID string
}

// TestResult is the outcome of an issuer connection test.
type TestResult struct {
	// KeyCount is the number of usable signing keys in the issuer's JWKS;
	// Error says why the test failed (KeyCount is then 0).
	KeyCount int    `json:"key_count"`
	Error    string `json:"error,omitempty"`
}

// IssuerStatus is what uses an issuer and whether edges can use it.
type IssuerStatus struct {
	// UsedBy names the App bindings and endpoints that name the issuer
	// ("App Billing", "LLM gpt-4o"), as InUseError.
	UsedBy []string `json:"used_by"`
	// Problem says why edges cannot use the issuer (a reference that does
	// not resolve, a header that cannot be decrypted); empty when they can.
	Problem string `json:"problem,omitempty"`
}

// Service manages token authentication. userID is the acting user, for
// events.
type Service interface {
	ListIssuers() ([]models.TokenIssuer, error)
	GetIssuer(id uint) (*models.TokenIssuer, error)
	CreateIssuer(issuer *models.TokenIssuer, userID uint) error
	UpdateIssuer(issuer *models.TokenIssuer, userID uint) error
	DeleteIssuer(id, userID uint) error
	// TestIssuer runs OIDC discovery (when the issuer has no JWKS URI) and
	// a JWKS fetch as an edge would, with the issuer's request headers and
	// CA bundle. A failed fetch is a TestResult, not an error.
	TestIssuer(ctx context.Context, id uint) (*TestResult, error)
	// IssuerStatuses reports, for each issuer in order, what uses it and
	// whether edges can use it (its references resolve, its URLs are
	// https). It reads the uses of all the issuers at once.
	IssuerStatuses(issuers []models.TokenIssuer) ([]IssuerStatus, error)

	GetSettings() (*models.TokenAuthSettings, error)
	SaveSettings(settings *models.TokenAuthSettings, userID uint) error

	ListMappings() ([]models.TokenAuthTemplateMapping, error)
	CreateMapping(mapping *models.TokenAuthTemplateMapping, userID uint) error
	UpdateMapping(mapping *models.TokenAuthTemplateMapping, userID uint) error
	DeleteMapping(id, userID uint) error

	// GetEndpoint returns an endpoint's attachment; one that has none is
	// off (a zero row).
	GetEndpoint(objectType string, objectID uint) (*models.EndpointTokenAuth, error)
	SaveEndpoint(e *models.EndpointTokenAuth, userID uint) error

	GetBinding(appID uint) (*models.AppTokenBinding, error)
	// SetBinding creates or changes an App's binding. A new binding is
	// approved; a changed one keeps its approval state.
	SetBinding(appID uint, b Binding, userID uint) (*models.AppTokenBinding, error)
	DeleteBinding(appID, userID uint) error

	// ProvisionClient resolves a token client an edge asked about
	// (ProvisionTokenClient, TAS-51 auto-provisioning). A bound client is
	// left as it is: ready when approved; pending while its App awaits
	// approval, unless approval is no longer required for what the App was
	// provisioned with, when it is approved now. An unbound client whose
	// permissions match template mappings is provisioned an App from them,
	// live at once or pending approval. Anything else is refused.
	ProvisionClient(ctx context.Context, req ProvisionRequest) (*ProvisionResult, error)
}

// ProvisionRequest names a client whose token validated on an edge.
// Permissions are the token's; the templates are matched from them here,
// never taken from the edge.
type ProvisionRequest struct {
	IssuerID    uint
	TenantID    string
	ClientID    string
	Permissions []string
	// Origin says how the client asked: "" for a bearer token at an edge,
	// models.TokenBindingOriginWAG for a Workload Authorization Grant. A WAG
	// client is only ever an Agent, and always awaits an approver.
	Origin string
	// DisplayName is the nickname the client's platform gives it, empty for
	// none: unverified, shown in the App's description only, never in its
	// name.
	DisplayName string
}

// ProvisionStatus is what ProvisionClient decided.
type ProvisionStatus int

const (
	// ProvisionRefused: no App for the client; Reason says why.
	ProvisionRefused ProvisionStatus = iota
	// ProvisionReady: the client is bound to AppID and approved.
	ProvisionReady
	// ProvisionPending: the client's App (AppID) awaits an approver.
	ProvisionPending
)

// ProvisionCode says which refusal a ProvisionRefused is, for a caller that
// answers them differently.
type ProvisionCode string

const (
	// ProvisionCodeOther: any other refusal (no template mapping matches,
	// auto-provisioning is off).
	ProvisionCodeOther ProvisionCode = ""
	// ProvisionCodeRejected: an approver rejected the client.
	ProvisionCodeRejected ProvisionCode = "rejected"
	// ProvisionCodeLimitReached: too many clients of the issuer await
	// approval.
	ProvisionCodeLimitReached ProvisionCode = "limit_reached"
	// ProvisionCodeNotAgent: the client is bound to an App that is not an
	// Agent, which a WAG client must be.
	ProvisionCodeNotAgent ProvisionCode = "not_agent"
	// ProvisionCodeAppInactive: the client is bound and approved, but its
	// App (AppID) is not served.
	ProvisionCodeAppInactive ProvisionCode = "app_inactive"
)

// ProvisionResult is the outcome of ProvisionClient.
type ProvisionResult struct {
	Status ProvisionStatus
	// Code is set for a request with Origin models.TokenBindingOriginWAG
	// that was refused.
	Code  ProvisionCode
	AppID uint
	// Reason says why a client was refused, for logs; never sent to the
	// client.
	Reason string
}

// Events are the system events the service emits
// (*services.SystemEventEmitter).
type Events interface {
	EmitTokenAuthChanged(what string, objectID, userID uint)
	EmitTokenBindingChanged(appID, userID uint)
}

// Deps is what the Enterprise implementation needs from the host.
type Deps struct {
	DB *gorm.DB
	// Events returns the event emitter, or nil before the bus is wired.
	Events func() Events
	// CheckEndpoint returns an error when an endpoint does not exist
	// (PluginService.CheckEndpoint, services.ErrEndpointNotFound); the
	// service reports it as ErrNotFound.
	CheckEndpoint func(objectType string, objectID uint) error
	// Apps creates, approves and removes auto-provisioned Apps
	// (*services.Service).
	Apps Apps
}

// Apps is what the Enterprise service needs of the App service
// (*services.Service).
type Apps interface {
	CreateApp(name, description string, userID uint, datasourceIDs, llmIDs, toolIDs []uint, monthlyBudget *float64, budgetStartDate *time.Time, metadata map[string]interface{}, opts ...services.AppOption) (*models.App, error)
	DeleteApp(id uint) error
	SetAppGovernanceState(appID uint, active *bool, flags map[string]string, reason, setBy string) (*models.App, map[string]interface{}, error)
	ActivateAppCredential(appID uint) error
	ApproveTokenBinding(appID, userID uint) (*models.App, error)
	NotifyAdmins(notificationID, title, content string, opts services.NotifyOptions) error
	// RevokeOAuthClientTokens ends every token issued to an OAuth client
	// and tells the edges: an issuer's (services.WAGClientID) when it stops
	// accepting Workload Authorization Grants. OAuthTokenService.RevokeClient
	// alone tells no edge without the event bus, which Deps does not carry.
	RevokeOAuthClientTokens(clientID string) error
}

// DepsFor is the Deps of a Studio with svc: the API's service and the
// control server's provisioner (ProvisionTokenClient) are built from it.
func DepsFor(svc *services.Service) Deps {
	return Deps{
		DB: svc.DB,
		Events: func() Events {
			if svc.SystemEvents == nil {
				return nil
			}
			return svc.SystemEvents
		},
		CheckEndpoint: svc.PluginService.CheckEndpoint,
		Apps:          svc,
	}
}

// FactoryFunc builds the Enterprise service.
type FactoryFunc func(Deps) Service

var enterpriseFactory FactoryFunc

// RegisterEnterpriseFactory is called by the Enterprise implementation's
// init().
func RegisterEnterpriseFactory(f FactoryFunc) { enterpriseFactory = f }

// IsEnterpriseAvailable reports whether the Enterprise implementation is
// linked in.
func IsEnterpriseAvailable() bool { return enterpriseFactory != nil }

// Token, SPIFFE and CIMD identity bindings of Apps need the Enterprise
// implementation.
func init() { services.EnterpriseBindingsAvailable = IsEnterpriseAvailable }

// NewService returns the Enterprise service, or nil when it is not linked
// in.
func NewService(d Deps) Service {
	if enterpriseFactory == nil {
		return nil
	}
	return enterpriseFactory(d)
}
