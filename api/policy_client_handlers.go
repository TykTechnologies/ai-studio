package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// @Summary List coding agent sign-ins with the state of their policy
// @Description One entry per sign-in of an agent that gets its settings from Studio (Claude Code and Codex), with the policy version assigned to it now and the one it was last served (Enterprise). It is what Studio served, not proof of what the client enforces. The state is "current"; "pending" (another version is assigned and the client can be expected to ask for it); "behind" (the client is in use and has not asked for longer than it should); "not_in_use" (another version is assigned and the client has no valid token); "unknown" (a policy is assigned and the client never asked Studio for it, as one with a policy file on the machine); or "none" (no policy). Clients that do not sign in to Studio are not listed. Needs the permissions to read policy packs and to read users.
// @Tags policy-packs
// @Produce json
// @Param state query string false "Only this state" Enums(current, pending, behind, not_in_use, unknown, none)
// @Param pack_id query string false "Only where this pack is assigned or was last served"
// @Param agent_type query string false "Only this agent type"
// @Param project_id query int false "Only sign-ins for this project"
// @Param user_id query int false "Only this user's"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param all query bool false "All in one page"
// @Success 200 {object} map[string][]services.PolicyClientStatus
// @Header 200 {integer} X-Total-Count "Number of matching sign-ins"
// @Header 200 {integer} X-Total-Pages "Number of pages"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /policy-clients [get]
// @Security BearerAuth
func (a *API) listPolicyClients(c *gin.Context) {
	if !authz.Can(c, authz.Read("users")) {
		c.JSON(http.StatusForbidden, authz.Body("Forbidden", "This list names users, so it also needs the permission to read users.", authz.CodePermissionDenied))
		return
	}
	f := services.PolicyClientFilter{State: services.PolicyState(c.Query("state")), PackID: c.Query("pack_id"), AgentType: c.Query("agent_type")}
	if f.State != "" && !slices.Contains(services.PolicyStates, f.State) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Unknown state"))
		return
	}
	for name, set := range map[string]func(uint){"project_id": func(id uint) { f.ProjectID = &id }, "user_id": func(id uint) { f.UserID = id }} {
		v := c.Query(name)
		if v == "" {
			continue
		}
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil || id == 0 {
			helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid "+name))
			return
		}
		set(uint(id))
	}
	size, page, all := getPaginationParams(c)
	if c.IsAborted() {
		return
	}
	if all {
		size, page = 0, 1
	}
	out, total, err := services.ListPolicyClients(a.config.DB, f, (page-1)*size, size)
	if err != nil {
		slog.Error("policy status: the list could not be read", "error", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("The policy status could not be read"))
		return
	}
	pages := 1
	if size > 0 {
		pages = (total + size - 1) / size
	}
	c.Header("X-Total-Count", strconv.Itoa(total))
	c.Header("X-Total-Pages", strconv.Itoa(pages))
	c.JSON(http.StatusOK, gin.H{"data": out})
}
