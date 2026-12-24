package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// IdentityBudgetsResponse is every budget per signed-in user and per agent
// type.
type IdentityBudgetsResponse struct {
	Data []services.IdentityBudgetView `json:"data"`
	// SomeEdgesWithoutIdentityBudgets says that a connected Microgateway
	// does not enforce these budgets, because it predates them or is a
	// Community Edition build; null when it could not be checked.
	SomeEdgesWithoutIdentityBudgets *bool `json:"some_edges_without_identity_budgets" extensions:"x-nullable"`
	// EdgesWithoutIdentityBudgets lists those Microgateways, only for
	// callers who may list Microgateways (edges:read, as GET /edges).
	EdgesWithoutIdentityBudgets []services.OlderProjectEdge `json:"edges_without_identity_budgets,omitempty"`
}

// IdentityBudgetBody sets the budget of a user or agent type.
type IdentityBudgetBody struct {
	// Amount is the budget per period, 0 or more; 0 allows nothing.
	Amount *float64 `json:"amount" binding:"required"`
	// BudgetPeriod is monthly (the default), weekly or daily.
	BudgetPeriod string `json:"budget_period"`
	// BudgetStartDate anchors the period; null is the calendar one.
	BudgetStartDate *time.Time `json:"budget_start_date" extensions:"x-nullable"`
}

func (a *API) registerIdentityBudgetRoutes(v1 *permRouter) {
	v1.HandleAny("GET", "/identity-budgets", []authz.Permission{authz.Read("users"), authz.Read("agent-types")}, a.listIdentityBudgets)
	// The key is the rest of the path: an agent type is free text and may
	// hold a slash.
	v1.HandleFn("PUT", "/identity-budgets/:scope/*key", writeIdentityBudget, a.setIdentityBudget)
	v1.HandleFn("DELETE", "/identity-budgets/:scope/*key", writeIdentityBudget, a.deleteIdentityBudget)
}

// identityBudgetResource is the permission resource of a budget's scope: an
// agent type's budget covers everybody who uses that agent, so managing users
// is not enough for it.
func identityBudgetResource(scope string) string {
	if scope == models.IdentityBudgetAgentType {
		return "agent-types"
	}
	return "users"
}

// writeIdentityBudget is what setting or removing the budget in the path needs.
func writeIdentityBudget(c *gin.Context) authz.Permission {
	return authz.Write(identityBudgetResource(c.Param("scope")))
}

// identityBudgetsLicensed answers 402 in the Community Edition.
func identityBudgetsLicensed(c *gin.Context) bool {
	if budget.IsEnterpriseAvailable() {
		return true
	}
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Budgets per user and per agent type are an Enterprise feature"))
	return false
}

// mayBudgetIdentity refuses a caller who is not a full administrator when the
// budget is an administrator's: a budget can refuse all of that user's
// requests on the Microgateways (E-H1). Writes the 403 and returns false when
// refused, and a 500 when the user cannot be read. An unknown user is left to
// the service: a deleted user's budget can still be removed.
func (a *API) mayBudgetIdentity(c *gin.Context) bool {
	id, err := strconv.ParseUint(strings.TrimPrefix(c.Param("key"), "/"), 10, 32)
	if c.Param("scope") != models.IdentityBudgetUser || err != nil {
		return true
	}
	user, err := a.service.GetUserByID(uint(id))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true
	}
	if err != nil {
		identityBudgetError(c, err)
		return false
	}
	return !user.IsAdmin || requireFullAdmin(c)
}

func identityBudgetError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrInvalidIdentityBudget):
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
	case errors.Is(err, services.ErrIdentityBudgetNotFound):
		helpers.SendErrorResponse(c, helpers.NewNotFoundError(err.Error()))
	default:
		logger.Errorf("identity budgets: %v", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Could not process the budget"))
	}
}

// @Summary List budgets per user and per agent type
// @Description Every budget of a signed-in user (across all Apps and projects) or an agent type, with its spend this period (Enterprise). Microgateways enforce them, Studio's embedded gateway does not. A user's budget counts requests with a verified user, also those through Studio's embedded gateway: a personal key or a project member's key counts for that user, other App keys name no user. An agent type's budget is not a limit on everything a tool spends: it counts requests through hub-managed Microgateways from registered agents of that type and from coding agents signed in to AI Studio, not those with a personal key or the key of an App that is not an agent, and none through Studio's embedded gateway. Studio chat is neither counted nor refused. An agent's own budget is its App's. User budgets need users:read, agent type budgets agent-types:read; a caller with one of them gets those budgets only.
// @Tags identity-budgets
// @Produce json
// @Success 200 {object} IdentityBudgetsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /identity-budgets [get]
// @Security BearerAuth
func (a *API) listIdentityBudgets(c *gin.Context) {
	if !identityBudgetsLicensed(c) {
		return
	}
	views, err := a.service.ListIdentityBudgets(c.Request.Context())
	if err != nil {
		identityBudgetError(c, err)
		return
	}
	views = slices.DeleteFunc(views, func(v services.IdentityBudgetView) bool {
		return !a.holds(c, authz.Read(identityBudgetResource(v.Scope)))
	})
	out := IdentityBudgetsResponse{Data: views}
	edges, err := a.service.EdgeService.EdgesWithoutIdentityBudgets(c.Request.Context())
	if err != nil {
		logger.Errorf("identity budgets: listing Microgateways: %v", err)
	} else {
		some := len(edges) > 0
		out.SomeEdgesWithoutIdentityBudgets = &some
		if a.holds(c, authz.Read("edges")) {
			out.EdgesWithoutIdentityBudgets = edges
		}
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Set the budget of a user or agent type
// @Description Creates or replaces the budget (Enterprise). An agent type's budget limits signed-in and registered agents only, see GET /identity-budgets. Microgateways apply it, and lift a block it no longer justifies, with the next budget sync. A user's budget needs users:write, and a full administrator when the user is one; an agent type's needs agent-types:write.
// @Tags identity-budgets
// @Accept json
// @Produce json
// @Param scope path string true "user or agent_type"
// @Param key path string true "User id or agent type id"
// @Param body body IdentityBudgetBody true "Budget"
// @Success 200 {object} services.IdentityBudgetView
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /identity-budgets/{scope}/{key} [put]
// @Security BearerAuth
func (a *API) setIdentityBudget(c *gin.Context) {
	if !identityBudgetsLicensed(c) {
		return
	}
	var body IdentityBudgetBody
	if err := c.ShouldBindJSON(&body); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("malformed request body: "+err.Error()))
		return
	}
	if !a.mayBudgetIdentity(c) {
		return
	}
	view, err := a.service.SetIdentityBudget(c.Request.Context(), c.Param("scope"), strings.TrimPrefix(c.Param("key"), "/"),
		services.IdentityBudgetInput{Amount: *body.Amount, BudgetPeriod: body.BudgetPeriod, BudgetStartDate: body.BudgetStartDate})
	if err != nil {
		identityBudgetError(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

// @Summary Remove the budget of a user or agent type
// @Description Microgateways stop applying it, and lift its block, with the next budget sync (Enterprise). A user's budget needs users:write, and a full administrator when the user is one; an agent type's needs agent-types:write.
// @Tags identity-budgets
// @Param scope path string true "user or agent_type"
// @Param key path string true "User id or agent type id"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /identity-budgets/{scope}/{key} [delete]
// @Security BearerAuth
func (a *API) deleteIdentityBudget(c *gin.Context) {
	if !identityBudgetsLicensed(c) {
		return
	}
	if !a.mayBudgetIdentity(c) {
		return
	}
	if err := a.service.DeleteIdentityBudget(c.Request.Context(), c.Param("scope"), strings.TrimPrefix(c.Param("key"), "/")); err != nil {
		identityBudgetError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
