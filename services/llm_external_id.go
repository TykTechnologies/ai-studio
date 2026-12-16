package services

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// llmSpec is an LLM's operator-owned attributes: those of its create input
// (POST /llms), normalised so a stored LLM and a desired one compare equal
// when an apply would change nothing. Server-owned fields are not in it:
// the slug (derived from the name), plugins (their own endpoints), the
// resource signing keys, the Workspace (fixed at create) and timestamps.
// The API key is compared by a digest of its stored form (decrypted, or the
// $SECRET/ or $ENV/ reference), so the view never holds it.
type llmSpec struct {
	Name                     string                     `json:"name"`
	APIKeyDigest             string                     `json:"api_key_digest"`
	APIEndpoint              string                     `json:"api_endpoint"`
	PrivacyScore             int                        `json:"privacy_score"`
	ShortDescription         string                     `json:"short_description"`
	LongDescription          string                     `json:"long_description"`
	LogoURL                  string                     `json:"logo_url"`
	Vendor                   models.Vendor              `json:"vendor"`
	Active                   bool                       `json:"active"`
	FilterIDs                []uint                     `json:"filters"` // in chain order
	DefaultModel             string                     `json:"default_model"`
	AllowedModels            []string                   `json:"allowed_models"`
	SelectableModels         []string                   `json:"selectable_models"`
	MonthlyBudget            *float64                   `json:"monthly_budget"`
	BudgetStartDate          string                     `json:"budget_start_date"`
	BudgetPeriod             string                     `json:"budget_period"`
	Namespace                string                     `json:"namespace"`
	DontLogBodies            bool                       `json:"dont_log_bodies"`
	Metadata                 models.JSONMap             `json:"metadata"`
	Failover                 models.LLMFailover         `json:"failover"`
	VendorWorkspaceID        string                     `json:"vendor_workspace_id"`
	PriceMultipliers         models.LLMPriceMultipliers `json:"price_multipliers"`
	TracingContentModeMax    string                     `json:"tracing_content_mode_max"`
	TracingPropagationOptOut bool                       `json:"tracing_propagation_opt_out"`
	VendorEndUserID          bool                       `json:"vendor_end_user_id"`
	AllowInternalHost        bool                       `json:"allow_internal_host"`
	// IdentityRequirements is nil when there are none, so an LLM without
	// them keeps the view it had before they existed.
	IdentityRequirements *models.IdentityRequirements `json:"identity_requirements,omitempty"`
}

// digestOf is a hex SHA-256 of v, for comparing a credential without
// holding it.
func digestOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func llmSpecOf(l *models.LLM) llmSpec {
	sp := llmSpec{
		Name: l.Name, APIKeyDigest: digestOf(l.APIKey), APIEndpoint: l.APIEndpoint, PrivacyScore: l.PrivacyScore,
		ShortDescription: l.ShortDescription, LongDescription: l.LongDescription, LogoURL: l.LogoURL,
		Vendor: l.Vendor, Active: l.Active, DefaultModel: l.DefaultModel, AllowedModels: l.AllowedModels,
		MonthlyBudget: l.MonthlyBudget, BudgetPeriod: l.BudgetPeriod, Namespace: l.Namespace, DontLogBodies: l.DontLogBodies,
		Metadata: l.Metadata, Failover: l.Failover, VendorWorkspaceID: l.VendorWorkspaceID,
		PriceMultipliers: l.PriceMultipliers, TracingContentModeMax: l.TracingContentModeMax,
		TracingPropagationOptOut: l.TracingPropagationOptOut, AllowInternalHost: l.AllowInternalHost,
		VendorEndUserID: l.VendorEndUserID, FilterIDs: []uint{},
	}
	if !l.IsZeroIdentityRequirements() {
		r := models.NormalizeIdentityRequirements(l.IdentityRequirements)
		sp.IdentityRequirements = &r
	}
	for _, f := range l.Filters {
		if f != nil {
			sp.FilterIDs = append(sp.FilterIDs, f.ID)
		}
	}
	if sp.AllowedModels == nil {
		sp.AllowedModels = []string{}
	}
	// As WithSelectableModels stores them.
	sp.SelectableModels = normalizeSelectableModels(l.SelectableModels)
	if sp.SelectableModels == nil {
		sp.SelectableModels = []string{}
	}
	if sp.Metadata == nil {
		sp.Metadata = models.JSONMap{}
	}
	if sp.PriceMultipliers == nil {
		sp.PriceMultipliers = models.LLMPriceMultipliers{}
	}
	if l.BudgetStartDate != nil {
		sp.BudgetStartDate = l.BudgetStartDate.UTC().Format(time.RFC3339Nano)
	}
	return sp
}

// llmOptionsOf are the LLMOptions that carry desired's optional
// attributes into the create and update paths.
func llmOptionsOf(desired *models.LLM) []LLMOption {
	return []LLMOption{
		WithVendorWorkspaceID(desired.VendorWorkspaceID),
		WithLLMBudgetPeriod(desired.BudgetPeriod),
		WithPriceMultipliers(desired.PriceMultipliers),
		WithLLMTracing(desired.TracingContentModeMax, desired.TracingPropagationOptOut),
		WithVendorEndUserID(desired.VendorEndUserID),
		WithIdentityRequirements(&desired.IdentityRequirements),
		WithAllowInternalHost(desired.AllowInternalHost),
		WithSelectableModels(desired.SelectableModels),
		WithExternalRef(desired.ExternalRef),
	}
}

// LLMApplyAdapter wires LLMs to Apply (PUT /llms/by-external-id/...). Its
// Create and Update are the existing CreateLLMWithNamespace and UpdateLLM,
// so validation, plugin hooks, credential encryption, the licence limit,
// the Default catalogue and the system.llm.* events stay those of POST and
// PATCH. Apply is a full replace: an attribute desired leaves empty resets
// to its default (metadata and the failover waterfall included).
//
// desired is built by the API from the create input: Filters holds the
// filter ids in chain order, WorkspaceID the Workspace a create lands in.
func (s *Service) LLMApplyAdapter() ApplyAdapter[models.LLM] {
	return ApplyAdapter[models.LLM]{
		Kind: ExternalKindLLM,
		Load: func(db *gorm.DB, id uint) (*models.LLM, error) {
			l := models.NewLLM()
			if err := l.Get(db, id); err != nil {
				return nil, err
			}
			return l, nil
		},
		Owned: func(l *models.LLM) any { return llmSpecOf(l) },
		Create: func(_ *gorm.DB, d *models.LLM) (*models.LLM, error) {
			failover := d.Failover
			l, err := s.CreateLLMWithNamespace(d.Name, d.APIKey, d.APIEndpoint, d.PrivacyScore,
				d.ShortDescription, d.LongDescription, d.LogoURL, d.Vendor, d.Active, d.Filters,
				d.DefaultModel, d.AllowedModels, d.MonthlyBudget, d.BudgetStartDate, d.Namespace,
				d.DontLogBodies, d.Metadata, &failover,
				append(llmOptionsOf(d), WithWorkspace(d.WorkspaceID))...)
			if err != nil {
				return nil, err
			}
			// The create path returns the filters as the ids it was given;
			// the result is the LLM as stored, as GET answers it.
			return s.GetLLMByID(l.ID)
		},
		Update: func(_ *gorm.DB, stored, d *models.LLM) (*models.LLM, error) {
			// A nil metadata would keep the stored map; apply replaces it.
			metadata := d.Metadata
			if metadata == nil {
				metadata = models.JSONMap{}
			}
			failover := d.Failover
			if _, err := s.UpdateLLM(stored.ID, d.Name, d.APIKey, d.APIEndpoint, d.PrivacyScore,
				d.ShortDescription, d.LongDescription, d.LogoURL, d.Vendor, d.Active, d.Filters,
				d.DefaultModel, d.AllowedModels, d.MonthlyBudget, d.BudgetStartDate, d.Namespace,
				d.DontLogBodies, metadata, &failover, llmOptionsOf(d)...); err != nil {
				return nil, err
			}
			return s.GetLLMByID(stored.ID)
		},
	}
}
