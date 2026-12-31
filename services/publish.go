package services

import (
	"context"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The Set*Active methods flip an object's live switch and nothing else. They
// back the dedicated activate/deactivate routes (annotated with the publish
// permission) so a reviewer role can release an object without holding write,
// and they are the one place the switch is written outside a full update, so
// object hooks and system events fire exactly as they do for an update.

// SetLLMActive sets the active flag of an LLM.
func (s *Service) SetLLMActive(id uint, active bool, userID uint) (*models.LLM, error) {
	llm, err := s.GetLLMByID(id)
	if err != nil {
		return nil, err
	}
	if llm.Active == active {
		return llm, nil
	}
	llm.Active = active
	if err := s.runBeforeUpdateHook(ObjectTypeLLM, llm, userID); err != nil {
		return nil, err
	}
	if err := s.DB.Model(&models.LLM{}).Where("id = ?", id).Update("active", active).Error; err != nil {
		return nil, err
	}
	s.runAfterUpdateHook(ObjectTypeLLM, llm, userID)
	if s.SystemEvents != nil {
		s.SystemEvents.EmitLLMUpdated(llm, llm.ID, userID)
	}
	return llm, nil
}

// SetToolActive sets the active flag of a tool.
func (s *Service) SetToolActive(id uint, active bool, userID uint) (*models.Tool, error) {
	tool, err := s.GetToolByID(id)
	if err != nil {
		return nil, err
	}
	if tool.Active == active {
		return tool, nil
	}
	tool.Active = active
	if err := s.runBeforeUpdateHook(ObjectTypeTool, tool, userID); err != nil {
		return nil, err
	}
	if err := s.DB.Model(&models.Tool{}).Where("id = ?", id).Update("active", active).Error; err != nil {
		return nil, err
	}
	s.runAfterUpdateHook(ObjectTypeTool, tool, userID)
	if s.SystemEvents != nil {
		s.SystemEvents.EmitToolUpdated(tool, tool.ID, userID)
	}
	return tool, nil
}

// SetDatasourceActive sets the active flag of a datasource.
func (s *Service) SetDatasourceActive(id uint, active bool, userID uint) (*models.Datasource, error) {
	ds, err := s.GetDatasourceByID(id)
	if err != nil {
		return nil, err
	}
	if ds.Active == active {
		return ds, nil
	}
	ds.Active = active
	if err := s.runBeforeUpdateHook(ObjectTypeDatasource, ds, userID); err != nil {
		return nil, err
	}
	if err := s.DB.Model(&models.Datasource{}).Where("id = ?", id).Update("active", active).Error; err != nil {
		return nil, err
	}
	s.runAfterUpdateHook(ObjectTypeDatasource, ds, userID)
	if s.SystemEvents != nil {
		s.SystemEvents.EmitDatasourceUpdated(ds, ds.ID, userID)
	}
	return ds, nil
}

// SetAppActive sets the is_active flag of an app. Apps have no object hooks.
// Activating one that awaits approval approves its identity;
// ErrSPIFFEApprovalNeedsAdmin when that is a SPIFFE ID, and
// ErrWAGApprovalNeedsAdmin when it is a WAG's client, and userID (0 for a
// plugin) is no administrator.
func (s *Service) SetAppActive(id uint, active bool, userID uint) (*models.App, error) {
	return s.SetAppActiveIn(context.Background(), id, active, userID)
}

// SetAppActiveIn is SetAppActive for a change of several Apps: the wait for
// Tyk is left to the SyncMCPGrantsOnce that ctx comes from.
func (s *Service) SetAppActiveIn(ctx context.Context, id uint, active bool, userID uint) (app *models.App, err error) {
	// Activating an App can switch its key on too (its approval): one wait.
	err = s.SyncMCPGrantsOnce(ctx, func(ctx context.Context) (err error) {
		app, err = s.setAppActive(ctx, id, active, userID, approvePendingBindings, nil)
		return err
	})
	return app, err
}

// setAppActive is SetAppActiveIn. approve decides, when the App is switched
// on, what that approves (approvePendingBindings, or checkApproved for an App
// approved just before). write, if not nil, changes the App's
// governance flags in the same transaction, after the approval was decided on
// the stored ones; it is not called when the App is already as asked.
func (s *Service) setAppActive(ctx context.Context, id uint, active bool, userID uint, approve approveBindings, write func(tx *gorm.DB, app *models.App) error) (*models.App, error) {
	app, err := s.GetAppByID(id)
	if err != nil {
		return nil, err
	}
	if app.IsActive == active {
		return app, nil
	}
	if app.ManagedByProject {
		// A member App is live while its membership is: suspend or remove
		// the member instead.
		return nil, projects.ErrManagedByProject.WithMessage("this App is managed by its project, so it is not switched on or off here: suspend, reactivate or remove the member instead")
	}
	// Activating an App awaiting approval for its identity approves it
	// (TAS-51), in the same transaction: refused (a SPIFFE ID needs an
	// administrator), the App stays inactive.
	var approved []uint
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		if !active { // while it is still on
			if err := models.MarkAppGuardrails(tx, id); err != nil {
				return err
			}
		}
		if err := tx.Model(&models.App{}).Where("id = ?", id).Update("is_active", active).Error; err != nil {
			return err
		}
		if active {
			if err := models.MarkAppGuardrails(tx, id); err != nil {
				return err
			}
		}
		// Its flags as they are now, with the row locked.
		stored, err := lockApp(tx, id)
		if err != nil {
			return err
		}
		if active {
			if approved, err = approve(tx, stored, userID); err != nil {
				return err
			}
		}
		if write != nil {
			if err := write(tx, stored); err != nil {
				return err
			}
		}
		if active {
			if err := clearAwaitingApproval(tx, stored); err != nil {
				return err
			}
		}
		app.Metadata = stored.Metadata
		return nil
	}); err != nil {
		return nil, err
	}
	app.IsActive = active
	s.syncAppMCPGrantsIn(ctx, id)
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}
	// Edges drop what they cached for the App's key: an inactive App's
	// key is refused at once.
	s.appCredentialChanged(app)
	if !active {
		// ...and the MCP OAuth tokens issued for it.
		if err := s.revokeAppOAuthGrants(app.ID); err != nil {
			return nil, err
		}
	}
	if active {
		s.finishApprovalOnActivation(ctx, app, approved, userID)
	}
	return app, nil
}

func (s *Service) runBeforeUpdateHook(objectType ObjectType, object interface{}, userID uint) error {
	if s.HookManager == nil {
		return nil
	}
	result, err := s.HookManager.ExecuteHooks(context.Background(), objectType, HookBeforeUpdate, object, uint32(userID))
	if err != nil {
		return fmt.Errorf("hook execution failed: %w", err)
	}
	if !result.Allowed {
		return fmt.Errorf("operation rejected by plugin: %s", result.RejectionReason)
	}
	return nil
}

func (s *Service) runAfterUpdateHook(objectType ObjectType, object interface{}, userID uint) {
	if s.HookManager == nil {
		return
	}
	if _, err := s.HookManager.ExecuteHooks(context.Background(), objectType, HookAfterUpdate, object, uint32(userID)); err != nil {
		logger.Warn(fmt.Sprintf("After-update hooks failed: %v", err))
	}
}
