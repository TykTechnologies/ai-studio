// internal/database/repository.go
package database

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Repository provides database operations
type Repository struct {
	db *gorm.DB
}

// NewRepository creates a new repository instance
func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// LLM repository methods

// CreateLLM creates a new LLM
func (r *Repository) CreateLLM(llm *LLM) error {
	return r.db.Create(llm).Error
}

// GetLLM retrieves an LLM by ID
func (r *Repository) GetLLM(id uint) (*LLM, error) {
	var llm LLM
	err := r.db.Preload("Apps").Preload("Filters").First(&llm, id).Error
	if err != nil {
		return nil, err
	}
	if err := OrderLLMFilters(r.db, &llm); err != nil {
		return nil, err
	}
	return &llm, nil
}

// GetLLMBySlug retrieves an LLM by slug
func (r *Repository) GetLLMBySlug(slug string) (*LLM, error) {
	var llm LLM
	err := r.db.Preload("Apps").Preload("Filters").Where("slug = ? AND is_active = ?", slug, true).First(&llm).Error
	if err != nil {
		return nil, err
	}
	if err := OrderLLMFilters(r.db, &llm); err != nil {
		return nil, err
	}
	return &llm, nil
}

// ListLLMs retrieves LLMs with pagination and filtering
func (r *Repository) ListLLMs(page, limit int, vendor string, isActive bool) ([]LLM, int64, error) {
	var llms []LLM
	var total int64

	query := r.db.Model(&LLM{})
	
	if vendor != "" {
		query = query.Where("vendor = ?", vendor)
	}
	query = query.Where("is_active = ?", isActive)
	
	// Get total count
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// Get paginated results
	offset := (page - 1) * limit
	err := query.Offset(offset).Limit(limit).Preload("Apps").Preload("Filters").Find(&llms).Error
	if err == nil {
		err = OrderLLMFilterList(r.db, llms)
	}

	return llms, total, err
}

// UpdateLLM updates an existing LLM
func (r *Repository) UpdateLLM(llm *LLM) error {
	return r.db.Save(llm).Error
}

// DeleteLLM soft deletes an LLM
func (r *Repository) DeleteLLM(id uint) error {
	return r.db.Delete(&LLM{}, id).Error
}

// GetActiveLLMs retrieves all active LLMs
func (r *Repository) GetActiveLLMs() ([]LLM, error) {
	var llms []LLM
	err := r.db.Where("is_active = ?", true).Preload("Filters").Find(&llms).Error
	if err == nil {
		err = OrderLLMFilterList(r.db, llms)
	}
	return llms, err
}

// App repository methods

// CreateApp creates a new app
func (r *Repository) CreateApp(app *App) error {
	return r.db.Create(app).Error
}

// GetApp retrieves an app by ID
func (r *Repository) GetApp(id uint) (*App, error) {
	var app App
	err := r.db.Preload("Credentials").Preload("Tokens").Preload("LLMs").First(&app, id).Error
	if err != nil {
		return nil, err
	}
	return &app, nil
}

// GetAppGrants reads only an App's ID, IsActive and PluginResourcesJSON.
func (r *Repository) GetAppGrants(id uint) (*App, error) {
	var app App
	if err := r.db.Select("id", "is_active", "plugin_resources_json").First(&app, id).Error; err != nil {
		return nil, err
	}
	return &app, nil
}

// ListApps retrieves apps with pagination
func (r *Repository) ListApps(page, limit int, isActive bool) ([]App, int64, error) {
	var apps []App
	var total int64

	query := r.db.Model(&App{}).Where("is_active = ?", isActive)
	
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * limit
	err := query.Offset(offset).Limit(limit).Preload("Credentials").Preload("LLMs").Find(&apps).Error
	
	return apps, total, err
}

// UpdateApp updates an existing app
func (r *Repository) UpdateApp(app *App) error {
	// The capability belongs to the control plane, which may have changed it
	// since app was read.
	return r.db.Omit("CurrentGuardrailCapability").Save(app).Error
}

// DeleteApp soft deletes an app
func (r *Repository) DeleteApp(id uint) error {
	return r.db.Delete(&App{}, id).Error
}

// Credential repository methods

// CreateCredential creates a new credential
func (r *Repository) CreateCredential(cred *Credential) error {
	return r.db.Create(cred).Error
}

// GetCredentialBySecret retrieves credential by secret hash
func (r *Repository) GetCredentialBySecret(secretHash string) (*Credential, error) {
	var cred Credential
	err := r.db.Where("secret_hash = ? AND is_active = ?", secretHash, true).
		Preload("App").First(&cred).Error
	if err != nil {
		return nil, err
	}
	return &cred, nil
}

// GetCredentialByKeyID retrieves credential by key ID
func (r *Repository) GetCredentialByKeyID(keyID string) (*Credential, error) {
	var cred Credential
	err := r.db.Where("key_id = ? AND is_active = ?", keyID, true).
		Preload("App").First(&cred).Error
	if err != nil {
		return nil, err
	}
	return &cred, nil
}

// ListCredentials retrieves credentials for an app
func (r *Repository) ListCredentials(appID uint) ([]Credential, error) {
	var creds []Credential
	err := r.db.Where("app_id = ? AND is_active = ?", appID, true).Find(&creds).Error
	return creds, err
}

// UpdateCredential updates a credential's last used time
func (r *Repository) UpdateCredentialLastUsed(id uint) error {
	return r.db.Model(&Credential{}).Where("id = ?", id).Update("last_used_at", time.Now()).Error
}

// DeleteCredential soft deletes a credential
func (r *Repository) DeleteCredential(id uint) error {
	return r.db.Delete(&Credential{}, id).Error
}

// APIToken repository methods

// CreateAPIToken creates a new API token. The token in token.Token is
// hashed, not stored (APIToken.BeforeCreate); on return token.Token holds
// its redacted reference.
func (r *Repository) CreateAPIToken(token *APIToken) error {
	return r.db.Create(token).Error
}

// GetAPIToken retrieves an API token by token value (looked up by its hash)
func (r *Repository) GetAPIToken(token string) (*APIToken, error) {
	query, _, err := APITokenByValue(r.db, token)
	if err != nil {
		return nil, err
	}
	var apiToken APIToken
	err = query.Where("is_active = ?", true).
		Preload("App").First(&apiToken).Error
	if err != nil {
		return nil, err
	}
	return &apiToken, nil
}

// ListAPITokens retrieves API tokens for an app
func (r *Repository) ListAPITokens(appID uint) ([]APIToken, error) {
	var tokens []APIToken
	err := r.db.Where("app_id = ? AND is_active = ?", appID, true).Find(&tokens).Error
	return tokens, err
}

// UpdateAPITokenLastUsed updates token's last used time
func (r *Repository) UpdateAPITokenLastUsed(id uint) error {
	return r.db.Model(&APIToken{}).Where("id = ?", id).Update("last_used_at", time.Now()).Error
}

// RevokeAPIToken deactivates an API token
func (r *Repository) RevokeAPIToken(token string) error {
	query, _, err := APITokenByValue(r.db, token)
	if err != nil {
		return err
	}
	return query.Model(&APIToken{}).Update("is_active", false).Error
}

// BudgetUsage repository methods
// Note: Budgets are enforced at the APP level, not per-LLM.
// The unique constraint is on (AppID, PeriodStart, PeriodEnd) only.
// LLMID parameter is accepted for backwards compatibility but ignored for lookup.

// GetOrCreateBudgetUsage gets or creates budget usage record for a period.
// The llmID parameter is ignored - budget tracking is per-app only.
func (r *Repository) GetOrCreateBudgetUsage(appID uint, llmID *uint, periodStart, periodEnd time.Time) (*BudgetUsage, error) {
	var usage BudgetUsage

	// Find or create by app_id + period only (ignoring llmID for uniqueness)
	err := r.db.Where(BudgetUsage{
		AppID:       appID,
		PeriodStart: periodStart,
		PeriodEnd:   periodEnd,
	}).FirstOrCreate(&usage).Error

	return &usage, err
}

// UpdateBudgetUsage updates budget usage statistics
func (r *Repository) UpdateBudgetUsage(id uint, tokensUsed int64, requestsCount int, totalCost float64, promptTokens, completionTokens int64) error {
	return r.db.Model(&BudgetUsage{}).Where("id = ?", id).Updates(map[string]interface{}{
		"tokens_used":       gorm.Expr("tokens_used + ?", tokensUsed),
		"requests_count":    gorm.Expr("requests_count + ?", requestsCount),
		"total_cost":        gorm.Expr("total_cost + ?", totalCost),
		"prompt_tokens":     gorm.Expr("prompt_tokens + ?", promptTokens),
		"completion_tokens": gorm.Expr("completion_tokens + ?", completionTokens),
		"updated_at":        time.Now(),
	}).Error
}

// GetBudgetUsage retrieves budget usage for an app and period.
// The llmID parameter is ignored - budget tracking is per-app only.
func (r *Repository) GetBudgetUsage(appID uint, llmID *uint, periodStart, periodEnd time.Time) (*BudgetUsage, error) {
	var usage BudgetUsage
	// Query by app_id + period only (ignoring llmID)
	err := r.db.Where("app_id = ? AND period_start = ? AND period_end = ?", appID, periodStart, periodEnd).First(&usage).Error
	if err != nil {
		return nil, err
	}
	return &usage, nil
}

// AnalyticsEvent repository methods

// CreateAnalyticsEvent creates a new analytics event
func (r *Repository) CreateAnalyticsEvent(event *AnalyticsEvent) error {
	return r.db.Create(event).Error
}

// CreateAnalyticsEventsBatch creates analytics events in batch
func (r *Repository) CreateAnalyticsEventsBatch(events []AnalyticsEvent) error {
	return r.db.CreateInBatches(events, 100).Error
}

// GetAnalyticsEvents retrieves analytics events with pagination
func (r *Repository) GetAnalyticsEvents(appID uint, page, limit int) ([]AnalyticsEvent, int64, error) {
	var events []AnalyticsEvent
	var total int64

	query := r.db.Model(&AnalyticsEvent{}).Where("app_id = ?", appID)
	
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	offset := (page - 1) * limit
	err := query.Offset(offset).Limit(limit).
		Preload("App").Preload("LLM").Preload("Credential").
		Order("created_at DESC").Find(&events).Error
	
	return events, total, err
}

// Transaction support

// WithTransaction executes a function within a database transaction
func (r *Repository) WithTransaction(fn func(*Repository) error) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		txRepo := &Repository{db: tx}
		return fn(txRepo)
	})
}