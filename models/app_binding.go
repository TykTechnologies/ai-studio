package models

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Identity binding kinds (AppTokenBinding.Kind).
const (
	// AppBindingKey: the App's own credential (ClientID is its id).
	AppBindingKey = "key"
	// AppBindingTokenClient: a token issuer's client (tenant, client id).
	AppBindingTokenClient = "token_client"
	// AppBindingTokenSubject: a token issuer's subject (sub).
	AppBindingTokenSubject = "token_subject"
	// AppBindingEntraAgent: a Microsoft Entra agent identity's object id.
	AppBindingEntraAgent = "entra_agent"
	// AppBindingOAuthClient: a client of Studio's OAuth server.
	AppBindingOAuthClient = "oauth_client"
	// AppBindingCIMD: an OAuth client identified by its metadata document URL.
	AppBindingCIMD = "cimd"
	// AppBindingSPIFFE: a workload's SPIFFE ID.
	AppBindingSPIFFE = "spiffe"
)

// AppBindingKinds lists the binding kinds.
var AppBindingKinds = []string{AppBindingKey, AppBindingTokenClient, AppBindingTokenSubject, AppBindingEntraAgent,
	AppBindingOAuthClient, AppBindingCIMD, AppBindingSPIFFE}

// AppBindingEnterprise reports whether a binding kind needs the Enterprise
// Edition: those resolved by token auth, SPIFFE and CIMD.
func AppBindingEnterprise(kind string) bool {
	switch kind {
	case AppBindingTokenClient, AppBindingTokenSubject, AppBindingEntraAgent, AppBindingCIMD, AppBindingSPIFFE:
		return true
	}
	return false
}

// ErrInvalidBinding is returned for a binding whose fields do not fit its
// kind.
var ErrInvalidBinding = errors.New("invalid identity binding")

// ErrBindingTaken is returned when the identity is already bound to an App.
var ErrBindingTaken = errors.New("this identity is already bound to an App")

// ErrBindingNotOwner is returned when a caller may not claim the identity:
// an OAuth client they do not own (only its owner or an admin may bind it),
// or a token subject or Entra agent (admins only).
var ErrBindingNotOwner = errors.New("only the identity's owner or an admin may bind it")

// ErrTokenClientRoute is returned when the bindings sub-resource is asked to
// remove an App's token_client binding, which has its own route.
var ErrTokenClientRoute = errors.New("an App's token client binding is removed with DELETE /apps/{id}/token-binding")

// NormalizeAppBinding trims a binding and checks its fields against its
// kind. It does not check that the issuer, credential or OAuth client exist.
func NormalizeAppBinding(b *AppTokenBinding) error {
	b.Kind = strings.TrimSpace(b.Kind)
	b.TenantID = strings.TrimSpace(b.TenantID)
	b.ClientID = strings.TrimSpace(b.ClientID)
	if b.ClientID == "" {
		return fmt.Errorf("%w: a value is required", ErrInvalidBinding)
	}
	if len(b.ClientID) > 255 || len(b.TenantID) > 255 {
		return fmt.Errorf("%w: values are at most 255 bytes", ErrInvalidBinding)
	}
	named := "a " + b.Kind + " binding"
	if b.Kind == AppBindingEntraAgent || b.Kind == AppBindingOAuthClient {
		named = "an " + b.Kind + " binding"
	}
	issuer := func(need bool) error {
		if need && b.IssuerID == 0 {
			return fmt.Errorf("%w: %s needs a token issuer", ErrInvalidBinding, named)
		}
		if !need && (b.IssuerID != 0 || b.TenantID != "") {
			return fmt.Errorf("%w: %s has no issuer or tenant", ErrInvalidBinding, named)
		}
		return nil
	}
	switch b.Kind {
	case AppBindingTokenClient:
		// A token client is a tenant's client: both claims identify it, as
		// the App token binding route requires (tokenauth SetBinding).
		if b.TenantID == "" {
			return fmt.Errorf("%w: a token client binding needs a tenant ID", ErrInvalidBinding)
		}
		return issuer(true)
	case AppBindingTokenSubject, AppBindingEntraAgent:
		// Every token has a tenant, and its agent is the one bound with it.
		if b.TenantID == "" {
			return fmt.Errorf("%w: %s needs a tenant ID", ErrInvalidBinding, named)
		}
		return issuer(true)
	case AppBindingKey:
		if _, err := strconv.ParseUint(b.ClientID, 10, 64); err != nil {
			return fmt.Errorf("%w: a key binding names the App's credential id", ErrInvalidBinding)
		}
		return issuer(false)
	case AppBindingOAuthClient:
		// Bound, every workload of the issuer would act as the App.
		if strings.HasPrefix(b.ClientID, WAGClientIDPrefix) {
			return fmt.Errorf("%w: %q is an internal client of Studio, which no App can be bound to", ErrInvalidBinding, b.ClientID)
		}
		return issuer(false)
	case AppBindingCIMD:
		u, err := url.Parse(b.ClientID)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" {
			return fmt.Errorf("%w: a CIMD binding is an https client metadata URL without a fragment", ErrInvalidBinding)
		}
		return issuer(false)
	case AppBindingSPIFFE:
		if _, ok := tokenauth.ParseSPIFFEID(b.ClientID); !ok {
			return fmt.Errorf("%w: a SPIFFE binding is a workload SPIFFE ID, spiffe://trust-domain/path: a lower-case trust domain, then path segments of letters, digits, '.', '-' and '_' (no empty, '.' or '..' segment, percent-encoding, query or fragment)", ErrInvalidBinding)
		}
		return issuer(false)
	}
	return fmt.Errorf("%w: kind %q: use one of %s", ErrInvalidBinding, b.Kind, strings.Join(AppBindingKinds, ", "))
}

// ListAppBindings returns an App's bindings, oldest first.
func ListAppBindings(db *gorm.DB, appID uint) ([]AppTokenBinding, error) {
	var out []AppTokenBinding
	err := db.Where("app_id = ?", appID).Order("id").Find(&out).Error
	return out, err
}

// FindAppBinding returns the App bound to an identity (gorm.ErrRecordNotFound
// when none is).
func FindAppBinding(db *gorm.DB, kind string, issuerID uint, tenantID, value string) (*AppTokenBinding, error) {
	var b AppTokenBinding
	if err := db.Where("kind = ? AND issuer_id = ? AND tenant_id = ? AND client_id = ?", kind, issuerID, tenantID, value).
		First(&b).Error; err != nil {
		return nil, err
	}
	return &b, nil
}

// CreateAppBinding adds a binding (normalised first). An identity already
// bound, to this App or another, is ErrBindingTaken, as is a second
// token_client binding of one App.
func CreateAppBinding(db *gorm.DB, b *AppTokenBinding) error {
	if err := NormalizeAppBinding(b); err != nil {
		return err
	}
	if b.ApprovalStatus == "" {
		b.ApprovalStatus = TokenBindingApproved
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if _, err := FindAppBinding(tx, b.Kind, b.IssuerID, b.TenantID, b.ClientID); err == nil {
			return ErrBindingTaken
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if b.Kind == AppBindingTokenClient {
			if _, err := GetAppTokenBinding(tx, b.AppID); err == nil {
				return fmt.Errorf("%w: an App has one token client binding; change it on the App's token binding", ErrBindingTaken)
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if err := tx.Create(b).Error; err != nil {
			if IsUniqueViolation(err) {
				return ErrBindingTaken
			}
			return err
		}
		return nil
	})
}

// DeleteAppBinding deletes one binding of an App (gorm.ErrRecordNotFound
// when the App has no such binding).
func DeleteAppBinding(db *gorm.DB, appID, bindingID uint) error {
	res := db.Where("id = ? AND app_id = ?", bindingID, appID).Delete(&AppTokenBinding{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// prepareAppBindingIndexes runs before AutoMigrate: an App used to hold one
// binding (a unique index on app_id) and a binding had no kind (a unique
// index on issuer, tenant and client). AutoMigrate creates the new indexes
// but does not drop the old ones, so they go here (IF EXISTS: every start).
func prepareAppBindingIndexes(db *gorm.DB) error {
	for _, name := range []string{"idx_app_token_bindings_app_id", "idx_app_token_bindings_client"} {
		if err := db.Exec("DROP INDEX IF EXISTS " + name).Error; err != nil {
			return fmt.Errorf("dropping %s: %w", name, err)
		}
	}
	return nil
}

// ensureAppBindingIndexes keeps one token_client binding per App, which the
// token binding API and approvals rely on (after AutoMigrate).
func ensureAppBindingIndexes(db *gorm.DB) error {
	return db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_app_token_bindings_one_client ON app_token_bindings (app_id) WHERE kind = 'token_client'").Error
}

// OAuthClientAgentApp returns the Agent App a client of Studio's OAuth
// server is bound to (an approved oauth_client binding on an App of kind
// agent), with no relations loaded; gorm.ErrRecordNotFound when it has
// none. An ID-JAG token (AccessTokenGrantIDJAG) is valid for this App only.
// The App may be inactive or its agent suspended: the caller checks.
func OAuthClientAgentApp(db *gorm.DB, clientID string) (*App, error) {
	var app App
	err := db.Joins("JOIN app_token_bindings ON app_token_bindings.app_id = apps.id").
		Where("app_token_bindings.kind = ? AND app_token_bindings.client_id = ? AND app_token_bindings.approval_status = ?",
			AppBindingOAuthClient, clientID, TokenBindingApproved).
		Where("apps.kind = ?", AppKindAgent).
		First(&app).Error
	if err != nil {
		return nil, err
	}
	return &app, nil
}
