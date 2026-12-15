package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

func (a *API) validateUserInput(userInput UserInput, userId uint, accountType string) error {
	// The user payload is a JSON:API envelope. A flat body ({"email": ...})
	// binds cleanly into an empty envelope, so without these checks it used to
	// create a user with no email and no name.
	attrs := userInput.Data.Attributes
	if userId == 0 && accountType == models.AccountTypeService {
		// A service account's email is generated (the service refuses one
		// sent in); only the name is the caller's.
		if strings.TrimSpace(attrs.Name) == "" {
			return helpers.NewBadRequestError("Name is required (send data.attributes.name)")
		}
		return nil
	}
	if strings.TrimSpace(attrs.Email) == "" {
		return helpers.NewBadRequestError("Email is required (send data.attributes.email)")
	}
	if _, err := mail.ParseAddress(attrs.Email); err != nil {
		return helpers.NewBadRequestError("Email is not a valid address")
	}
	if strings.TrimSpace(attrs.Name) == "" {
		return helpers.NewBadRequestError("Name is required (send data.attributes.name)")
	}
	// An admin-created user signs in with this password, so it meets the
	// same policy as sign-up and reset. Checked here at the API boundary,
	// not in services.CreateUser: host-identity users get a random password
	// they never use, and service accounts have none.
	if userId == 0 {
		if err := auth.ValidatePassword(attrs.Password); err != nil {
			return helpers.NewBadRequestError(err.Error())
		}
	}

	isUnique, err := models.IsEmailUnique(a.service.DB, userInput.Data.Attributes.Email, userId)
	if err != nil {
		return err
	}

	if !isUnique {
		return helpers.NewBadRequestError("Email is already in use")
	}

	return nil
}

// @Summary Create a new user
// @Description Create a new user with the provided information. A person's password must meet the password policy served in /auth/config as password_policy (at least 8 characters with an uppercase letter, a lowercase letter, a digit and a special character, i.e. any character outside A-Z, a-z and 0-9); otherwise 400 with the policy message and no user is created. Optional data.attributes.role_ids (Enterprise) binds roles; it needs roles:write, checked before the user is created. Optional data.attributes.account_type "service" creates a service account: send only name (and is_admin, role_ids); its email (svc-...@service-account.invalid) and API key are generated, the key is returned once in this response, and it has no password, Portal, Chat, teams or notifications (422 service_account otherwise). is_admin true needs a full administrator (403).
// @Tags users
// @Accept json
// @Produce json
// @Param user body UserInput true "User information"
// @Success 201 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users [post]
// @Security BearerAuth
func (a *API) createUser(c *gin.Context) {
	var input UserInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	accountType := bindAccountType(c)
	if err := a.validateUserInput(input, 0, accountType); err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	isAdmin := input.Data.Attributes.IsAdmin != nil && *input.Data.Attributes.IsAdmin
	// is_admin binds Administrator: only a full admin grants it.
	if isAdmin && !requireFullAdmin(c) {
		return
	}

	// Roles are checked before the user exists, so a caller without
	// roles:write is refused with nothing left behind.
	roleIDs := bindRoleIDs(c)
	if roleIDs != nil && !a.mayAssignRolesOnCreate(c, *roleIDs, isAdmin, accountType) {
		return
	}
	// Nor may the new user join a team, or get a role, beyond the caller's
	// own grants (E-H2).
	if roleIDs != nil && !a.mayAddUserRoles(c, 0, *roleIDs) {
		return
	}
	if !a.mayJoinGroups(c, input.Data.Attributes.Groups) {
		return
	}

	user, err := a.service.CreateUser(services.UserDTO{
		Email:                input.Data.Attributes.Email,
		Name:                 input.Data.Attributes.Name,
		Password:             input.Data.Attributes.Password,
		IsAdmin:              isAdmin,
		ShowChat:             input.Data.Attributes.ShowChat,
		ShowPortal:           input.Data.Attributes.ShowPortal,
		EmailVerified:        input.Data.Attributes.EmailVerified,
		NotificationsEnabled: input.Data.Attributes.NotificationsEnabled,
		AccessToSSOConfig:    input.Data.Attributes.AccessToSSOConfig,
		Groups:               input.Data.Attributes.Groups,
		AccountType:          accountType,
	})
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}
	// A service account's key is generated with it and shown this once.
	issuedKey := ""
	if user.IsServiceAccount() {
		issuedKey = user.APIKey
	}

	// Optional role assignment (Enterprise): role_ids on the same payload.
	if roleIDs != nil {
		if !a.reconcileUserRoles(c, user.ID, *roleIDs) {
			return
		}
		if fresh, err := a.service.GetUserByID(user.ID); err == nil {
			user = fresh
		}
	}

	resp := a.finishUser(c, serializeUser(user))
	if issuedKey != "" {
		resp.Attributes.APIKey = issuedKey
		resp.Attributes.APIKeyHint = ""
	}
	c.JSON(http.StatusCreated, gin.H{"data": resp})
}

// accountTypeInput is the optional account_type on a user payload: "" (a
// person) or "service" (a service account: API key only, generated email,
// no password, Portal, Chat, teams or notifications). It is bound
// separately from UserInput, like role_ids, so the shared input struct
// stays untouched. Set on create; an update naming a different type is
// refused.
type accountTypeInput struct {
	Data struct {
		Attributes struct {
			AccountType string `json:"account_type"`
		} `json:"attributes"`
	} `json:"data"`
}

func bindAccountType(c *gin.Context) string {
	var in accountTypeInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		return ""
	}
	return in.Data.Attributes.AccountType
}

// mayAssignRolesOnCreate checks, before a user is created, what
// reconcileUserRoles would refuse afterwards, so a refusal leaves no account
// (and no unseen API key) behind: role_ids needs Enterprise; unless it asks
// for nothing beyond what creation itself grants, roles:write; every role
// must exist; and the Owner role needs an Owner as the caller and is never a
// service account's. Returns false after writing the response.
func (a *API) mayAssignRolesOnCreate(c *gin.Context, roleIDs []uint, isAdmin bool, accountType string) bool {
	svc := a.service.Authz()
	if !svc.Enabled() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired(rbac.ErrEnterpriseFeature.Error()))
		return false
	}
	if (len(roleIDs) > 0 || isAdmin) && !authz.Can(c, authz.Write("roles")) {
		c.JSON(http.StatusForbidden, authz.Denied(authz.Write("roles")))
		return false
	}
	ctx := c.Request.Context()
	if len(roleIDs) == 0 {
		return true
	}
	// One query for every requested role.
	var roles []models.Role
	if err := a.service.DB.WithContext(ctx).Select("id", "slug").Where("id IN ?", roleIDs).Find(&roles).Error; err != nil {
		helpers.SendErrorResponse(c, err)
		return false
	}
	found := make(map[uint]string, len(roles))
	for _, r := range roles {
		found[r.ID] = r.Slug
	}
	wantsOwner := false
	for _, id := range roleIDs {
		slug, ok := found[id]
		if !ok {
			helpers.SendErrorResponse(c, helpers.NewUnprocessableEntityError(fmt.Sprintf("role %d does not exist", id), ""))
			return false
		}
		wantsOwner = wantsOwner || slug == models.SystemRoleOwner
	}
	if !wantsOwner {
		return true
	}
	if accountType == models.AccountTypeService {
		rbacErrorResponse(c, rbac.ErrServiceAccountOwner)
		return false
	}
	if actor, ok := auth.UserFromContext(c); ok {
		owner, err := svc.IsOwner(ctx, actor.ID)
		if err != nil {
			rbacErrorResponse(c, err)
			return false
		}
		if !owner {
			rbacErrorResponse(c, rbac.ErrOwnerRequired)
			return false
		}
	}
	return true
}

// @Summary Get a user by ID
// @Description Get details of a user by their ID
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /users/{id} [get]
// @Security BearerAuth
func (a *API) getUser(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	user, err := a.service.GetUserByID(uint(id), "Groups")
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "User not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishUser(c, serializeUser(user))})
}

// @Summary Update a user
// @Description Update an existing user's information. account_type cannot change; a service account's email and password cannot be set, nor Portal, Chat, notifications or teams (422). A password is not set here: a non-empty password is refused with 422 password_not_patchable naming POST /users/{id}/password and POST /users/{id}/password-reset. Changing is_admin, or any change to an administrator, needs a full administrator (403).
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Param user body UserInput true "Updated user information"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id} [patch]
// @Security BearerAuth
func (a *API) updateUser(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return
	}

	var input UserInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	// Groups are loaded so an omitted list is kept and an explicit [] can
	// clear it (unloaded, both compared equal to "no groups").
	user, err := a.service.GetUserByID(uint(id), "Groups")
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}
	// An omitted attribute keeps the stored value (96e).
	present, err := boundAttributeKeys(c)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	base := input.Data.Attributes
	base.Email = user.Email
	base.Name = user.Name
	base.ShowChat = user.ShowChat
	base.ShowPortal = user.ShowPortal
	base.EmailVerified = user.EmailVerified
	base.NotificationsEnabled = user.NotificationsEnabled
	base.AccessToSSOConfig = user.AccessToSSOConfig
	base.Groups = user.ExtractGroupIDs()
	// No path sets a service account's password.
	if _, ok := present["password"]; ok && user.IsServiceAccount() {
		helpers.SendErrorResponse(c, helpers.NewUnprocessableEntityError(
			"a service account has no password; it authenticates with its API key", services.ServiceAccountCode))
		return
	}
	// PATCH never set a password (it was dropped silently); say where it is
	// set instead, so a script that thought it was setting one finds out.
	if _, ok := present["password"]; ok && input.Data.Attributes.Password != "" {
		helpers.SendErrorResponse(c, helpers.NewUnprocessableEntityError(
			fmt.Sprintf("PATCH /users/%d does not change the password; use POST /users/%d/password to set it, or POST /users/%d/password-reset to email the user a reset link", id, id, id),
			PasswordNotPatchableCode))
		return
	}
	if err := patchOnto(&input.Data.Attributes, base, present); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	if err := a.validateUserInput(input, uint(id), user.AccountType); err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	// An omitted is_admin leaves the flag alone. The Enterprise UI manages
	// access through roles and never sends it.
	isAdmin := user.IsAdmin
	if input.Data.Attributes.IsAdmin != nil {
		isAdmin = *input.Data.Attributes.IsAdmin
	}

	// Only a full admin changes an administrator account or the is_admin
	// flag (in either direction).
	if (user.IsAdmin || isAdmin != user.IsAdmin) && !requireFullAdmin(c) {
		return
	}
	// Teams joined and roles added give no more than the caller holds
	// (E-H2); checked before anything is written.
	if !a.mayJoinGroups(c, newIDs(user.ExtractGroupIDs(), input.Data.Attributes.Groups)) {
		return
	}
	if roleIDs := bindRoleIDs(c); roleIDs != nil && !a.mayAddUserRoles(c, user.ID, *roleIDs) {
		return
	}
	actor, _ := auth.UserFromContext(c)

	updatedUser, err := a.service.UpdateUser(
		user,
		services.UserDTO{
			Email:                input.Data.Attributes.Email,
			Name:                 input.Data.Attributes.Name,
			IsAdmin:              isAdmin,
			ShowChat:             input.Data.Attributes.ShowChat,
			ShowPortal:           input.Data.Attributes.ShowPortal,
			EmailVerified:        input.Data.Attributes.EmailVerified,
			NotificationsEnabled: input.Data.Attributes.NotificationsEnabled,
			AccessToSSOConfig:    input.Data.Attributes.AccessToSSOConfig,
			Groups:               input.Data.Attributes.Groups,
			AccountType:          bindAccountType(c),
			Actor:                actor,
		},
	)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	// Optional role assignment (Enterprise): role_ids on the same payload.
	if roleIDs := bindRoleIDs(c); roleIDs != nil {
		if !a.reconcileUserRoles(c, updatedUser.ID, *roleIDs) {
			return
		}
		if fresh, err := a.service.GetUserByID(updatedUser.ID); err == nil {
			updatedUser = fresh
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishUser(c, serializeUser(updatedUser))})
}

// @Summary Delete a user
// @Description Delete a user by their ID
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id} [delete]
// @Security BearerAuth
func (a *API) deleteUser(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return
	}

	user, err := a.service.GetUserByID(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	if user.IsAdmin && !requireFullAdmin(c) {
		return
	}

	err = a.service.DeleteUser(user)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List all users with optional search filter
// @Description Get a list of all users, optionally filtered by search term
// @Tags users
// @Accept json
// @Produce json
// @Param search query string false "Search term for filtering users by email or name"
// @Param account_type query string false "service: service accounts only; user: people only"
// @Success 200 {array} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users [get]
// @Security BearerAuth
func (a *API) listUsers(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	sort := c.Query("sort")
	searchTerm := c.Query("search")
	excludeGroupID := c.Query("exclude_group_id")

	var excludeGroupIDInt int
	if excludeGroupID != "" {
		id, err := strconv.Atoi(excludeGroupID)
		if err == nil {
			excludeGroupIDInt = id
		}
	}

	params := services.ListUsersParams{
		Search:         searchTerm,
		ExcludeGroupID: excludeGroupIDInt,
		PageSize:       pageSize,
		PageNumber:     pageNumber,
		All:            all,
		Sort:           sort,
		AuthSource:     c.Query("auth_source"),
		HasAPIKey:      optionalBoolQuery(c, "has_api_key"),
		Disabled:       optionalBoolQuery(c, "disabled"),
	}
	// ?account_type=service lists service accounts, ?account_type=user
	// people; anything else (or nothing) lists both.
	switch c.Query("account_type") {
	case "service":
		t := models.AccountTypeService
		params.AccountType = &t
	case "user":
		t := models.AccountTypeUser
		params.AccountType = &t
	}

	users, totalCount, totalPages, err := a.service.ListUsers(params)
	if errors.Is(err, models.ErrInvalidSort) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": a.finishUsers(c, serializeUsers(users))})
}

func serializeUser(user *models.User) UserResponse {
	response := UserResponse{
		Type: "users",
		ID:   strconv.FormatUint(uint64(user.ID), 10),
		Attributes: UserAttributes{
			Email:                user.Email,
			Name:                 user.Name,
			IsAdmin:              user.IsAdmin,
			ShowChat:             user.ShowChat,
			ShowPortal:           user.ShowPortal,
			EmailVerified:        user.EmailVerified,
			// The key itself is never serialized: only the response that
			// issues it (create, roll) carries it, once (.45). Every other
			// payload shows the last four characters.
			APIKeyHint:           apiKeyHint(user.APIKey),
			HasAPIKey:            user.APIKey != "",
			NotificationsEnabled: user.NotificationsEnabled,
			AccessToSSOConfig:    user.AccessToSSOConfig,
			Role:                 user.GetRole(),
			AccountType:          user.AccountType,
			AuthSource:           user.AuthSource,
			SSOProfileID:         user.SSOProfileID,
			LastLoginAt:          user.LastLoginAt,
			LastLoginMethod:      user.LastLoginMethod,
			APIKeyLastUsedAt:     user.APIKeyLastUsedAt,
			Disabled:             user.Disabled,
			DisabledAt:           user.DisabledAt,
			BudgetTeamID:         user.BudgetTeamID,
		},
	}

	if len(user.Groups) > 0 {
		response.Attributes.Groups = serializeGroups(user.Groups)
	}

	return response
}

func serializeUsers(users models.Users) []UserResponse {
	result := make([]UserResponse, len(users))
	for i := range users {
		result[i] = serializeUser(&users[i])
	}
	return result
}

// @Summary Get user accessible catalogues
// @Description Get a list of all catalogues accessible to a user
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserAccessibleCataloguesResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id}/catalogues [get]
// @Security BearerAuth
func (a *API) getUserAccessibleCatalogues(c *gin.Context) {
	userID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	catalogues, err := a.service.GetUserAccessibleCatalogues(uint(userID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	response := UserAccessibleCataloguesResponse{
		Type: "user_accessible_catalogues",
		ID:   strconv.FormatUint(userID, 10),
		Attributes: struct {
			Catalogues []CatalogueResponse `json:"catalogues"`
		}{
			Catalogues: serializeCatalogues(catalogues),
		},
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// optionalBoolQuery parses a tri-state query flag: absent → nil, otherwise
// the parsed bool (unparseable values are treated as absent).
func optionalBoolQuery(c *gin.Context, name string) *bool {
	v := c.Query(name)
	if v == "" {
		return nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil
	}
	return &b
}

// userMayHoldAPIKey applies the ALLOW_SSO_USER_API_KEYS policy: an
// externally managed account (identity provider or embedding host) holds no
// credential the external system cannot revoke, unless the operator has
// opted in. Shared by the admin route and the
// self-service route so both refuse the same users.
func (a *API) userMayHoldAPIKey(user *models.User) bool {
	return !user.IsExternallyManaged() || a.auth.Config.AllowSSOUserAPIKeys
}

// errSSOUserAPIKeysForbidden is the 403 both roll routes return.
func errSSOUserAPIKeysForbidden() helpers.ErrorResponse {
	return helpers.NewForbiddenError(
		"API keys are not issued to SSO-provisioned users (set ALLOW_SSO_USER_API_KEYS=true to permit this)")
}

// @Summary Roll API Key
// @Description Issue a new API key for a user, replacing any existing one. Refused for SSO-provisioned users unless ALLOW_SSO_USER_API_KEYS is set. An administrator's key needs a full administrator (403).
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id}/roll-api-key [post]
// @Security BearerAuth
func (a *API) rollUserAPIKey(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return
	}

	user, err := a.service.GetUserByID(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("User not found"))
		return
	}
	// The new key is returned to the caller: rolling an administrator's
	// key would hand over the account.
	if user.IsAdmin && !requireFullAdmin(c) {
		return
	}

	// An identity-provider account holds no credential the provider cannot
	// revoke, unless the operator has opted in.
	if !a.userMayHoldAPIKey(user) {
		helpers.SendErrorResponse(c, errSSOUserAPIKeysForbidden())
		return
	}

	key, err := a.service.GenerateAPIKeyForUser(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	user, err = a.service.GetUserByID(uint(id), "Groups")
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	// The freshly rolled key is returned once, to whoever rolled it.
	resp := a.finishUser(c, serializeUser(user))
	resp.Attributes.APIKey = key
	resp.Attributes.APIKeyHint = ""
	c.JSON(http.StatusOK, gin.H{"data": resp})
}

// @Summary Revoke API Key
// @Description Clear a user's API key. The key stops working immediately; the user shows as having none issued. An administrator's key needs a full administrator (403).
// @Tags users
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id}/api-key [delete]
// @Security BearerAuth
func (a *API) revokeUserAPIKey(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return
	}

	target, err := a.service.GetUserByID(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("User not found"))
		return
	}
	if target.IsAdmin && !requireFullAdmin(c) {
		return
	}

	if err := a.service.RevokeAPIKeyForUser(uint(id)); err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	user, err := a.service.GetUserByID(uint(id), "Groups")
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishUser(c, serializeUser(user))})
}

// @Summary Disable user
// @Description Switch a user account off. Every authentication path (session, API key, password, SSO, OAuth) refuses the user until re-enabled; the live session is dropped and the credentials of apps the user owns are deactivated.
// @Tags users
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /users/{id}/disable [post]
// @Security BearerAuth
func (a *API) disableUser(c *gin.Context) {
	a.setUserDisabled(c, true)
}

// @Summary Enable user
// @Description Switch a disabled user account back on. App credentials deactivated by the disable are not re-activated.
// @Tags users
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /users/{id}/enable [post]
// @Security BearerAuth
func (a *API) enableUser(c *gin.Context) {
	a.setUserDisabled(c, false)
}

func (a *API) setUserDisabled(c *gin.Context, disabled bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return
	}

	var actorID uint
	if actor, ok := auth.UserFromContext(c); ok {
		actorID = actor.ID
	}

	target, err := a.service.GetUserByID(uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("User not found"))
		return
	}
	if target.IsAdmin && !requireFullAdmin(c) {
		return
	}

	user, err := a.service.SetUserDisabled(actorID, uint(id), disabled)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishUser(c, serializeUser(user))})
}

// PasswordNotPatchableCode is the code of the 422 for a password sent to
// PATCH /users/{id}.
const PasswordNotPatchableCode = "password_not_patchable"

// adminPasswordTarget resolves the target of the admin password actions
// and checks the caller may act on it; it writes the error response and
// returns nil when not.
func (a *API) adminPasswordTarget(c *gin.Context) (*models.User, *models.User) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid user ID"))
		return nil, nil
	}
	actor, ok := auth.UserFromContext(c)
	if !ok {
		helpers.SendErrorResponse(c, helpers.NewUnauthorizedError("User not authenticated"))
		return nil, nil
	}
	target, err := a.service.AdminPasswordTarget(c.Request.Context(), actor.ID, uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return nil, nil
	}
	if target.IsAdmin && !requireFullAdmin(c) {
		return nil, nil
	}
	return actor, target
}

// @Summary Set a user's password
// @Description An administrator sets another user's password (or their own). The password must meet the password policy (see /auth/config password_policy); otherwise 400 with the policy message and nothing changes. The user's live session and any pending reset token end; the API key is kept. When callers set their own password over a session, the session is re-issued so they stay signed in. Refused with 422 for a service account (service_account) and a host user (host_user); SSO-provisioned users may be given a password. Only an Owner (without roles, the Super Admin) can set an Owner's password (403). Administrator targets need a full administrator.
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Param body body SetUserPasswordInput true "New password"
// @Success 200 {object} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Router /users/{id}/password [post]
// @Security BearerAuth
func (a *API) setUserPassword(c *gin.Context) {
	var input SetUserPasswordInput
	if err := c.ShouldBindJSON(&input); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	actor, target := a.adminPasswordTarget(c)
	if target == nil {
		return
	}
	password := input.Data.Attributes.Password
	if err := auth.ValidatePassword(password); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	user, err := a.service.SetUserPassword(actor.ID, target.ID, password)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}
	slog.Info("Administrator set a user's password", "actor_id", actor.ID, "user_id", target.ID, "auth_source", target.AuthSource)

	// Setting your own password ends your session with the others; over a
	// session, issue a new one so the caller stays signed in.
	if actor.ID == target.ID && c.GetString(auth.AuthMethodKey) == auth.AuthMethodSession && a.auth != nil {
		fresh, err := a.service.GetUserByID(actor.ID)
		if err == nil {
			err = a.auth.SetUserSession(c, fresh)
		}
		if err != nil {
			helpers.SendErrorResponse(c, err)
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishUser(c, serializeUser(user))})
}

// @Summary Send a user a password reset email
// @Description Sends the user the same reset link as /auth/forgot-password, so the administrator never knows the new password. The password does not change until the user follows the link. Refused with 422 for a service account (service_account), a host user (host_user) and a disabled user (user_disabled). Only an Owner (without roles, the Super Admin) can send an Owner a reset email (403). Administrator targets need a full administrator.
// @Tags users
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} map[string]string
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id}/password-reset [post]
// @Security BearerAuth
func (a *API) sendUserPasswordReset(c *gin.Context) {
	actor, target := a.adminPasswordTarget(c)
	if target == nil {
		return
	}
	if target.Disabled {
		helpers.SendErrorResponse(c, helpers.NewUnprocessableEntityError(
			"a disabled user cannot reset their password; enable the account first", services.UserDisabledCode))
		return
	}
	if err := a.auth.ResetPassword(target.Email); err != nil {
		slog.Error("Failed to send a password reset email", "user_id", target.ID, "error", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to send the password reset email"))
		return
	}
	slog.Info("Administrator sent a password reset email", "actor_id", actor.ID, "user_id", target.ID)
	c.JSON(http.StatusOK, gin.H{"message": "Password reset email sent"})
}

// @Summary Skip user quick start wizard
// @Description Set a user's skip_quick_start flag to true
// @Tags users
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {object} string
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{id}/skip-quick-start [post]
// @Security BearerAuth
func (a *API) skipUserQuickStart(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	err = a.service.SkipQuickStartForUser(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "success"})
}
