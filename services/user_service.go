package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/pwhash"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

type UserDTO struct {
	Email                string
	Name                 string
	Password             string
	IsAdmin              bool
	ShowChat             bool
	ShowPortal           bool
	EmailVerified        bool
	NotificationsEnabled bool
	AccessToSSOConfig    bool
	Groups               []uint
	// AccountType is models.AccountTypeUser or models.AccountTypeService.
	// Set on create; an update that names a different type is refused.
	AccountType string
	// Actor is the user making the change, for the Owner rules on an
	// is_admin change (only an Owner demotes an Owner). Nil only for the
	// system itself (seeding, host identity), which those rules trust.
	Actor *models.User
}

// applyDefaultGroup gives every new user the Default team, in addition to any
// teams the caller asked for.
//
// This is deliberate and load-bearing, not an oversight: Community Edition has
// no teams at all, Enterprise does, and universal Default membership is what
// keeps the two editions behaving the same way. Do not make it conditional for
// people -- a user outside Default has no equivalent in CE.
//
// The one exception is service accounts (decision D9 of the Workspaces epic),
// which CreateUser never passes through here: they belong to no team at all.
// Default membership exists to give people Portal and Chat access to the
// catalogues Default owns, and a service account has neither (it is refused
// on /common); its access is the roles bound to it directly. Leaving it out
// of Default also keeps team-derived roles from reaching an automation
// identity by accident. Its Apps get no budget team unless one is named.
//
// The consequence is worth understanding, and is why the admin user form now
// says so out loud: Default owns catalogues, membership is additive and never
// subtractive, so adding a narrower team grants access on top rather than
// narrowing anything. Restricting what someone can see is done by changing
// what Default grants, not by moving them out of it.
func (s *Service) applyDefaultGroup(db *gorm.DB, groups []uint) ([]uint, error) {
	// Get or create default group by name (safe for any DB state)
	defaultGroup, err := models.GetOrCreateDefaultGroup(db)
	if err != nil {
		return groups, err
	}

	// Check if user already has default group
	if !slices.Contains(groups, defaultGroup.ID) {
		groups = append(groups, defaultGroup.ID)
	}

	return groups, nil
}

func (s *Service) validateUserInput(dto UserDTO) error {
	// A service account's address is generated and never used for mail or
	// sign-in, so the allowed sign-up domains do not apply to it.
	if dto.AccountType != models.AccountTypeService {
		if err := helpers.ValidateEmailDomain(dto.Email); err != nil {
			return err
		}
	}

	if dto.NotificationsEnabled && !dto.IsAdmin {
		return helpers.NewBadRequestError("notifications can only be enabled for admin users")
	}

	// With roles active the flag is still validated as before but is no
	// longer consulted for authorization: identity provider access is the
	// sso-profiles permission.
	if dto.AccessToSSOConfig && !dto.IsAdmin {
		return helpers.NewBadRequestError("access to IdP configuration can only be enabled for admin users")
	}

	if len(dto.Groups) > 0 {
		groupsExist, err := models.ValidateGroupsExist(s.DB, dto.Groups)
		if err != nil {
			return err
		}

		if !groupsExist {
			return helpers.NewBadRequestError("groups not found")
		}
	}

	return nil
}

func (s *Service) CreateUser(dto UserDTO) (*models.User, error) {
	return s.createUser(dto, models.AuthSourceAdmin, nil)
}

// createUser is CreateUser for a user of the given auth source. with, when
// not nil, runs in the transaction that creates the user, so that both are
// stored or neither is. An error can also come from a step after that
// transaction (the administrator's role binding): both are stored then.
func (s *Service) createUser(dto UserDTO, authSource string, with func(tx *gorm.DB, user *models.User) error) (*models.User, error) {
	if err := validAccountType(dto.AccountType); err != nil {
		return nil, err
	}
	service := dto.AccountType == models.AccountTypeService
	if service {
		if err := checkServiceAccountDTO(dto, nil); err != nil {
			return nil, err
		}
		email, err := ServiceAccountEmail(dto.Name)
		if err != nil {
			return nil, err
		}
		dto.Email = email
		// Its API key is the only way in, and userForAPIKey refuses
		// unverified accounts.
		dto.EmailVerified = true
	}
	if err := s.validateUserInput(dto); err != nil {
		return nil, err
	}

	// Administrator-created accounts are deliberately built without
	// NewUser(): they get no API key until one is explicitly issued.
	user := &models.User{
		Email:                dto.Email,
		Name:                 dto.Name,
		IsAdmin:              dto.IsAdmin,
		ShowChat:             dto.ShowChat,
		ShowPortal:           dto.ShowPortal,
		EmailVerified:        dto.EmailVerified,
		NotificationsEnabled: dto.NotificationsEnabled,
		AccessToSSOConfig:    dto.AccessToSSOConfig,
		AuthSource:           authSource,
		AccountType:          dto.AccountType,
	}

	groups := dto.Groups
	if service {
		// No password (it would hash the empty string), and the API key,
		// generated now, is returned once to the creator. No team, not
		// even Default (decision D9; see applyDefaultGroup).
		if err := user.GenerateAPIKey(); err != nil {
			return nil, err
		}
	} else {
		if err := user.SetPassword(dto.Password); err != nil {
			return nil, err
		}
		var err error
		if groups, err = s.applyDefaultGroup(s.DB, dto.Groups); err != nil {
			return nil, err
		}
	}

	if len(groups) > 0 {
		user.ParseGroupAssociations(groups)
	}

	// Execute "before_create" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeUser,
			HookBeforeCreate,
			user,
			0, // No user context for user creation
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
			if modified, ok := hookResult.ModifiedObject.(*models.User); ok {
				user = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(user, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	// Provenance and the account type are not a plugin's to rewrite.
	user.AuthSource = authSource
	keepServiceAccountInvariants(user, dto.AccountType, dto.Email)

	if err := s.inUserChange(func(tx *gorm.DB) error {
		if err := user.Create(tx); err != nil || with == nil {
			return err
		}
		return with(tx, user)
	}); err != nil {
		return nil, err
	}

	// Enterprise: materialise the admin flag as an Administrator binding and
	// pick up any roles the assigned teams carry.
	if err := s.syncAdminBinding(user, dto.IsAdmin); err != nil {
		return nil, err
	}

	// Execute "after_create" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeUser,
			HookAfterCreate,
			user,
			uint32(user.ID),
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-create hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitUserCreated(user, user.ID, 0)
	}

	// Project invites sent to this address before the account existed.
	s.MatchProjectInvites(user)

	return user, nil
}

func (s *Service) GetUserByID(id uint, preload ...string) (*models.User, error) {
	user := models.NewUser()
	if err := user.Get(s.DB, id, preload...); err != nil {
		return nil, err
	}

	return user, nil
}

func (a *Service) GetUserByAPIKey(apiKey string) (*models.User, error) {
	if apiKey == "" {
		return nil, gorm.ErrRecordNotFound
	}
	user := models.NewUser()
	if err := user.GetByAPIKey(a.DB, apiKey); err != nil {
		return nil, err
	}
	return user, nil
}

// GenerateAPIKeyForUser issues a new key for the user and returns it, so
// callers need not read the row back.
func (a *Service) GenerateAPIKeyForUser(id uint) (string, error) {
	user, err := a.GetUserByID(id)
	if err != nil {
		return "", err
	}

	if err := user.GenerateAPIKey(); err != nil {
		return "", err
	}

	// Column update: a whole-struct Save here would clobber the login and
	// key-use stamps written concurrently by the auth middleware.
	if err := a.DB.Model(&models.User{}).Where("id = ?", user.ID).Update("api_key", user.APIKey).Error; err != nil {
		return "", err
	}
	return user.APIKey, nil
}

// RevokeAPIKeyForUser clears the user's API key; the key stops working
// immediately and the user shows as having none issued.
func (a *Service) RevokeAPIKeyForUser(id uint) error {
	if _, err := a.GetUserByID(id); err != nil {
		return err
	}
	return models.RevokeAPIKey(a.DB, id)
}

// SetUserDisabled switches an account off or on. Disabling drops the live
// session and any pending reset token, and deactivates the credentials of
// every app the user owns so their gateway access stops with them; those
// credentials are not re-activated on enable (an administrator does that
// per app, as after a deletion). The caller cannot disable themselves,
// the super admin, or (Enterprise) the last Owner.
func (s *Service) SetUserDisabled(actorID, id uint, disabled bool) (*models.User, error) {
	user, err := s.GetUserByID(id)
	if err != nil {
		return nil, err
	}

	if disabled {
		if id == actorID {
			return nil, helpers.NewForbiddenError("you cannot disable your own account")
		}
		if s.Authz().Enabled() {
			last, err := s.Authz().IsLastOwner(context.Background(), user.ID)
			if err != nil {
				return nil, err
			}
			if last {
				return nil, helpers.NewForbiddenError("the last Owner cannot be disabled")
			}
		} else if user.GetRole() == models.RoleSuperAdmin {
			return nil, helpers.NewForbiddenError("super admin user cannot be disabled")
		}
	}

	// Re-enabling gives the user back the seats their access counts under.
	var changedApps []uint
	// The keys deactivated are told to the edges once the change commits
	// (credential.changed), so they stop at once there too (TAS-51).
	var revoked []eventbridge.CredentialChanged
	err = s.inUserChange(func(tx *gorm.DB) error {
		revoked, changedApps = revoked[:0], changedApps[:0]
		if err := models.SetDisabled(tx, id, disabled); err != nil {
			return err
		}
		if !disabled {
			return nil
		}
		// Only the Apps the user owns: an App its project owns keeps its
		// key when the user who created it is disabled.
		var userApps []models.App
		if err := tx.Scopes(models.UserOwnedApps(id)).Find(&userApps).Error; err != nil {
			return fmt.Errorf("failed to find user's apps: %w", err)
		}
		for _, app := range userApps {
			if app.CredentialID == 0 {
				continue
			}
			var credential models.Credential
			if err := tx.First(&credential, app.CredentialID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					continue
				}
				return fmt.Errorf("failed to find credential for app %d: %w", app.ID, err)
			}
			if err := credential.Deactivate(tx); err != nil {
				return fmt.Errorf("failed to deactivate credential for app %d: %w", app.ID, err)
			}
			changedApps = append(changedApps, app.ID)
			if change, ok := credentialChange(&credential); ok {
				revoked = append(revoked, change)
			}
		}
		// The personal key has no App: switch it off here too, so it never
		// outlives the account if ending the memberships fails below. The
		// reason lets the projects rules resume it if the user comes back.
		var personal []models.Credential
		if err := tx.Where("kind = ? AND user_id = ? AND active = ?", models.CredentialKindPersonal, id, true).
			Find(&personal).Error; err != nil {
			return fmt.Errorf("failed to find the user's personal key: %w", err)
		}
		for i := range personal {
			if err := tx.Model(&personal[i]).Updates(map[string]interface{}{
				"active": false, "suspended_reason": models.CredentialSuspendedMembershipRemoved,
			}).Error; err != nil {
				return fmt.Errorf("failed to deactivate the user's personal key: %w", err)
			}
			if change, ok := credentialChange(&personal[i]); ok {
				revoked = append(revoked, change)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.SyncMCPGrantsOnce(context.Background(), func(ctx context.Context) (err error) {
		s.syncAppMCPGrantsIn(ctx, changedApps...)
		s.publishCredentialChanged(revoked...)
		if disabled {
			if err := s.revokeUserOAuthGrants(id); err != nil {
				return err
			}
			s.endProjectMemberships(ctx, id)
		}

		user, err = s.GetUserByID(id, "Groups")
		if err != nil {
			return err
		}
		if s.SystemEvents != nil {
			s.SystemEvents.EmitUserUpdated(user, user.ID, actorID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return user, nil
}

func (s *Service) GetUserByEmail(email string) (*models.User, error) {
	user := models.NewUser()
	if err := user.GetByEmail(s.DB, email); err != nil {
		return nil, err
	}
	return user, nil
}

func (s *Service) UpdateUser(user *models.User, dto UserDTO) (*models.User, error) {
	if dto.AccountType != "" && dto.AccountType != user.AccountType {
		return nil, serviceAccountRefusal("account_type cannot be changed")
	}
	accountType, email := user.AccountType, user.Email
	dto.AccountType = accountType
	if user.IsServiceAccount() {
		if err := checkServiceAccountDTO(dto, user); err != nil {
			return nil, err
		}
		dto.EmailVerified = true
	}
	if err := s.validateUserInput(dto); err != nil {
		return nil, err
	}

	adminChange := s.Authz().Enabled() && dto.IsAdmin != user.IsAdmin

	user.Email = dto.Email
	user.Name = dto.Name
	user.IsAdmin = dto.IsAdmin
	user.ShowChat = dto.ShowChat
	user.ShowPortal = dto.ShowPortal
	user.EmailVerified = dto.EmailVerified
	user.NotificationsEnabled = dto.NotificationsEnabled
	user.AccessToSSOConfig = dto.AccessToSSOConfig

	newGroups := user.GetGroupsToUpdate(dto.Groups)

	// Execute "before_update" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeUser,
			HookBeforeUpdate,
			user,
			uint32(user.ID),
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
			if modified, ok := hookResult.ModifiedObject.(*models.User); ok {
				user = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(user, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}
	keepServiceAccountInvariants(user, accountType, email)
	if user.IsServiceAccount() {
		newGroups = nil
	}

	// One transaction under the licence seat guard: admin access, portal
	// access and team memberships may each take a seat.
	err := s.inUserChange(func(tx *gorm.DB) error {
		// Enterprise: an is_admin change is an Administrator binding
		// change, subject to the Owner rules (the last Owner cannot be
		// demoted).
		if adminChange {
			if err := s.Authz().SetFullAdmin(rbac.WithTx(context.Background(), tx), dto.Actor, user.ID, dto.IsAdmin); err != nil {
				return rbacRuleError(err)
			}
		}

		if err := user.Update(tx); err != nil {
			return err
		}

		if newGroups != nil {
			if err := user.ReplaceGroupAssociation(tx, newGroups); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Team membership may have changed the roles the user inherits.
	if newGroups != nil {
		if err := s.syncAdminBinding(user, user.IsAdmin); err != nil {
			return nil, err
		}
	}

	// Execute "after_update" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeUser,
			HookAfterUpdate,
			user,
			uint32(user.ID),
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-update hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitUserUpdated(user, user.ID, user.ID)
	}

	return user, nil
}

func (s *Service) DeleteUser(user *models.User) error {
	if s.Authz().Enabled() {
		last, err := s.Authz().IsLastOwner(context.Background(), user.ID)
		if err != nil {
			return err
		}
		if last {
			return helpers.NewForbiddenError("the last Owner cannot be deleted")
		}
	} else if user.GetRole() == models.RoleSuperAdmin {
		return helpers.NewForbiddenError("super admin user cannot be deleted")
	}

	// Execute "before_delete" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeUser,
			HookBeforeDelete,
			user,
			uint32(user.ID),
		)
		if err != nil {
			return fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}
	}

	tx := s.DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	// The account's row first, so that a member key switched on meanwhile
	// waits for the outcome (refuseMemberKeyWithoutAccount).
	if tx.Dialector.Name() == "postgres" {
		var locked []models.User
		if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Select("id").Where("id = ?", user.ID).Find(&locked).Error; err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to lock the user: %w", err)
		}
	}

	// Get all apps owned by this user and deactivate their credentials. An
	// App its project owns is not orphaned by its creator's deletion.
	var userApps []models.App
	if err := tx.Scopes(models.UserOwnedApps(user.ID)).Find(&userApps).Error; err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to find user's apps: %w", err)
	}

	// Deactivate credentials for all user's apps and mark them as orphaned;
	// the edges are told after the commit (credential.changed).
	var revoked []eventbridge.CredentialChanged
	for _, app := range userApps {
		// Mark the app as orphaned since its user is being deleted
		if err := tx.Model(&app).Update("is_orphaned", true).Error; err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to mark app %d as orphaned: %w", app.ID, err)
		}

		if app.CredentialID != 0 {
			var credential models.Credential
			if err := tx.First(&credential, app.CredentialID).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					tx.Rollback()
					return fmt.Errorf("failed to find credential for app %d: %w", app.ID, err)
				}
				// If credential doesn't exist, continue with next app
				continue
			}

			// Deactivate the credential to revoke access
			if err := credential.Deactivate(tx); err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to deactivate credential for app %d: %w", app.ID, err)
			}
			if change, ok := credentialChange(&credential); ok {
				revoked = append(revoked, change)
			}
		}
	}

	if err := user.DeleteGroupAssociation(tx); err != nil {
		tx.Rollback()
		return err
	}

	// Role bindings go with the user (table exists in both editions).
	if err := tx.Where("subject_type = ? AND subject_id = ?", models.RoleBindingSubjectUser, user.ID).
		Delete(&models.RoleBinding{}).Error; err != nil {
		tx.Rollback()
		return err
	}

	// So do the token subjects linked to the user (contract R12): a
	// subject never resolves to a deleted user.
	if err := models.DeleteUserTokenGroups(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}
	if err := models.DeleteUserExternalIdentities(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	// And the user's own budget (TAS-121).
	if err := models.DeleteUserIdentityBudget(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	// And what is known of the policies of the user's coding agents.
	if err := models.DeleteUserPolicyClients(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	// And the working copies tyk-ai reported for the user's sessions.
	if err := models.DeleteUserVCSReports(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	// And which users of vendors the user is.
	if err := models.DeleteUserVendorIdentities(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	// And the findings that the user goes around the gateway.
	if err := models.DeleteUserBypassFindings(tx, user.ID); err != nil {
		tx.Rollback()
		return err
	}

	if err := user.Delete(tx); err != nil {
		tx.Rollback()
		return err
	}

	// Handle orphaned community resources (UGC) inside the transaction
	if err := s.HandleUserDeletionForUGCTx(tx, user.ID); err != nil {
		tx.Rollback()
		return fmt.Errorf("failed to handle UGC orphan management: %w", err)
	}

	if err := tx.Commit().Error; err != nil {
		return err
	}
	appIDs := make([]uint, 0, len(userApps))
	for _, app := range userApps {
		appIDs = append(appIDs, app.ID)
	}
	return s.SyncMCPGrantsOnce(context.Background(), func(ctx context.Context) error {
		s.syncAppMCPGrantsIn(ctx, appIDs...)
		s.publishCredentialChanged(revoked...)
		if err := s.revokeUserOAuthGrants(user.ID); err != nil {
			return err
		}

		// Orphaned Apps live on without an owner; their team allocations go
		// back to the pool.
		s.releaseTeamAllocations(userApps)
		s.endProjectMemberships(ctx, user.ID)

		// Execute "after_delete" hooks
		if s.HookManager != nil {
			_, err := s.HookManager.ExecuteHooks(
				context.Background(),
				ObjectTypeUser,
				HookAfterDelete,
				user,
				uint32(user.ID),
			)
			if err != nil {
				// Log but don't fail the operation
				logger.Warn(fmt.Sprintf("After-delete hooks failed: %v", err))
			}
		}

		// Emit system event
		if s.SystemEvents != nil {
			s.SystemEvents.EmitUserDeleted(user.ID, 0)
		}

		return nil
	})
}

var (
	LoginFailedError      = errors.New("login failed")
	EmailNotVerifiedError = errors.New("email not verified")
	UserDisabledError     = errors.New("account disabled")
)

func (s *Service) AuthenticateUser(email, password string) (*models.User, error) {
	user := models.NewUser()
	if err := user.GetByEmail(s.DB, email); err != nil {
		// An unknown address costs a password comparison too, so the
		// response time does not tell which addresses have accounts (C-L6).
		if errors.Is(err, gorm.ErrRecordNotFound) {
			models.IsPasswordValid(password, dummyPasswordHash())
		}
		return nil, err
	}
	// A service account never signs in interactively; it is told apart
	// from a wrong password by nothing, the time taken included.
	if user.IsServiceAccount() {
		models.IsPasswordValid(password, dummyPasswordHash())
		return nil, LoginFailedError
	}

	if !user.DoesPasswordMatch(password) {
		return nil, LoginFailedError
	}

	// In FIPS mode, replace a bcrypt hash with a PBKDF2 one while the
	// password is at hand (upgrade on login).
	if pwhash.NeedsUpgrade(user.Password) {
		if upgraded, ok := s.upgradePasswordHash(user.ID, user.Password, password); ok {
			user.Password = upgraded
		}
	}

	if !user.EmailVerified {
		return nil, EmailNotVerifiedError
	}

	if user.Disabled {
		return nil, UserDisabledError
	}

	return user, nil
}

// dummyPasswordHash is a hash of a password nobody has, made with the
// current algorithm and cost, for logins that have no stored hash to
// compare against.
var dummyPasswordHash = sync.OnceValue(func() string {
	h, err := models.HashPassword("no-account-has-this-password")
	if err != nil {
		slog.Error("Failed to make the dummy password hash", "error", err)
	}
	return h
})

// upgradePasswordHash stores a new hash of password for the user, but only
// while the stored hash is still oldHash: a password change or reset that
// lands while the new hash is computed wins, so a login with the old password
// cannot reinstate it. Failures are logged; the login goes ahead regardless.
func (s *Service) upgradePasswordHash(userID uint, oldHash, password string) (string, bool) {
	upgraded, err := models.HashPassword(password)
	if err != nil {
		logger.Warn(fmt.Sprintf("Failed to upgrade password hash for user %d: %v", userID, err))
		return "", false
	}
	res := s.DB.Model(&models.User{}).Where("id = ? AND password = ?", userID, oldHash).Update("password", upgraded)
	if res.Error != nil {
		logger.Warn(fmt.Sprintf("Failed to store upgraded password hash for user %d: %v", userID, res.Error))
		return "", false
	}
	if res.RowsAffected == 0 {
		return "", false // changed meanwhile; keep the newer hash
	}
	return upgraded, true
}

func (s *Service) SearchUsersByEmailStub(stub string) (models.Users, error) {
	var users models.Users
	if err := users.SearchByEmailStub(s.DB, stub); err != nil {
		return nil, err
	}
	return users, nil
}

func (s *Service) GetUserAccessibleCatalogues(userID uint) (models.Catalogues, error) {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return nil, err
	}

	catalogues, err := user.GetAccessibleCatalogues(s.DB)
	if err != nil {
		return nil, err
	}

	return catalogues, nil
}

func (s *Service) GetAccessibleToolsForUser(userID uint) ([]models.Tool, error) {
	user := &models.User{ID: userID}
	return user.GetAccessibleTools(s.DB)
}

// GetAppGrantableToolsForUser is GetAccessibleToolsForUser without chat-only
// tools: what the portal's App builder may offer. The chat tool picker uses
// the unfiltered list.
func (s *Service) GetAppGrantableToolsForUser(userID uint) ([]models.Tool, error) {
	user := &models.User{ID: userID}
	return user.GetAccessibleTools(s.DB, models.AppGrantableToolScope)
}

type UserEntitlements struct {
	User           *models.User
	Catalogues     []models.Catalogue
	DataCatalogues []models.DataCatalogue
	ToolCatalogues []models.ToolCatalogue
	Chats          []models.Chat
}

func (ue *UserEntitlements) HasDataSourceAccess(dataSourceID uint) bool {
	// Admins have access to everything
	if ue.User.IsAdmin {
		return true
	}

	// For regular users, check each data catalogue
	for _, dc := range ue.DataCatalogues {
		// Check each datasource in the catalogue
		for _, dataSource := range dc.Datasources {
			if dataSource.ID == dataSourceID {
				return true
			}
		}
	}

	// If we haven't found the datasource in any catalogue, the user doesn't have access
	return false
}

func (ue *UserEntitlements) HasToolAccess(toolID uint) bool {
	// Admins have access to everything
	if ue.User.IsAdmin {
		return true
	}

	// For regular users, check each tool catalogue
	for _, tc := range ue.ToolCatalogues {
		// Check each tool in the catalogue
		for _, tool := range tc.Tools {
			if tool.ID == toolID {
				return true
			}
		}
	}

	// If we haven't found the tool in any catalogue, the user doesn't have access
	return false
}

// CanAccessChat reports whether the user may open the chat: admins may open
// any; other users the chats their groups are given (every chat in CE). It
// gives the same answer as the chats in GetUserEntitlements with one count
// query, without loading the user's catalogues and chats.
func (s *Service) CanAccessChat(userID, chatID uint) (bool, error) {
	user, err := s.GetUserByID(userID)
	if err != nil {
		return false, fmt.Errorf("failed to get user: %w", err)
	}
	if user.IsAdmin {
		return true, nil
	}
	q := s.DB.Model(&models.Chat{}).Where("chats.id = ?", chatID)
	if s.GroupAccessService.IsFilteringEnabled() {
		q = q.Joins("JOIN chat_groups ON chat_groups.chat_id = chats.id").
			Joins("JOIN user_groups ON user_groups.group_id = chat_groups.group_id").
			Joins("JOIN groups ON groups.id = user_groups.group_id AND groups.deleted_at IS NULL").
			Where("user_groups.user_id = ?", userID)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetUserEntitlements retrieves all entitlements for a given user
// CE: Returns all catalogues (no filtering)
// ENT: Returns catalogues filtered by user's group memberships
func (s *Service) GetUserEntitlements(userID uint) (*UserEntitlements, error) {
	// Get user
	user, err := s.GetUserByID(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}

	// Delegate to GroupAccessService (handles CE/ENT split)
	baseEntitlements, err := s.GroupAccessService.GetUserEntitlements(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get entitlements: %w", err)
	}

	// Convert to UserEntitlements (includes user object)
	return &UserEntitlements{
		User:           user,
		Catalogues:     baseEntitlements.Catalogues,
		DataCatalogues: baseEntitlements.DataCatalogues,
		ToolCatalogues: baseEntitlements.ToolCatalogues,
		Chats:          baseEntitlements.Chats,
	}, nil
}

// Helper function to convert map to slice
func mapToSlice[T any](m map[uint]T) []T {
	slice := make([]T, 0, len(m))
	for _, v := range m {
		slice = append(slice, v)
	}
	return slice
}

func (s *Service) SkipQuickStartForUser(userID uint) error {
	return models.SetSkipQuickStartForUser(s.DB, userID)
}

type ListUsersParams struct {
	Search         string
	ExcludeGroupID int
	PageSize       int
	PageNumber     int
	All            bool
	Sort           string

	// Optional filters: origin (models.AuthSource*), whether a key is
	// issued, and the disabled switch. nil / empty means "any".
	AuthSource string
	HasAPIKey  *bool
	Disabled   *bool
	// AccountType: nil any; otherwise "" (people) or "service".
	AccountType *string
}

func (s *Service) ListUsers(params ListUsersParams) (models.Users, int64, int, error) {
	var users models.Users

	modelParams := models.UserQueryParams{
		Search:         params.Search,
		ExcludeGroupID: uint(params.ExcludeGroupID),
		PageSize:       params.PageSize,
		PageNumber:     params.PageNumber,
		All:            params.All,
		Sort:           params.Sort,
		AuthSource:     params.AuthSource,
		HasAPIKey:      params.HasAPIKey,
		Disabled:       params.Disabled,
		AccountType:    params.AccountType,
	}

	totalCount, totalPages, err := users.QueryUsers(s.DB, modelParams)
	if err != nil {
		return nil, 0, 0, err
	}

	return users, totalCount, totalPages, nil
}

// GetAllUsers is a wrapper for ListUsers for backward compatibility
func (s *Service) GetAllUsers(pageSize int, pageNumber int, all bool, sort string) (models.Users, int64, int, error) {
	params := ListUsersParams{
		PageSize:   pageSize,
		PageNumber: pageNumber,
		All:        all,
		Sort:       sort,
	}
	return s.ListUsers(params)
}

func (s *Service) UpdateGroupUsers(id uint, userIDs []uint) error {
	if err := s.refuseServiceAccountMembers(userIDs); err != nil {
		return err
	}
	group, err := s.GetGroupByID(id, "Users")
	if err != nil {
		return err
	}

	// Everyone leaving or joining may gain or lose team-derived roles.
	affected := make([]uint, 0, len(group.Users)+len(userIDs))
	for _, u := range group.Users {
		affected = append(affected, u.ID)
	}
	affected = append(affected, userIDs...)

	users := make([]models.User, 0, len(userIDs))
	for _, userID := range userIDs {
		users = append(users, models.User{ID: userID})
	}

	// Joining a team with roles bound to it is an admin seat.
	if err := s.inUserChange(func(tx *gorm.DB) error {
		return group.ReplaceAssociation(tx, "Users", users)
	}); err != nil {
		return err
	}
	return s.syncAdminFlags(affected...)
}

// syncAdminBinding keeps role bindings and users.is_admin consistent after a
// user is created or changes teams. wantAdmin is the legacy flag the caller
// asked for; in Enterprise it becomes an Administrator binding and the flag
// is then re-read from the bindings. No-op in Community Edition.
func (s *Service) syncAdminBinding(user *models.User, wantAdmin bool) error {
	authz := s.Authz()
	if !authz.Enabled() {
		return nil
	}
	ctx := context.Background()
	if wantAdmin {
		if err := authz.SetFullAdmin(ctx, nil, user.ID, true); err != nil {
			return rbacRuleError(err)
		}
	} else if err := authz.SyncAdminFlag(ctx, user.ID); err != nil {
		return err
	}
	var fresh models.User
	if err := s.DB.Select("is_admin").First(&fresh, user.ID).Error; err != nil {
		return err
	}
	user.IsAdmin = fresh.IsAdmin
	return nil
}

// inUserChange runs fn in one transaction under the licence seat guard
// (entitlements.GuardUserChange), for changes to users, team memberships
// and role bindings.
func (s *Service) inUserChange(fn func(tx *gorm.DB) error) error {
	return s.inUserChangeOn(s.DB, fn)
}

// inUserChangeOn is inUserChange on db (with a context, for one).
func (s *Service) inUserChangeOn(db *gorm.DB, fn func(tx *gorm.DB) error) error {
	return db.Transaction(func(tx *gorm.DB) error {
		return s.EntitlementsService().GuardUserChange(tx, fn)
	})
}

// syncAdminFlags recomputes users.is_admin for the given users after a team
// membership change. No-op in Community Edition.
func (s *Service) syncAdminFlags(userIDs ...uint) error {
	if !s.Authz().Enabled() || len(userIDs) == 0 {
		return nil
	}
	return s.Authz().SyncAdminFlag(context.Background(), userIDs...)
}

// rbacRuleError maps RBAC rule violations onto API error responses.
func rbacRuleError(err error) error {
	switch {
	case errors.Is(err, rbac.ErrLastOwner), errors.Is(err, rbac.ErrOwnerRequired):
		return helpers.NewForbiddenError(err.Error())
	default:
		return err
	}
}
