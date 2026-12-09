package services

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/modelmatch"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// REDACTED_VALUE is the value used to redact sensitive fields in API responses
// This matches the value used by secrets.FilterSensitiveFields() for consistency
const REDACTED_VALUE = "[redacted]"

// resolveMetadataSecrets resolves $SECRET/ and $ENV/ references in LLM Metadata string values.
// When preserveRef is true, references are preserved (for API responses); when false, they are
// resolved to actual values (for internal use by vendor drivers).
func resolveMetadataSecrets(metadata models.JSONMap, preserveRef bool) models.JSONMap {
	if metadata == nil {
		return nil
	}
	for key, val := range metadata {
		if strVal, ok := val.(string); ok {
			metadata[key] = secrets.GetValue(strVal, preserveRef)
		}
	}
	return metadata
}

// mergeMetadataPreservingRedacted returns the incoming metadata, except that any field
// whose incoming value is the redaction placeholder ("[redacted]") keeps the existing
// stored value. The edit UI receives secret metadata fields redacted (see
// redactMetadataSecrets in api/llm_handlers.go), so without this an unchanged secret —
// e.g. a Bedrock LLM's aws_secret_access_key — would be overwritten with the literal
// "[redacted]" on save. Fields absent from incoming are dropped (so e.g. an
// aws_session_token can be cleared); non-redacted fields overwrite as normal.
func mergeMetadataPreservingRedacted(existing, incoming models.JSONMap) models.JSONMap {
	if incoming == nil {
		return existing
	}
	merged := make(models.JSONMap, len(incoming))
	for k, v := range incoming {
		if str, ok := v.(string); ok && str == REDACTED_VALUE {
			// Preserve the real stored value; if there is none, drop the placeholder
			// rather than persisting "[redacted]" as a credential.
			if orig, has := existing[k]; has {
				merged[k] = orig
			}
			continue
		}
		merged[k] = v
	}
	return merged
}

func (s *Service) GetLLMByID(id uint) (*models.LLM, error) {
	llm := models.NewLLM()
	if err := llm.Get(s.DB, id); err != nil {
		return nil, err
	}

	llm.APIKey = secrets.GetValue(llm.APIKey, true) // preserve reference for API responses
	llm.APIEndpoint = secrets.GetValue(llm.APIEndpoint, true)
	llm.Metadata = resolveMetadataSecrets(llm.Metadata, true)
	return llm, nil
}

func (s *Service) CreateLLM(name, apiKey, apiEndpoint string, privacyScore int,
	shortDescription, longDescription, logoURL string,
	vendor models.Vendor, active bool, filters []*models.Filter,
	defaultModel string, allowedModels []string, monthlyBudget *float64,
	budgetStartDate *time.Time, dontLogBodies bool, metadata models.JSONMap,
	failover *models.LLMFailover, opts ...LLMOption) (*models.LLM, error) {
	llm := &models.LLM{
		Name:             name,
		APIKey:           apiKey,
		APIEndpoint:      apiEndpoint,
		PrivacyScore:     privacyScore,
		ShortDescription: shortDescription,
		LongDescription:  longDescription,
		LogoURL:          logoURL,
		Vendor:           vendor,
		Active:           active,
		Filters:          filters,
		DefaultModel:     defaultModel,
		AllowedModels:    allowedModels,
		MonthlyBudget:    monthlyBudget,
		BudgetStartDate:  budgetStartDate,
		Namespace:        "", // Default to global namespace
		DontLogBodies:    dontLogBodies,
		Metadata:         metadata,
	}
	if failover != nil {
		llm.Failover = *failover
	}
	if err := applyLLMOptions(llm, opts); err != nil {
		return nil, err
	}
	if err := validateLLMVendorConfig(llm, true, true); err != nil {
		return nil, err
	}
	if err := s.ValidateLLMFailover(llm, llm.Failover); err != nil {
		return nil, err
	}
	if err := models.CheckLLMRouteSlug(s.DB, llm.Name); err != nil {
		return nil, err
	}

	// Execute "before_create" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookBeforeCreate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			return nil, fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return nil, fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}

		// Use modified object if hooks modified it
		if hookResult.ModifiedObject != nil {
			if modified, ok := hookResult.ModifiedObject.(*models.LLM); ok {
				llm = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(llm, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	if err := s.EntitlementsService().GuardLLMCreate(s.DB, func(tx *gorm.DB) error { return llm.Create(tx) }); err != nil {
		return nil, err
	}

	// Auto-assign to Default catalogue if not in any catalogue (Community
	// Edition only; Enterprise leaves catalogue membership to the admin).
	if err := s.ensureLLMInDefaultCatalogue(llm); err != nil {
		// Log but don't fail - this is a convenience feature
		logger.Warn(fmt.Sprintf("Failed to add LLM to default catalogue: %v", err))
	}

	// Execute "after_create" hooks (for notifications, etc.)
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookAfterCreate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-create hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitLLMCreated(llm, llm.ID, 0)
	}

	return llm, nil
}

// CreateLLMWithNamespace creates a new LLM with namespace support
func (s *Service) CreateLLMWithNamespace(name, apiKey, apiEndpoint string, privacyScore int,
	shortDescription, longDescription, logoURL string,
	vendor models.Vendor, active bool, filters []*models.Filter,
	defaultModel string, allowedModels []string, monthlyBudget *float64,
	budgetStartDate *time.Time, namespace string, dontLogBodies bool, metadata models.JSONMap,
	failover *models.LLMFailover, opts ...LLMOption) (*models.LLM, error) {
	llm := &models.LLM{
		Name:             name,
		APIKey:           apiKey,
		APIEndpoint:      apiEndpoint,
		PrivacyScore:     privacyScore,
		ShortDescription: shortDescription,
		LongDescription:  longDescription,
		LogoURL:          logoURL,
		Vendor:           vendor,
		Active:           active,
		Filters:          filters,
		DefaultModel:     defaultModel,
		AllowedModels:    allowedModels,
		MonthlyBudget:    monthlyBudget,
		BudgetStartDate:  budgetStartDate,
		Namespace:        namespace,
		DontLogBodies:    dontLogBodies,
		Metadata:         metadata,
	}
	if failover != nil {
		llm.Failover = *failover
	}
	if err := applyLLMOptions(llm, opts); err != nil {
		return nil, err
	}
	if err := validateLLMVendorConfig(llm, true, true); err != nil {
		return nil, err
	}
	if err := s.ValidateLLMFailover(llm, llm.Failover); err != nil {
		return nil, err
	}
	if err := models.CheckLLMRouteSlug(s.DB, llm.Name); err != nil {
		return nil, err
	}

	// Execute "before_create" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookBeforeCreate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			return nil, fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return nil, fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}

		// Use modified object if hooks modified it
		if hookResult.ModifiedObject != nil {
			if modified, ok := hookResult.ModifiedObject.(*models.LLM); ok {
				llm = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(llm, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	if err := s.EntitlementsService().GuardLLMCreate(s.DB, func(tx *gorm.DB) error { return llm.Create(tx) }); err != nil {
		return nil, err
	}

	// Auto-assign to Default catalogue if not in any catalogue (Community
	// Edition only; Enterprise leaves catalogue membership to the admin).
	if err := s.ensureLLMInDefaultCatalogue(llm); err != nil {
		// Log but don't fail - this is a convenience feature
		logger.Warn(fmt.Sprintf("Failed to add LLM to default catalogue: %v", err))
	}

	// Execute "after_create" hooks (for notifications, etc.)
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookAfterCreate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-create hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitLLMCreated(llm, llm.ID, 0)
	}

	return llm, nil
}

func (s *Service) UpdateLLM(id uint, name, apiKey, apiEndpoint string,
	privacyScore int, shortDescription, longDescription, logoURL string,
	vendor models.Vendor, active bool, filters []*models.Filter,
	defaultModel string, allowedModels []string, monthlyBudget *float64,
	budgetStartDate *time.Time, namespace string, dontLogBodies bool, metadata models.JSONMap,
	failover *models.LLMFailover, opts ...LLMOption) (*models.LLM, error) {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return nil, err
	}

	// Embedders linked to this LLM take its vendor and privacy score; a
	// change that would break the datasources embedding through it is
	// refused.
	if err := s.CheckLLMUpdateForEmbedders(llm, vendor, privacyScore, namespace); err != nil {
		return nil, err
	}

	if models.LLMRouteSlug(name) != models.LLMRouteSlug(llm.Name) {
		if err := models.CheckLLMRouteSlug(s.DB, name); err != nil {
			return nil, err
		}
	}
	// A Vertex LLM's stored endpoint and key are re-checked only when they
	// change (or the LLM becomes a Vertex LLM).
	becomesVertex := llm.Vendor != vendor
	endpointChanged := becomesVertex || llm.APIEndpoint != apiEndpoint
	keyChanged := becomesVertex || apiKey != "[redacted]"
	before := *llm
	llm.Name = name
	// Smart API key update logic
	if apiKey == "[redacted]" {
		// Don't update API key if it's the redacted placeholder
	} else if apiKey == "" {
		// Clear API key if empty string is provided
		llm.APIKey = ""
	} else {
		// Update to new API key value
		llm.APIKey = apiKey
	}
	llm.APIEndpoint = apiEndpoint
	llm.PrivacyScore = privacyScore
	llm.ShortDescription = shortDescription
	llm.LongDescription = longDescription
	llm.LogoURL = logoURL
	llm.Vendor = vendor
	llm.Active = active
	llm.Filters = filters
	llm.DefaultModel = defaultModel
	llm.AllowedModels = allowedModels
	llm.MonthlyBudget = monthlyBudget
	llm.BudgetStartDate = budgetStartDate
	llm.Namespace = namespace
	llm.DontLogBodies = dontLogBodies
	if metadata != nil {
		llm.Metadata = mergeMetadataPreservingRedacted(llm.Metadata, metadata)
	}
	// nil clears the waterfall. PATCH callers restore the stored value into
	// the pointer when the key is absent, so nil here always means an
	// explicit null.
	llm.Failover = models.LLMFailover{}
	if failover != nil {
		llm.Failover = *failover
	}
	// New hosts clear "Allow internal host" (C-M6); an administrator's
	// WithAllowInternalHost below sets it again.
	ClearAllowInternalHostIfRetargeted(&before, llm)
	if err := applyLLMOptions(llm, opts); err != nil {
		return nil, err
	}
	if err := validateLLMVendorConfig(llm, endpointChanged, keyChanged); err != nil {
		return nil, err
	}
	if err := s.ValidateLLMFailover(llm, llm.Failover); err != nil {
		return nil, err
	}

	// Execute "before_update" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookBeforeUpdate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			return nil, fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return nil, fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}

		// Use modified object if hooks modified it
		if hookResult.ModifiedObject != nil {
			if modified, ok := hookResult.ModifiedObject.(*models.LLM); ok {
				llm = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(llm, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	if err := llm.Update(s.DB); err != nil {
		return nil, err
	}

	// Execute "after_update" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookAfterUpdate,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-update hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitLLMUpdated(llm, llm.ID, 0)
	}

	return llm, nil
}

// Add some helper functions for managing allowed models
func (s *Service) AddAllowedModel(id uint, modelPattern string) error {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return err
	}

	// Check if pattern is valid regex
	if _, err := regexp.Compile(modelPattern); err != nil {
		return fmt.Errorf("invalid model pattern: %w", err)
	}

	// Check for duplicates
	for _, existing := range llm.AllowedModels {
		if existing == modelPattern {
			return nil // Pattern already exists
		}
	}

	llm.AllowedModels = append(llm.AllowedModels, modelPattern)
	return llm.Update(s.DB)
}

func (s *Service) RemoveAllowedModel(id uint, modelPattern string) error {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return err
	}

	// Filter out the pattern
	newPatterns := make([]string, 0)
	for _, pattern := range llm.AllowedModels {
		if pattern != modelPattern {
			newPatterns = append(newPatterns, pattern)
		}
	}

	llm.AllowedModels = newPatterns
	return llm.Update(s.DB)
}

func (s *Service) ClearAllowedModels(id uint) error {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return err
	}

	llm.AllowedModels = []string{}
	return llm.Update(s.DB)
}

func (s *Service) GetAllowedModels(id uint) ([]string, error) {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return nil, err
	}

	return llm.AllowedModels, nil
}

// Add a validation helper
func (s *Service) IsModelAllowed(id uint, modelName string) (bool, error) {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return false, err
	}

	return modelmatch.AllowedStrict(llm.AllowedModels, modelName)
}

// UpdateLLMMetadata updates only the metadata field of an LLM.
// Used by the API to persist vendor-specific configuration (e.g., AWS credentials for Bedrock).
func (s *Service) UpdateLLMMetadata(id uint, metadata models.JSONMap) error {
	// Update through a loaded model so the LLM's AfterSave hook runs and the
	// secret reference index follows any $SECRET/ values in the metadata.
	var llm models.LLM
	if err := s.DB.Select("id").First(&llm, id).Error; err != nil {
		return err
	}
	// A column update runs no struct hook: the credentials are put in their
	// stored form here (encrypted at rest, see models/llm_credentials.go).
	stored, err := models.EncryptLLMMetadata(id, metadata)
	if err != nil {
		return err
	}
	return s.DB.Model(&llm).Update("metadata", stored).Error
}

// The following functions remain unchanged
func (s *Service) DeleteLLM(id uint) error {
	return s.deleteLLM(id, true)
}

// DeleteLLMWithoutEvent is DeleteLLM without the system.llm.deleted event,
// for a caller that emits it itself (DELETE /llms/by-external-id/...,
// whose event carries the external_id).
func (s *Service) DeleteLLMWithoutEvent(id uint) error {
	return s.deleteLLM(id, false)
}

func (s *Service) deleteLLM(id uint, emit bool) error {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return err
	}

	// A deleted LLM would leave dangling rungs in other waterfalls; the proxy
	// skips those at request time, but the admin should fix the config rather
	// than discover a silent hole in their failover.
	if referrers, err := s.LLMsReferencingAsFailoverTarget(id); err != nil {
		return err
	} else if len(referrers) > 0 {
		return &LLMFailoverValidationError{Index: -1, Field: "targets",
			Detail: fmt.Sprintf("LLM %q is a failover target of: %v; remove it from those waterfalls first", llm.Name, referrers)}
	}

	// Embedders linked to the LLM would lose their connection.
	if err := s.CheckLLMDeleteForEmbedders(id); err != nil {
		return err
	}

	// Execute "before_delete" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookBeforeDelete,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			return fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}
	}

	if err := llm.Delete(s.DB); err != nil {
		return err
	}

	// Execute "after_delete" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeLLM,
			HookAfterDelete,
			llm,
			0, // No user context in this method
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-delete hooks failed: %v", err))
		}
	}

	// Emit system event
	if emit && s.SystemEvents != nil {
		s.SystemEvents.EmitLLMDeleted(id, 0)
	}

	return nil
}

func (s *Service) GetLLMByName(name string) (*models.LLM, error) {
	llm := models.NewLLM()
	if err := llm.GetByName(s.DB, name); err != nil {
		return nil, err
	}

	llm.APIKey = secrets.GetValue(llm.APIKey, false) // false to resolve the actual value
	llm.APIEndpoint = secrets.GetValue(llm.APIEndpoint, false)
	return llm, nil
}

func (s *Service) GetAllLLMs(pageSize int, pageNumber int, all bool, opts ...ListOptions) (models.LLMs, int64, int, error) {
	var llms models.LLMs
	totalCount, totalPages, err := llms.GetAll(s.DB, pageSize, pageNumber, all,
		firstListOptions(opts).Scopes("name", "short_description", "vendor")...)
	if err != nil {
		return nil, 0, 0, err
	}
	return llms, totalCount, totalPages, nil
}

func (s *Service) GetActiveLLMs() ([]models.LLM, error) {
	llms := models.LLMs{}
	if err := llms.GetActiveLLMs(s.DB); err != nil {
		return nil, err
	}

	for i := range llms {
		llms[i].APIKey = secrets.GetValue(llms[i].APIKey, false) // false to resolve the actual value
		llms[i].APIEndpoint = secrets.GetValue(llms[i].APIEndpoint, false)
		llms[i].Metadata = resolveMetadataSecrets(llms[i].Metadata, false)
	}

	return []models.LLM(llms), nil
}

func (s *Service) GetLLMsByNameStub(name string) (models.LLMs, error) {
	llms := models.LLMs{}
	if err := llms.GetByNameStub(s.DB, name); err != nil {
		return nil, err
	}
	return llms, nil
}

// GetLLMsInNamespace returns LLMs in a specific namespace (including global)
func (s *Service) GetLLMsInNamespace(namespace string) ([]models.LLM, error) {
	llms := models.LLMs{}

	query := s.DB.Preload("Filters").Preload("Plugins")
	if namespace == "" {
		// Global namespace - only global LLMs
		query = query.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		query = query.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := query.Find(&llms).Error; err != nil {
		return nil, err
	}

	for i := range llms {
		llms[i].APIKey = secrets.GetValue(llms[i].APIKey, false)
		llms[i].APIEndpoint = secrets.GetValue(llms[i].APIEndpoint, false)
		llms[i].Metadata = resolveMetadataSecrets(llms[i].Metadata, false)
	}

	return []models.LLM(llms), nil
}

// GetActiveLLMsInNamespace returns active LLMs in a specific namespace (including global)
func (s *Service) GetActiveLLMsInNamespace(namespace string) ([]models.LLM, error) {
	llms := models.LLMs{}

	query := s.DB.Preload("Filters").Preload("Plugins").Where("active = ?", true)
	if namespace == "" {
		// Global namespace - only global LLMs
		query = query.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		query = query.Where("(namespace = '' OR namespace = ?)", namespace)
	}

	if err := query.Find(&llms).Error; err != nil {
		return nil, err
	}

	for i := range llms {
		llms[i].APIKey = secrets.GetValue(llms[i].APIKey, false)
		llms[i].APIEndpoint = secrets.GetValue(llms[i].APIEndpoint, false)
		llms[i].Metadata = resolveMetadataSecrets(llms[i].Metadata, false)
	}

	return []models.LLM(llms), nil
}

func (s *Service) GetLLMsByMaxPrivacyScore(score int) (models.LLMs, error) {
	llms := models.LLMs{}
	if err := llms.GetByMaxPrivacyScore(s.DB, score); err != nil {
		return nil, err
	}
	return llms, nil
}

func (s *Service) GetLLMsByMinPrivacyScore(score int) (models.LLMs, error) {
	llms := models.LLMs{}
	if err := llms.GetByMinPrivacyScore(s.DB, score); err != nil {
		return nil, err
	}
	return llms, nil
}

func (s *Service) GetLLMsByPrivacyScoreRange(min, max int) (models.LLMs, error) {
	llms := models.LLMs{}
	if err := llms.GetByPrivacyScoreRange(s.DB, min, max); err != nil {
		return nil, err
	}
	return llms, nil
}

// ensureLLMInDefaultCatalogue adds an LLM to the Default catalogue if it's not in any catalogue
//
// Community Edition only. In Enterprise builds catalogues are the access
// control, so a new LLM stays out of every catalogue until an administrator
// grants it; see autoAddToDefaultCatalogue.
func (s *Service) ensureLLMInDefaultCatalogue(llm *models.LLM) error {
	if !autoAddToDefaultCatalogue() {
		return nil
	}

	// Check if LLM is in any catalogue
	count := s.DB.Model(llm).Association("Catalogues").Count()

	if count == 0 {
		// Get or create default catalogue
		defaultCatalogue, err := models.GetOrCreateDefaultCatalogue(s.DB)
		if err != nil {
			return fmt.Errorf("failed to get default catalogue: %w", err)
		}

		// Add LLM to default catalogue
		if err := s.DB.Model(defaultCatalogue).Association("LLMs").Append(llm); err != nil {
			return fmt.Errorf("failed to add LLM to default catalogue: %w", err)
		}

		logger.Infof("Auto-assigned LLM '%s' (ID: %d) to Default catalogue", llm.Name, llm.ID)
	}

	return nil
}
