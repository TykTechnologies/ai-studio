package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// maxRegisterDiscoveredTools bounds RegisterInput.DiscoveredTools: tool
// discovery lists at most this many (mcpintrospect's default cap).
const maxRegisterDiscoveredTools = 1000

func isDryRun(c *gin.Context) bool {
	v, _ := strconv.ParseBool(c.Query("dry_run"))
	return v
}

// registerMCPServer godoc
// @Summary Create an MCP proxy on the Tyk Dashboard (full-mode connections)
// @Description With ?dry_run=1 the Dashboard validates the rendered definition and a masked preview is returned; otherwise the proxy is created and catalogued.
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param dry_run query bool false "validate only"
// @Param body body tykmcp.RegisterInput true "Proxy to create"
// @Success 200 {object} tykmcp.RegisterPreview "dry run"
// @Success 201 {object} models.MCPServerResponse
// @Router /mcp-servers/register [post]
func (a *API) registerMCPServer(c *gin.Context) {
	actor, ok := requireTykMCPActor(c, "mcp-servers")
	if !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	var in tykmcp.RegisterInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil || in.ConnectionID == 0 {
		webhookBadRequest(c, "connection_id and the proxy fields are required")
		return
	}
	// The Workspace the catalogued server lands in (decision D5): an
	// optional top-level workspace_id.
	var probe struct {
		WorkspaceID *uint `json:"workspace_id"`
	}
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		webhookBadRequest(c, "workspace_id must be a Workspace id")
		return
	}
	if actor.WorkspaceID, ok = a.resolveCreateWorkspace(c, "mcp-servers", probe.WorkspaceID); !ok {
		return
	}
	if _, ok := allowInternalHostUpdate(c, false, in.AllowInternalHost, false); !ok {
		return
	}
	// jwt_policy_id hands every validated OAuth 2.1 token an existing Tyk
	// policy's access rights, so only an administrator may pick it; left
	// unset, Studio creates and owns a policy for the proxy alone.
	if strings.TrimSpace(in.JWTPolicyID) != "" &&
		!requireInternalHostAdmin(c, "Only an administrator may set jwt_policy_id (the access policy for OAuth 2.1 tokens)") {
		return
	}
	if !mayAcceptUpstreamAudiences(c, in.AcceptedUpstreamAudiences) {
		return
	}
	// The wizard's discovery list is capped where it is listed (1,000
	// tools); a longer one did not come from it.
	if len(in.DiscoveredTools) > maxRegisterDiscoveredTools {
		webhookBadRequest(c, fmt.Sprintf("discovered_tools lists more than %d tools", maxRegisterDiscoveredTools))
		return
	}
	dryRun := isDryRun(c)
	preview, srv, err := a.tykMCPService().RegisterServer(c.Request.Context(), actor, in, dryRun)
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
	}
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to register MCP server")
		return
	}
	if dryRun {
		c.JSON(http.StatusOK, preview)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"server": srv, "warnings": preview.Warnings, "endpoint_url": preview.EndpointURL})
}

// mayAcceptUpstreamAudiences refuses names of upstream audiences from anybody
// but an administrator, in a dry run as well: they let clients in with tokens
// that were issued for the upstream. Without names, a dry run tells anybody
// who may register or push what has to be accepted.
func mayAcceptUpstreamAudiences(c *gin.Context, names []string) bool {
	return len(names) == 0 ||
		requireInternalHostAdmin(c, "Only an administrator may set accepted_upstream_audiences (the server also accepts tokens issued for the upstream)")
}

// discoverMCPServerTools godoc
// @Summary List the tools a remote MCP server offers
// @Description Studio calls the upstream's tools/list (at the upstream base URL plus /mcp, as the Tyk Gateway will) so the registration wizard can offer the tools for the allow-list. The auth value is used for this call only and never stored. Subject to the Tyk MCP outbound URL policy.
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param body body tykmcp.DiscoverToolsInput true "Upstream to introspect"
// @Success 200 {object} tykmcp.DiscoverToolsResult
// @Router /mcp-servers/discover-tools [post]
func (a *API) discoverMCPServerTools(c *gin.Context) {
	if _, ok := requireTykMCPActor(c, "mcp-servers"); !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	var in tykmcp.DiscoverToolsInput
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.UpstreamURL) == "" {
		webhookBadRequest(c, "upstream_url is required")
		return
	}
	if _, ok := allowInternalHostUpdate(c, false, &in.AllowInternalHost, false); !ok {
		return
	}
	res, err := a.tykMCPService().DiscoverUpstreamTools(c.Request.Context(), in)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to list the MCP server's tools")
		return
	}
	c.JSON(http.StatusOK, res)
}

// pushMCPServer godoc
// @Summary Replace a server's definition on the Tyk Dashboard
// @Description Checks the live hash, restores masked secrets from the live document, then updates. ?dry_run=1 validates only.
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param id path int true "Server ID"
// @Param dry_run query bool false "validate only"
// @Param body body tykmcp.PushInput true "Edited definition"
// @Success 200 {object} models.MCPServerResponse
// @Router /mcp-servers/{id}/push [post]
func (a *API) pushMCPServer(c *gin.Context) {
	actor, ok := a.requireTykMCPServerActor(c)
	if !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	var in tykmcp.PushInput
	if err := c.ShouldBindJSON(&in); err != nil || len(in.Definition) == 0 {
		webhookBadRequest(c, "definition is required")
		return
	}
	if !mayAcceptUpstreamAudiences(c, in.AcceptedUpstreamAudiences) {
		return
	}
	dryRun := isDryRun(c)
	preview, srv, err := a.tykMCPService().PushServer(c.Request.Context(), actor, id, in, dryRun)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to push MCP server definition")
		return
	}
	if dryRun {
		c.JSON(http.StatusOK, preview)
		return
	}
	c.JSON(http.StatusOK, gin.H{"server": srv, "warnings": preview.Warnings, "endpoint_url": preview.EndpointURL})
}

// getMCPServerAggregatorPreparation godoc
// @Summary Whether an MCP server has to be prepared for aggregators
// @Description An App's Tyk MCP aggregator can only call a server whose proxy answers at its listen path. needed says that AI Studio can change the proxy; reason says why it cannot.
// @Tags TykMCP
// @Produce json
// @Param id path int true "Server ID"
// @Success 200 {object} tykmcp.AggregatorPreparation
// @Failure 404 {object} models.ErrorResponse
// @Router /mcp-servers/{id}/prepare-aggregator [get]
func (a *API) getMCPServerAggregatorPreparation(c *gin.Context) {
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	svc, ok := a.tykMCPService().(tykmcp.AggregatorPreparer)
	if !ok {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	needed, reason, err := svc.AggregatorPreparation(c.Request.Context(), id)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to check the MCP server")
		return
	}
	c.JSON(http.StatusOK, tykmcp.AggregatorPreparation{Needed: needed, Reason: reason})
}

// prepareMCPServerForAggregators godoc
// @Summary Prepare an MCP server for aggregators
// @Description Moves the server's MCP endpoint into its proxy's listen path and upstream URL in Tyk. Clients keep their URL; the listen path without /mcp answers 404 afterwards. This affects every App that uses the server and cannot be undone in AI Studio. The server then joins the aggregators that wait for it. Needs the permission to push the server.
// @Tags TykMCP
// @Produce json
// @Param id path int true "Server ID"
// @Success 200 {object} models.MCPServerResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 409 {object} models.ErrorResponse
// @Failure 422 {object} models.ErrorResponse
// @Router /mcp-servers/{id}/prepare-aggregator [post]
func (a *API) prepareMCPServerForAggregators(c *gin.Context) {
	actor, ok := a.requireTykMCPServerActor(c)
	if !ok {
		return
	}
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	svc, ok := a.tykMCPService().(tykmcp.AggregatorPreparer)
	if !ok {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	srv, err := svc.PrepareForAggregators(c.Request.Context(), actor, id)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to prepare the MCP server for aggregators")
		return
	}
	c.JSON(http.StatusOK, srv)
}

// listTykSourceAPIs godoc
// @Summary Tyk OAS APIs that can back a REST-to-MCP proxy
// @Tags TykMCP
// @Produce json
// @Param id path int true "Connection ID"
// @Param q query string false "search"
// @Success 200 {array} tykmcp.SourceAPI
// @Router /tyk-connections/{id}/apis [get]
func (a *API) listTykSourceAPIs(c *gin.Context) {
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	list, err := a.tykMCPService().ListSourceAPIs(c.Request.Context(), id, strings.TrimSpace(c.Query("q")))
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to list APIs")
		return
	}
	if list == nil {
		list = []tykmcp.SourceAPI{}
	}
	c.JSON(http.StatusOK, list)
}

// listTykSourceOperations godoc
// @Summary Operations of a Tyk OAS API
// @Tags TykMCP
// @Produce json
// @Param id path int true "Connection ID"
// @Param api_id path string true "Tyk API id"
// @Success 200 {array} tykmcp.SourceOperation
// @Router /tyk-connections/{id}/apis/{api_id}/operations [get]
func (a *API) listTykSourceOperations(c *gin.Context) {
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	list, err := a.tykMCPService().ListSourceOperations(c.Request.Context(), id, c.Param("api_id"))
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to list operations")
		return
	}
	if list == nil {
		list = []tykmcp.SourceOperation{}
	}
	c.JSON(http.StatusOK, list)
}

// listTykGatewayTags godoc
// @Summary Deployment targets known for a connection
// @Tags TykMCP
// @Produce json
// @Param id path int true "Connection ID"
// @Success 200 {array} tykmcp.GatewayTagOption
// @Router /tyk-connections/{id}/gateway-tags [get]
func (a *API) listTykGatewayTags(c *gin.Context) {
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	list, err := a.tykMCPService().GatewayTagOptions(c.Request.Context(), id)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to list gateway tags")
		return
	}
	c.JSON(http.StatusOK, list)
}

// createTykPolicy godoc
// @Summary Create a Studio-managed Tyk policy (minimal creator)
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param id path int true "Connection ID"
// @Param body body tykmcp.PolicyInput true "Policy"
// @Success 201 {object} models.TykPolicyResponse
// @Router /tyk-connections/{id}/policies [post]
func (a *API) createTykPolicy(c *gin.Context) {
	actor, ok := requireTykMCPActor(c, "mcp-servers")
	if !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	var in tykmcp.PolicyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		webhookBadRequest(c, "invalid request body")
		return
	}
	pol, err := a.tykMCPService().CreatePolicy(c.Request.Context(), actor, id, in)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to create policy")
		return
	}
	c.JSON(http.StatusCreated, pol)
}

// updateTykPolicy godoc
// @Summary Edit a Studio-managed Tyk policy
// @Tags TykMCP
// @Accept json
// @Produce json
// @Param id path int true "Connection ID"
// @Param pid path string true "Tyk policy id"
// @Param body body tykmcp.PolicyInput true "Name and limits"
// @Success 200 {object} models.TykPolicyResponse
// @Router /tyk-connections/{id}/policies/{pid} [patch]
func (a *API) updateTykPolicy(c *gin.Context) {
	actor, ok := requireTykMCPActor(c, "mcp-servers")
	if !ok {
		return
	}
	if !a.tykMCPService().Status().Available {
		tykMCPErrorResponse(c, tykmcp.ErrEnterpriseFeature, "")
		return
	}
	id, ok := tykMCPIDParam(c, "id")
	if !ok {
		return
	}
	var in tykmcp.PolicyInput
	if err := c.ShouldBindBodyWith(&in, binding.JSON); err != nil {
		webhookBadRequest(c, "invalid request body")
		return
	}
	present, err := boundBodyKeys(c)
	if err != nil {
		webhookBadRequest(c, "invalid request body")
		return
	}
	in.Present = map[string]bool{}
	for k := range present {
		in.Present[k] = true
	}
	pol, err := a.tykMCPService().UpdatePolicy(c.Request.Context(), actor, id, c.Param("pid"), in)
	if err != nil {
		tykMCPErrorResponse(c, err, "Failed to update policy")
		return
	}
	c.JSON(http.StatusOK, pol)
}
