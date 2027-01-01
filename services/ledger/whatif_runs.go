package ledger

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	whatIfLimit = 15 * time.Minute // for one run
	// whatIfWait is when a run is given up that was asked for and is not done,
	// because others were before it or because it never came to its end.
	whatIfWait     = time.Hour
	whatIfInterval = 2 * time.Second
)

// ErrWhatIfRunning says that a user's last what-if run is not done yet.
var ErrWhatIfRunning = errors.New("a what-if run of this user is not done yet")

// AddWhatIf stores a run to be calculated.
func AddWhatIf(db *gorm.DB, run *models.WhatIfResult) error {
	if err := CheckWhatIf(run.Scope, run.Levers); err != nil {
		return err
	}
	run.Status = models.WhatIfRunning
	return db.Transaction(func(tx *gorm.DB) error {
		// Locks the user, so that of two requests at once one is refused.
		if err := forUpdate(tx).Select("id").First(&models.User{}, run.CreatedBy).Error; err != nil {
			return err
		}
		var running int64
		if err := tx.Model(run).Where("created_by = ? AND status = ?", run.CreatedBy, models.WhatIfRunning).Count(&running).Error; err != nil {
			return err
		}
		if running > 0 {
			return ErrWhatIfRunning
		}
		return tx.Create(run).Error
	})
}

// OpenToolInputs returns what reads captured content for a run, with the rights that
// the run's user has now.
type OpenToolInputs func(ctx context.Context, run *models.WhatIfResult) (ToolInputs, error)

// StartWhatIf calculates the runs that AddWhatIf stored, oldest first and one at a
// time, on the leading replica, until stop. A run that was interrupted starts
// again. In Community Edition it does nothing.
//
// stop has to be called before the lease is released. open can be nil.
func StartWhatIf(db *gorm.DB, leader partition.Leader, open OpenToolInputs) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	db = dbhold.Unheld(db)
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		safe.Loop("what-if runs", ctx.Done(), func() {
			ticker := time.NewTicker(whatIfInterval)
			defer ticker.Stop()
			for {
				if leader.IsLeader() {
					if err := nextWhatIf(ctx, db, open, time.Now()); err != nil && ctx.Err() == nil {
						logger.Errorf("Context ledger: what-if runs: %v", err)
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		cancel()
		stopped := make(chan struct{})
		go func() {
			done.Wait()
			close(stopped)
		}()
		waitFor(stopped, "the what-if runs")
	}
}

// nextWhatIf calculates the oldest run that waits.
func nextWhatIf(ctx context.Context, db *gorm.DB, open OpenToolInputs, now time.Time) error {
	var runs []models.WhatIfResult
	if err := db.WithContext(ctx).Where("status = ?", models.WhatIfRunning).Order("id").Limit(1).Find(&runs).Error; err != nil || len(runs) == 0 {
		return err
	}
	run := runs[0]
	limited, cancel := context.WithTimeout(ctx, whatIfLimit)
	defer cancel()
	var err error
	late := now.Sub(run.CreatedAt) > whatIfWait
	if !late && safe.Call("what-if run", func() {
		var inputs ToolInputs
		if open != nil && ReadsContent(run.Levers) {
			if inputs, err = open(limited, &run); err != nil {
				return
			}
		}
		err = RunWhatIf(limited, db, &run, inputs)
	}) {
		err = errors.New("panic")
	}
	if ctx.Err() != nil {
		return nil // Studio stops: the next leader calculates it
	}
	run.Status = models.WhatIfFailed
	switch {
	case late:
		run.Error = "The calculation was not done within an hour."
	case err == nil:
		run.Status = models.WhatIfDone
	case limited.Err() != nil:
		run.Error = "The calculation took longer than 15 minutes. Choose fewer sessions or a shorter period."
	case errors.Is(err, agenttracing.ErrForbidden):
		run.Error = "You may no longer read captured content, which a rule about commands or files needs."
	case errors.Is(err, agenttracing.ErrAuditUnavailable):
		run.Error = "The captured input of tool calls was not read, because the audit trail cannot record it."
	case errors.Is(err, agenttracing.ErrDisabled), errors.Is(err, agenttracing.ErrEnterpriseFeature), errors.Is(err, ErrNoToolInputs):
		run.Error = "Agent tracing is off, so the captured input of tool calls cannot be read."
	default:
		// The cause can name tables or hosts.
		run.Error = "The calculation failed. The Studio log has the cause."
		logger.Errorf("Context ledger: what-if run %d failed: %v", run.ID, err)
	}
	end := time.Now()
	run.FinishedAt = &end
	// Its user can have renamed, shared or deleted it meanwhile.
	return db.WithContext(ctx).Model(&run).Where("status = ?", models.WhatIfRunning).
		Select("status", "error", "finished_at", "levers", "baseline", "currency", "prices").Updates(&run).Error
}
