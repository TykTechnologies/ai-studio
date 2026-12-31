package services

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// AppGovernanceFlagsKey is the App metadata key holding governance flags
// raised by plugins (an asset catalog marking an App "ownerless" or
// "review_lapsed", say).
const AppGovernanceFlagsKey = "governance_flags"

// ErrReservedAppMetadataKey is returned when a caller tries to write the
// governance flags through the generic metadata paths.
var ErrReservedAppMetadataKey = errors.New("metadata key " + AppGovernanceFlagsKey + " is reserved for governance plugins (SetAppGovernanceState)")

// ErrReservedGovernanceFlag is returned when a caller of
// SetAppGovernanceState names a flag that only Studio writes: the one that
// holds an administrator's suspension (suspending or reactivating the agent
// writes it), or the one of a complete portal registration.
var ErrReservedGovernanceFlag = errors.New("flags " + AgentAdminHoldFlag + " (set by suspending or reactivating the agent) and " + PortalAgentRegisteredFlag + " (set when an agent's registration is complete) are written only by Studio")

// keepGovernanceFlags returns incoming metadata carrying the App's existing
// governance flags, whatever the caller sent: only writeGovernanceFlag
// writes them (for SetAppGovernanceState and an administrator's hold on an
// agent), so an App edit (from a form loaded before a flag was raised,
// or an API client that omits metadata) cannot erase or forge them.
func keepGovernanceFlags(incoming, existing map[string]interface{}) map[string]interface{} {
	flags, had := existing[AppGovernanceFlagsKey]
	_, sent := incoming[AppGovernanceFlagsKey]
	if !had && !sent {
		return incoming
	}
	out := make(map[string]interface{}, len(incoming)+1)
	for k, v := range incoming {
		if k != AppGovernanceFlagsKey {
			out[k] = v
		}
	}
	if had {
		out[AppGovernanceFlagsKey] = flags
	}
	return out
}

// AppGovernanceFlag is one flag on an App.
type AppGovernanceFlag struct {
	Value  string    `json:"value"`
	Reason string    `json:"reason,omitempty"`
	SetBy  string    `json:"set_by,omitempty"`
	At     time.Time `json:"at"`
}

// writeGovernanceFlag sets one flag in the App's metadata, or clears it when
// value is empty, and returns the value it had ("" for none). It is the only
// writer of the flags. The caller holds the App's row (lockApp) and saves
// the metadata (saveGovernanceFlags).
func writeGovernanceFlag(app *models.App, name, value, reason, setBy string) (old string) {
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	switch prev := flags[name].(type) {
	case map[string]interface{}:
		old, _ = prev["value"].(string)
	case AppGovernanceFlag:
		old = prev.Value
	}
	if value == "" {
		delete(flags, name)
		if len(flags) == 0 {
			delete(app.Metadata, AppGovernanceFlagsKey)
		}
		return old
	}
	if flags == nil {
		flags = map[string]interface{}{}
	}
	if app.Metadata == nil {
		app.Metadata = map[string]interface{}{}
	}
	flags[name] = AppGovernanceFlag{Value: value, Reason: reason, SetBy: setBy, At: time.Now().UTC()}
	app.Metadata[AppGovernanceFlagsKey] = flags
	return old
}

// saveGovernanceFlags saves the metadata writeGovernanceFlag changed: a
// struct update, so the JSON serializer applies (a map argument to Update
// bypasses it).
func saveGovernanceFlags(tx *gorm.DB, app *models.App) error {
	return tx.Model(app).Select("metadata").Updates(app).Error
}

// lockApp reads an App's kind, Workspace, status, key, metadata and guardrail
// capability (only those columns, as every App edit goes through it) for a
// read-then-write in tx, with its row locked. Its result is not a whole App:
// never Save it.
func lockApp(tx *gorm.DB, appID uint) (*models.App, error) {
	query := tx
	if tx.Dialector.Name() == "postgres" {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	} else if err := tx.Exec("UPDATE apps SET id = id WHERE id = ?", appID).Error; err != nil {
		// SQLite: take the write lock before reading. A transaction
		// that reads and then writes fails at once ("database is
		// locked", no busy wait) if another connection wrote between.
		return nil, err
	}
	var app models.App
	if err := query.Select("id", "kind", "workspace_id", "agent_status", "credential_id", "managed_by_project", "metadata", "guardrail_capability").First(&app, appID).Error; err != nil {
		return nil, err
	}
	return &app, nil
}

// updateAppKeepingFlags saves an edited App with the governance flags
// stored now, not those it was loaded with, so an edit never drops a flag
// raised since (an administrator's hold on an agent, say).
func updateAppKeepingFlags(db *gorm.DB, app *models.App) error {
	return db.Transaction(func(tx *gorm.DB) error {
		stored, err := lockApp(tx, app.ID)
		if err != nil {
			return err
		}
		app.Metadata = keepGovernanceFlags(app.Metadata, stored.Metadata)
		return app.Update(tx)
	})
}

// SetAppGovernanceState changes an App's active state and governance flags
// for a governance plugin. active nil leaves the state alone; a flag with an
// empty value is cleared. It returns the App and what changed (for the audit
// trail): {"is_active": {old, new}, "flag:<name>": {old, new}}. A flag
// only Studio writes (AgentAdminHoldFlag, PortalAgentRegisteredFlag) is
// refused (ErrReservedGovernanceFlag), and nothing is written; so is
// activating an App whose SPIFFE ID or WAG client awaits approval
// (ErrSPIFFEApprovalNeedsAdmin, ErrWAGApprovalNeedsAdmin).
func (s *Service) SetAppGovernanceState(appID uint, active *bool, flags map[string]string, reason, setBy string) (*models.App, map[string]interface{}, error) {
	for _, reserved := range []string{AgentAdminHoldFlag, PortalAgentRegisteredFlag} {
		if _, ok := flags[reserved]; ok {
			return nil, nil, ErrReservedGovernanceFlag
		}
	}
	return s.setAppGovernanceState(appID, active, flags, reason, setBy)
}

// setAppGovernanceState is SetAppGovernanceState for Studio's own flags too.
func (s *Service) setAppGovernanceState(appID uint, active *bool, flags map[string]string, reason, setBy string) (*models.App, map[string]interface{}, error) {
	return s.setAppGovernanceStateAs(appID, active, flags, reason, setBy, 0, approvePendingBindings)
}

// setAppGovernanceStateAs is setAppGovernanceState with the user who activates
// the App (0: nobody, as for a plugin), who has to be allowed to approve it,
// and what activating it approves (setAppActive).
func (s *Service) setAppGovernanceStateAs(appID uint, active *bool, flags map[string]string, reason, setBy string, activatedBy uint, approve approveBindings) (*models.App, map[string]interface{}, error) {
	flags = clearPortalAgentRegistered(flags)
	diff := map[string]interface{}{}
	write := func(tx *gorm.DB, app *models.App) error {
		if len(flags) == 0 {
			return nil
		}
		for name, value := range flags {
			if old := writeGovernanceFlag(app, name, value, reason, setBy); old != value {
				diff["flag:"+name] = map[string]interface{}{"old": old, "new": value}
			}
		}
		return saveGovernanceFlags(tx, app)
	}
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, nil, err
	}
	if active != nil && *active && !app.IsActive {
		// One transaction: a refused activation writes no flag either.
		written := false
		err = s.SyncMCPGrantsOnce(context.Background(), func(ctx context.Context) error {
			_, err := s.setAppActive(ctx, appID, true, activatedBy, approve, func(tx *gorm.DB, app *models.App) error {
				written = true
				return write(tx, app)
			})
			return err
		})
		if err != nil {
			return nil, nil, err
		}
		if written {
			diff["is_active"] = map[string]interface{}{"old": false, "new": true}
			if app, err = s.GetAppByID(appID); err != nil {
				return nil, nil, err
			}
			return app, diff, nil
		}
		// Somebody else set it meanwhile: only the flags are left.
	}
	if len(flags) > 0 {
		if err := s.DB.Transaction(func(tx *gorm.DB) error {
			app, err := lockApp(tx, appID)
			if err != nil {
				return err
			}
			return write(tx, app)
		}); err != nil {
			return nil, nil, err
		}
		if app, err = s.GetAppByID(appID); err != nil {
			return nil, nil, err
		}
	}
	if active != nil && !*active && app.IsActive {
		// After the flags: they say why the App should be off, also when it
		// is a project's and so is not switched off here.
		diff["is_active"] = map[string]interface{}{"old": true, "new": false}
		if app, err = s.SetAppActive(appID, false, 0); err != nil {
			return nil, nil, err
		}
	} else if len(diff) > 0 && s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, 0)
	}
	return app, diff, nil
}
