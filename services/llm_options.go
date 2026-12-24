package services

import (
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/modelmatch"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// LLMOption sets an LLM attribute that CreateLLM, CreateLLMWithNamespace and
// UpdateLLM take outside their positional parameters. It runs before
// validation and the before-* object hooks; an error aborts the call. On
// UpdateLLM an attribute without an option keeps its stored value.
type LLMOption func(*models.LLM) error

// WithVendorWorkspaceID pins the vendor workspace the gateway calls the LLM
// in ("" removes the pin).
func WithVendorWorkspaceID(id string) LLMOption {
	return func(l *models.LLM) error {
		if err := models.ValidateVendorWorkspaceID(id); err != nil {
			return &LLMValidationError{Err: err}
		}
		l.VendorWorkspaceID = id
		return nil
	}
}

// WithLLMBudgetPeriod sets the LLM's budget period (budget.PeriodKind; ""
// unsets it, which is monthly).
func WithLLMBudgetPeriod(period string) LLMOption {
	return func(l *models.LLM) error {
		kind, err := budget.ParsePeriodKind(period)
		if err != nil {
			return &LLMValidationError{Err: err}
		}
		l.BudgetPeriod = string(kind)
		return nil
	}
}

// WithPriceMultipliers sets the LLM's per-tier price multiplier overrides
// (nil or empty removes them).
func WithPriceMultipliers(m models.LLMPriceMultipliers) LLMOption {
	return func(l *models.LLM) error {
		if err := m.Validate(); err != nil {
			return &LLMValidationError{Err: err}
		}
		if len(m) == 0 {
			m = nil
		}
		l.PriceMultipliers = m
		return nil
	}
}

// WithLLMTracing sets the LLM's agent tracing content mode cap ("" for no
// cap) and whether traceparent propagation to its upstream is switched off.
func WithLLMTracing(contentModeMax string, propagationOptOut bool) LLMOption {
	return func(l *models.LLM) error {
		if err := models.ValidateTracingContentMode("tracing_content_mode_max", contentModeMax); err != nil {
			return &LLMValidationError{Err: err}
		}
		l.TracingContentModeMax = contentModeMax
		l.TracingPropagationOptOut = propagationOptOut
		return nil
	}
}

// WithIdentityRequirements sets the LLM's identity requirements (TAS-123);
// nil keeps them.
func WithIdentityRequirements(r *models.IdentityRequirements) LLMOption {
	return func(l *models.LLM) error {
		if r == nil {
			return nil
		}
		if err := r.ValidateIdentityRequirements(); err != nil {
			return &LLMValidationError{Err: err}
		}
		l.IdentityRequirements = models.NormalizeIdentityRequirements(*r)
		return nil
	}
}

// WithVendorEndUserID sets whether the gateway puts a keyed hash of the
// request's subject in the vendor's end-user field (models.LLM.VendorEndUserID).
func WithVendorEndUserID(on bool) LLMOption {
	return func(l *models.LLM) error {
		l.VendorEndUserID = on
		return nil
	}
}

// WithAllowInternalHost sets the LLM's "Allow internal host" switch: its
// own endpoint may be an internal address (netguard.ExemptionFor). The API
// lets only an administrator change it.
func WithAllowInternalHost(allow bool) LLMOption {
	return func(l *models.LLM) error {
		l.AllowInternalHost = allow
		return nil
	}
}

// WithSelectableModels sets the Bedrock model ids a client may pick on the
// Anthropic Messages bridge. Entries are trimmed and deduplicated; an empty
// list removes them. It refuses a list on a vendor other than Bedrock or an
// entry the LLM's allowed models refuse, so the bridge never offers a model
// it would deny. The vendor and allowed models are positional parameters of
// CreateLLM, CreateLLMWithNamespace and UpdateLLM, which set them on the LLM
// before applyLLMOptions runs any option, so the check sees the values being
// saved whatever order the options are passed in. No option sets either.
func WithSelectableModels(ids []string) LLMOption {
	return func(l *models.LLM) error {
		out := normalizeSelectableModels(ids)
		if len(out) > 0 && l.Vendor != models.BEDROCK {
			return &LLMValidationError{Err: fmt.Errorf("selectable_models is only supported for Bedrock LLMs, not %q", l.Vendor)}
		}
		for _, id := range out {
			ok, err := modelmatch.AllowedStrict(l.AllowedModels, id)
			if err != nil {
				return &LLMValidationError{Err: fmt.Errorf("selectable_models: %w", err)}
			}
			if !ok {
				return &LLMValidationError{Err: fmt.Errorf("selectable model %q is not allowed by allowed_models", id)}
			}
		}
		l.SelectableModels = out
		return nil
	}
}

// normalizeSelectableModels is a selectable models list as it is stored:
// entries trimmed, empty ones and repeats dropped, nil when none remain.
func normalizeSelectableModels(ids []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// LLMValidationError is an LLM attribute the caller got wrong (a 400).
type LLMValidationError struct{ Err error }

func (e *LLMValidationError) Error() string { return e.Err.Error() }
func (e *LLMValidationError) Unwrap() error { return e.Err }

func applyLLMOptions(l *models.LLM, opts []LLMOption) error {
	for _, opt := range opts {
		if err := opt(l); err != nil {
			return err
		}
	}
	return nil
}

// WithWorkspace creates the LLM in the Workspace (the API's landing rule
// decides which). Creation only: an update never moves an object (.42).
func WithWorkspace(workspaceID uint) LLMOption {
	return func(l *models.LLM) error {
		if l.ID == 0 {
			l.WorkspaceID = workspaceID
		}
		return nil
	}
}

// WithExternalRef sets the LLM's external_id and managed_by (TAS-49). An
// empty value leaves the stored one alone; setting an external_id on an LLM
// that has none is the adoption of an existing LLM, and changing a set one
// is refused by the model (models.ErrExternalIDImmutable).
func WithExternalRef(ref models.ExternalRef) LLMOption {
	return func(l *models.LLM) error {
		if err := ref.Validate(); err != nil {
			return err
		}
		if ref.ExternalID != "" {
			l.ExternalID = ref.ExternalID
		}
		if ref.ManagedBy != "" {
			l.ManagedBy = ref.ManagedBy
		}
		return nil
	}
}
