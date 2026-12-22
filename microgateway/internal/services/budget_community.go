//go:build !enterprise
// +build !enterprise

package services

import (
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// CommunityBudgetService implements budget recording but not enforcement for Community Edition.
// Budget enforcement (CheckBudget) is enterprise-only.
// Budget recording (RecordUsage) works in both CE and ENT for analytics purposes.
type CommunityBudgetService struct {
	db            *gorm.DB
	repo          *database.Repository
	pluginManager *plugins.PluginManager
	// writeRepo carries the usage writes; see SetWriteDB. Nil means repo.
	writeRepo *database.Repository
	// ledger keeps usage in memory and writes it through the analytics
	// writer; see SetLedger. Nil writes budget_usage directly.
	ledger *BudgetLedger
	// periods caches each App's budget period, which keys its usage.
	periods *database.GenCache[uint, budgetPeriodConfig]
}

// SetLedger moves usage recording to the ledger.
func (s *CommunityBudgetService) SetLedger(l *BudgetLedger) {
	s.ledger = l
}

// SetWriteDB moves the usage writes to w, the gateway's writer handle.
func (s *CommunityBudgetService) SetWriteDB(w *gorm.DB) {
	s.writeRepo = database.NewRepository(w)
}

func (s *CommunityBudgetService) usageRepo() *database.Repository {
	if s.writeRepo != nil {
		return s.writeRepo
	}
	return s.repo
}

// NewDatabaseBudgetService creates a community budget service.
// This records usage for analytics but does not enforce budget limits.
func NewDatabaseBudgetService(db *gorm.DB, repo *database.Repository, pluginManager *plugins.PluginManager) BudgetServiceInterface {
	return &CommunityBudgetService{
		db:            db,
		repo:          repo,
		pluginManager: pluginManager,
		periods:       database.NewGenCache[uint, budgetPeriodConfig](),
	}
}

// IdentityBudgetsEnforced: Community Edition enforces no budgets, those per
// signed-in user and per agent type included.
const IdentityBudgetsEnforced = false

// CheckBudget always allows requests in Community Edition (no enforcement).
// Enterprise Edition enforces budget limits here.
func (s *CommunityBudgetService) CheckBudget(appID uint, llmID *uint, estimatedCost float64) error {
	// CE: No budget enforcement - allow all requests
	log.Debug().
		Uint("app_id", appID).
		Float64("estimated_cost", estimatedCost).
		Msg("Budget enforcement disabled in Community Edition - allowing request")
	return nil
}

// RecordUsage records usage for budget tracking in Community Edition.
// This provides analytics data even though enforcement is disabled.
func (s *CommunityBudgetService) RecordUsage(appID uint, llmID *uint, tokens int64, cost float64, promptTokens, completionTokens int64) error {
	now := time.Now()
	// The App's own budget period, as the hub's budget sync keys it; the
	// calendar month for an App this gateway cannot read.
	period, err := s.appPeriod(appID)
	if err != nil {
		log.Warn().Err(err).Uint("app_id", appID).Msg("App not readable for its budget period, using the calendar month")
	}
	periodStart, periodEnd := calculateBudgetPeriod(period.kind, period.start, now)

	// Execute budget usage data collection plugins
	if s.pluginManager != nil {
		llmIDValue := uint(0)
		if llmID != nil {
			llmIDValue = *llmID
		}

		budgetData := &interfaces.BudgetUsageData{
			AppID:            appID,
			LLMID:            llmIDValue,
			TokensUsed:       tokens,
			Cost:             cost,
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			PeriodStart:      periodStart,
			PeriodEnd:        periodEnd,
			Timestamp:        now,
			RequestID:        fmt.Sprintf("budget_%d_%d", appID, now.UnixNano()),
			RequestsCount:    1,
		}

		// Execute budget plugins
		if err := s.pluginManager.ExecuteDataCollectionPlugins("budget", budgetData); err != nil {
			log.Error().Err(err).Msg("Failed to execute budget data collection plugins")
		}

		// Check if any plugins are configured to replace database storage for budget
		if s.pluginManager.ShouldReplaceDatabaseStorage("budget") {
			log.Debug().Msg("Budget database storage replaced by plugin - skipping database write")
			return nil
		}
	}

	if s.ledger != nil {
		// Written with the next analytics batch.
		s.ledger.Add(appID, periodStart, periodEnd, tokens, cost, promptTokens, completionTokens)
		return nil
	}

	// Get or create usage record
	usage, err := s.usageRepo().GetOrCreateBudgetUsage(appID, llmID, periodStart, periodEnd)
	if err != nil {
		return fmt.Errorf("failed to get/create budget usage: %w", err)
	}

	// Update usage statistics
	err = s.usageRepo().UpdateBudgetUsage(usage.ID, tokens, 1, cost, promptTokens, completionTokens)
	if err != nil {
		return fmt.Errorf("failed to update budget usage: %w", err)
	}

	log.Debug().
		Uint("app_id", appID).
		Float64("cost", cost).
		Int64("tokens", tokens).
		Msg("Budget usage recorded in Community Edition (enforcement disabled)")

	return nil
}

// appPeriod returns an App's budget period from its config; an App this
// gateway does not have is monthly from the 1st.
func (s *CommunityBudgetService) appPeriod(appID uint) (budgetPeriodConfig, error) {
	return s.periods.Load(appID, func() (budgetPeriodConfig, error) {
		var app database.App
		err := s.db.Select("id", "budget_period", "budget_start_date").Where("id = ?", appID).First(&app).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return budgetPeriodConfig{}, nil
		}
		return budgetPeriodConfig{kind: app.BudgetPeriod, start: app.BudgetStartDate}, err
	})
}

// GetBudgetStatus returns nil in Community Edition.
func (s *CommunityBudgetService) GetBudgetStatus(appID uint, llmID *uint) (*BudgetStatus, error) {
	// CE: No budget status available
	return nil, nil
}

// GetBudgetHistory returns empty slice in Community Edition.
func (s *CommunityBudgetService) GetBudgetHistory(appID uint, llmID *uint, startTime, endTime time.Time) ([]BudgetUsage, error) {
	// CE: No budget history
	return []BudgetUsage{}, nil
}

// UpdateBudget is a no-op in Community Edition.
func (s *CommunityBudgetService) UpdateBudget(appID uint, monthlyBudget float64, resetDay int) error {
	// CE: No budget updates
	return nil
}
