package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/gin-gonic/gin"
)

// --- Admin: /api/v1/mcp-credentials ---

// listMCPCredentials godoc
// @Summary List Tyk keys minted for Apps
// @Tags TykMCP
// @Produce json
// @Param app_id query int false "App"
// @Param connection_id query int false "Connection"
// @Param server_id query int false "Apps bound to this MCP server"
// @Param status query string false "status"
// @Param drift query string false "drift"
// @Param page query int false "page"
// @Param page_size query int false "page size"
// @Success 200 {object} tykmcp.CredentialList
// @Router /mcp-credentials [get]
func (a *API) listMCPCredentials(c *gin.Context) {
	f := tykmcp.CredentialFilter{Status: strings.TrimSpace(c.Query("status")), Drift: strings.TrimSpace(c.Query("drift"))}
	var ok bool
	if f.AppID, ok = queryUint(c, "app_id"); !ok {
		webhookBadRequest(c, "invalid app_id")
		return
	}
	if f.ConnectionID, ok = queryUint(c, "connection_id"); !ok {
		webhookBadRequest(c, "invalid connection_id")
		return
	}
	if f.ServerID, ok = queryUint(c, "server_id"); !ok {
		webhookBadRequest(c, "invalid server_id")
		return
	}
	if v := c.Query("page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			f.Page = n
		} else {
			webhookBadRequest(c, "invalid page")
			return
		}
	}
	if v := c.Query("page_size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= tykmcp.MaxPageSize {
			f.PageSize = n
		} else {
			webhookBadRequest(c, "invalid page_size")
			return
		}
	}
	// Only credentials of Apps the caller may see (ScopeWorkspaceParent).
	if f.AppScopes, ok = a.parentAppScopes(c, "mcp-credentials"); !ok {
		return
	}
	list, err := a.tykMCPService().ListCredentials(c.Request.Context(), f)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to list credentials")
		return
	}
	c.JSON(http.StatusOK, list)
}

// getMCPCredential godoc
// @Summary Get one minted credential (never the key)
// @Tags TykMCP
// @Produce json
// @Param id path string true "Credential ID"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /mcp-credentials/{id} [get]
func (a *API) getMCPCredential(c *gin.Context) {
	view, err := a.tykMCPService().GetCredential(c.Request.Context(), c.Param("id"))
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to get credential")
		return
	}
	c.JSON(http.StatusOK, view)
}

// mintMCPCredential godoc
// @Summary Mint a Tyk key for an App on a connection (administrator)
// @Description The key is returned exactly once in this response and never stored.
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param body body tykmcp.MintInput true "App and connection"
// @Success 201 {object} tykmcp.MintedCredential
// @Failure 422 {object} models.ErrorResponse
// @Router /mcp-credentials [post]
func (a *API) mintMCPCredential(c *gin.Context) {
	actor, ok := requireTykMCPActor(c, "mcp-credentials")
	if !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	var in tykmcp.MintInput
	if err := c.ShouldBindJSON(&in); err != nil || in.AppID == 0 || in.ConnectionID == 0 {
		webhookBadRequest(c, "app_id and connection_id are required")
		return
	}
	// Minting is an action on the App's credentials: execute in the App's
	// Workspace; an App the caller cannot see answers as a missing one.
	if a.workspaceCheckMode(c) != workspaceOpen {
		// One read of the App's Workspace for both checks.
		ws, found, err := a.storedWorkspaceID(&models.App{}, in.AppID)
		if err != nil {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
			c.Abort()
			return
		}
		if !found {
			appNotFound(c)
			c.Abort()
			return
		}
		if !a.requireOnWorkspace(c, ws, authz.Execute("mcp-credentials"), appNotFound) {
			return
		}
		if !a.scopeMCPCredentialActor(c, &actor, func() (uint, bool, error) { return ws, true, nil }) {
			return
		}
	}
	minted, err := a.tykMCPService().MintCredential(c.Request.Context(), actor, in)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to mint credential")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, minted)
}

type mcpCredentialActionInput struct {
	Reason string `json:"reason"`
	// KeyDeletedInTyk is for a revoke only: see revokeMCPCredential.
	KeyDeletedInTyk bool `json:"key_deleted_in_tyk"`
}

func (a *API) credentialAction(c *gin.Context, fallback string, fn func(actor tykmcp.Actor, id string, reason string) (*models.MCPCredentialResponse, error)) {
	a.credentialActionInput(c, fallback, func(actor tykmcp.Actor, id string, in mcpCredentialActionInput) (*models.MCPCredentialResponse, error) {
		return fn(actor, id, in.Reason)
	})
}

func (a *API) credentialActionInput(c *gin.Context, fallback string, fn func(actor tykmcp.Actor, id string, in mcpCredentialActionInput) (*models.MCPCredentialResponse, error)) {
	actor, ok := requireTykMCPActor(c, "mcp-credentials")
	if !ok {
		return
	}
	var in mcpCredentialActionInput
	if err := bindOptionalJSON(c, &in); err != nil {
		webhookBadRequest(c, "invalid request body")
		return
	}
	reason, ok := cleanReason(in.Reason, 255)
	if !ok {
		webhookBadRequest(c, "reason is too long")
		return
	}
	if !a.scopeMCPCredentialActor(c, &actor, func() (uint, bool, error) { return a.mcpCredentialAppWorkspace(c) }) {
		return
	}
	in.Reason = reason
	view, err := fn(actor, c.Param("id"), in)
	if err != nil {
		tykMCPErrorResponse(c, err, fallback)
		return
	}
	c.JSON(http.StatusOK, view)
}

// rotateMCPCredential godoc
// @Summary Rotate a minted credential: mint a new key, revoke the old one
// @Tags TykMCP
// @Produce json
// @Param id path string true "Credential ID"
// @Success 201 {object} tykmcp.MintedCredential
// @Router /mcp-credentials/{id}/rotate [post]
func (a *API) rotateMCPCredential(c *gin.Context) {
	actor, ok := requireTykMCPActor(c, "mcp-credentials")
	if !ok {
		return
	}
	if !a.scopeMCPCredentialActor(c, &actor, func() (uint, bool, error) { return a.mcpCredentialAppWorkspace(c) }) {
		return
	}
	minted, err := a.tykMCPService().RotateCredential(c.Request.Context(), actor, c.Param("id"))
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to rotate credential")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, minted)
}

// suspendMCPCredential godoc
// @Summary Switch a minted key off on the Dashboard
// @Description tyk_confirmed says whether Tyk has confirmed that the key is off. False means that it may still work: last_error says why, and AI Studio tries again with every sync.
// @Tags TykMCP
// @Param id path string true "Credential ID"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /mcp-credentials/{id}/suspend [post]
func (a *API) suspendMCPCredential(c *gin.Context) {
	a.credentialAction(c, "Failed to suspend credential", func(actor tykmcp.Actor, id, reason string) (*models.MCPCredentialResponse, error) {
		return a.tykMCPService().SuspendCredential(c.Request.Context(), actor, id, reason)
	})
}

// resumeMCPCredential godoc
// @Summary Switch a suspended key back on
// @Tags TykMCP
// @Param id path string true "Credential ID"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /mcp-credentials/{id}/resume [post]
func (a *API) resumeMCPCredential(c *gin.Context) {
	a.credentialAction(c, "Failed to resume credential", func(actor tykmcp.Actor, id, _ string) (*models.MCPCredentialResponse, error) {
		return a.tykMCPService().ResumeCredential(c.Request.Context(), actor, id)
	})
}

// revokeMCPCredential godoc
// @Summary Revoke a minted key
// @Description tyk_confirmed says whether Tyk has confirmed that the key is off. False means that it may still work: last_error says why, and AI Studio tries again with every sync. If Tyk refuses, the answer is an error and the credential stays live, with revoke_mode requested, until a sync succeeds. key_deleted_in_tyk closes a credential whose stored key id AI Studio can no longer decrypt, without asking Tyk: it confirms that the key was deleted there. For any other credential it is refused with 409.
// @Tags TykMCP
// @Param id path string true "Credential ID"
// @Param request body mcpCredentialActionInput false "Reason and confirmation"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /mcp-credentials/{id}/revoke [post]
func (a *API) revokeMCPCredential(c *gin.Context) {
	a.credentialActionInput(c, "Failed to revoke credential", func(actor tykmcp.Actor, id string, in mcpCredentialActionInput) (*models.MCPCredentialResponse, error) {
		svc := a.tykMCPService()
		if !in.KeyDeletedInTyk {
			return svc.RevokeCredential(c.Request.Context(), actor, id, in.Reason)
		}
		return svc.CloseCredential(c.Request.Context(), actor, id, in.Reason)
	})
}

// applyMCPCredentialDrift godoc
// @Summary Apply a pending widening policy change to a key
// @Tags TykMCP
// @Param id path string true "Credential ID"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /mcp-credentials/{id}/apply-drift [post]
func (a *API) applyMCPCredentialDrift(c *gin.Context) {
	a.credentialAction(c, "Failed to apply change", func(actor tykmcp.Actor, id, _ string) (*models.MCPCredentialResponse, error) {
		return a.tykMCPService().ApplyDrift(c.Request.Context(), actor, id)
	})
}

// getMCPAccessReport godoc
// @Summary Who has access to which MCP server
// @Tags TykMCP
// @Produce json
// @Param connection query int false "Connection"
// @Param server query int false "MCP server"
// @Param user query int false "User"
// @Param app query int false "App"
// @Param include_revoked query bool false "include closed grants"
// @Success 200 {array} tykmcp.AccessReportRow
// @Router /mcp-access-report [get]
func (a *API) getMCPAccessReport(c *gin.Context) {
	f := tykmcp.ReportFilter{IncludeRevoked: c.Query("include_revoked") == "true"}
	var ok bool
	for name, dst := range map[string]*uint{"connection": &f.ConnectionID, "server": &f.ServerID, "user": &f.UserID, "app": &f.AppID} {
		if *dst, ok = queryUint(c, name); !ok {
			webhookBadRequest(c, "invalid "+name)
			return
		}
	}
	if f.AppScopes, ok = a.parentAppScopes(c, "mcp-credentials"); !ok {
		return
	}
	rows, err := a.tykMCPService().AccessReport(c.Request.Context(), f)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to build the access report")
		return
	}
	if rows == nil {
		rows = []tykmcp.AccessReportRow{}
	}
	c.JSON(http.StatusOK, rows)
}

// --- Portal: /common/apps/:id/mcp/credentials ---

// portalAppForMCP loads the App and checks the caller owns it (or is an admin).
func (a *API) portalAppForMCP(c *gin.Context) (*models.App, *models.User, bool) {
	user, ok := portalUser(c)
	if !ok {
		return nil, nil, false
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "Invalid app ID")
		return nil, nil, false
	}
	app, err := a.service.GetAppByID(uint(id))
	if err != nil || (!app.OwnedBy(user.ID) && !user.IsAdmin) {
		simpleError(c, http.StatusNotFound, "Not Found", "App not found")
		return nil, nil, false
	}
	return app, user, true
}

type portalMintInput struct {
	ConnectionID uint `json:"connection_id"`
}

// mintUserAppMCPCredential godoc
// @Summary Request a Tyk access key for one of my apps
// @Description Mints a key for the App on the given connection. The key is shown once.
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Param body body portalMintInput true "Connection"
// @Success 201 {object} tykmcp.MintedCredential
// @Router /common/apps/{id}/mcp/credentials [post]
func (a *API) mintUserAppMCPCredential(c *gin.Context) {
	app, user, ok := a.portalAppForMCP(c)
	if !ok {
		return
	}
	var in portalMintInput
	if err := c.ShouldBindJSON(&in); err != nil || in.ConnectionID == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "connection_id is required")
		return
	}
	actor := tykmcp.Actor{UserID: user.ID, Email: user.Email, Name: user.Name}
	minted, err := a.tykMCPService().MintCredential(c.Request.Context(), actor, tykmcp.MintInput{AppID: app.ID, ConnectionID: in.ConnectionID})
	if err != nil {
		portalMCPErrorResponse(c, err, "Failed to mint credential")
		return
	}
	minted.Credential = portalCredential(minted.Credential)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, minted)
}

type portalAggregatorInput struct {
	// Enabled turns the aggregator on or off; required.
	Enabled *bool `json:"enabled"`
}

// setUserAppMCPAggregator godoc
// @Summary Turn the Tyk MCP aggregator of one of my apps on or off
// @Description On creates one MCP endpoint on the connection for the App's servers there, or saves it again with the App's current servers; off removes it. The App's key on the connection is updated to match. A server whose proxy has to be changed first is left out, unless the caller may push that server. Needs Tyk 5.17 (the mcp_aggregator capability).
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Param connectionId path int true "Tyk connection ID"
// @Param body body portalAggregatorInput true "On or off"
// @Success 200 {object} tykmcp.AppAggregatorView
// @Success 204 "Removed"
// @Failure 400 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 409 {object} models.ErrorResponse
// @Failure 422 {object} models.ErrorResponse
// @Failure 502 {object} models.ErrorResponse
// @Router /common/apps/{id}/mcp/aggregators/{connectionId} [put]
func (a *API) setUserAppMCPAggregator(c *gin.Context) {
	app, user, ok := a.portalAppForMCP(c)
	if !ok {
		return
	}
	connectionID, err := strconv.ParseUint(c.Param("connectionId"), 10, 32)
	if err != nil || connectionID == 0 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "Invalid connection ID")
		return
	}
	var in portalAggregatorInput
	if err := c.ShouldBindJSON(&in); err != nil || in.Enabled == nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "enabled is required")
		return
	}
	actor := tykmcp.Actor{UserID: user.ID, Email: user.Email, Name: user.Name}
	view, err := a.setAppAggregator(c, actor, app.ID, uint(connectionID), *in.Enabled)
	if err != nil {
		portalMCPErrorResponse(c, err, "Failed to update the MCP aggregator")
		return
	}
	if view == nil {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, view)
}

// setAppAggregator saves an aggregator with the caller's own rights: owning
// the App is not enough to change a server's proxy, which other Apps use too.
// That takes the permission to push the server, in the server's Workspace.
func (a *API) setAppAggregator(c *gin.Context, actor tykmcp.Actor, appID, connectionID uint, enabled bool) (*tykmcp.AppAggregatorView, error) {
	svc, ok := a.tykMCPService().(tykmcp.AggregatorPreparer)
	if !ok {
		return a.tykMCPService().SetAppAggregator(c.Request.Context(), actor, appID, connectionID, enabled)
	}
	// Not holdsIn: that allows a /common request without an authorization
	// context, and CanIn then goes by the user.
	mayChange := func(workspaceID uint) bool {
		if workspaceID == 0 {
			def, err := a.service.DefaultWorkspaceID()
			if err != nil {
				return false
			}
			workspaceID = def
		}
		return authz.CanIn(c, workspaceID, authz.Execute("mcp-servers"))
	}
	return svc.SetAppAggregatorAs(c.Request.Context(), actor, appID, connectionID, enabled, mayChange)
}

// portalCredentialOwned checks the credential belongs to the caller's App.
func (a *API) portalCredentialOwned(c *gin.Context, app *models.App) (string, bool) {
	cid := c.Param("cid")
	view, err := a.tykMCPService().GetCredential(c.Request.Context(), cid)
	if err != nil || view.AppID != app.ID {
		simpleError(c, http.StatusNotFound, "Not Found", "Credential not found")
		return "", false
	}
	return cid, true
}

// rotateUserAppMCPCredential godoc
// @Summary Rotate the Tyk access key of one of my apps
// @Tags common
// @Produce json
// @Param id path int true "App ID"
// @Param cid path string true "Credential ID"
// @Success 201 {object} tykmcp.MintedCredential
// @Router /common/apps/{id}/mcp/credentials/{cid}/rotate [post]
func (a *API) rotateUserAppMCPCredential(c *gin.Context) {
	app, user, ok := a.portalAppForMCP(c)
	if !ok {
		return
	}
	cid, ok := a.portalCredentialOwned(c, app)
	if !ok {
		return
	}
	actor := tykmcp.Actor{UserID: user.ID, Email: user.Email, Name: user.Name}
	minted, err := a.tykMCPService().RotateCredential(c.Request.Context(), actor, cid)
	if err != nil {
		portalMCPErrorResponse(c, err, "Failed to rotate credential")
		return
	}
	minted.Credential = portalCredential(minted.Credential)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, minted)
}

// revokeUserAppMCPCredential godoc
// @Summary Revoke the Tyk access key of one of my apps
// @Tags common
// @Produce json
// @Param id path int true "App ID"
// @Param cid path string true "Credential ID"
// @Success 200 {object} models.MCPCredentialResponse
// @Router /common/apps/{id}/mcp/credentials/{cid}/revoke [post]
func (a *API) revokeUserAppMCPCredential(c *gin.Context) {
	app, user, ok := a.portalAppForMCP(c)
	if !ok {
		return
	}
	cid, ok := a.portalCredentialOwned(c, app)
	if !ok {
		return
	}
	actor := tykmcp.Actor{UserID: user.ID, Email: user.Email, Name: user.Name}
	view, err := a.tykMCPService().RevokeCredential(c.Request.Context(), actor, cid, "revoked by the app owner")
	if err != nil {
		portalMCPErrorResponse(c, err, "Failed to revoke credential")
		return
	}
	c.JSON(http.StatusOK, portalCredential(*view))
}

// mcpCredentialNotFound is the MCP credential routes' not-found answer, also
// given for a credential whose App the caller may not see.
func mcpCredentialNotFound(c *gin.Context) { tykMCPErrorResponse(c, tykmcp.ErrNotFound, "") }

// scopeMCPCredentialActor narrows actor.CanExecute (widening changes apply
// without review) to the execute permission in the App's Workspace, which
// appWorkspace reads, instead of anywhere. A credential with no live App
// keeps the global check.
func (a *API) scopeMCPCredentialActor(c *gin.Context, actor *tykmcp.Actor, appWorkspace func() (uint, bool, error)) bool {
	if a.workspaceCheckMode(c) != workspaceCheck {
		return true
	}
	ws, found, err := appWorkspace()
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		c.Abort()
		return false
	}
	if found {
		actor.CanExecute = a.holdsIn(c, ws, authz.Execute("mcp-credentials"))
	}
	return true
}

// mcpCredentialAppWorkspace is the Workspace of the MCP credential's App,
// as onAppCredential already read it for this request (a lookup only when
// it did not run).
func (a *API) mcpCredentialAppWorkspace(c *gin.Context) (uint, bool, error) {
	if ca, ok := credentialAppFromContext(c); ok {
		return ca.workspaceID, ca.found, nil
	}
	ws, _, appFound, err := a.appWorkspaceOfMCPCredential(c.Param("id"))
	return ws, appFound, err
}
