package api

import (
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// agentTypeQueryPattern is the shape of an agent type id in a query, such as
// claude_code.
var agentTypeQueryPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,255}$`)

// @Summary Get usage by agent, user or agent type
// @Description Spend and tokens for a period grouped by one identity dimension (identity contract section 9): agent_id (the agent App), user_id (the Studio user the request's subject resolved to, or the owner of a personal key or OAuth token; not the App owner) or agent_type_id. key is null for records without the dimension, including records written before identity fields were stored. Edge traffic is included. Guardrail judge calls are left out: they are the judge LLM's spend.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param group_by query string true "agent_id, user_id or agent_type_id"
// @Param agent_id query int false "Only this agent App"
// @Param user_id query int false "Only this resolved user"
// @Param agent_type_id query string false "Only this agent type"
// @Param agent_type_source query string false "Only agent types from this source: registry, token, declared or detected (registry and token are verified)"
// @Param app_id query int false "Only this App"
// @Success 200 {object} analytics.IdentityUsage
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/identity-usage [get]
// @Security BearerAuth
func (a *API) getIdentityUsage(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	groupBy := c.Query("group_by")
	if !analytics.ValidIdentityGroup(groupBy) {
		analyticsBadRequest(c, "group_by must be agent_id, user_id or agent_type_id")
		return
	}
	var f analytics.IdentityUsageFilter
	var ok bool
	if f.AgentID, ok = optionalUintQuery(c, "agent_id"); !ok {
		return
	}
	if f.UserID, ok = optionalUintQuery(c, "user_id"); !ok {
		return
	}
	if f.AppID, ok = optionalUintQuery(c, "app_id"); !ok {
		return
	}
	if v, present := c.GetQuery("agent_type_id"); present {
		if !agentTypeQueryPattern.MatchString(v) {
			analyticsBadRequest(c, "Invalid agent_type_id")
			return
		}
		f.AgentTypeID = &v
	}
	if v, present := c.GetQuery("agent_type_source"); present {
		switch authidentity.AgentTypeSource(v) {
		case authidentity.AgentTypeRegistry, authidentity.AgentTypeToken, authidentity.AgentTypeDeclared, authidentity.AgentTypeDetected:
			f.AgentTypeSource = &v
		default:
			analyticsBadRequest(c, "agent_type_source must be registry, token, declared or detected")
			return
		}
	}

	usage, err := analytics.GetIdentityUsage(a.service.DB, startDate, endDate, groupBy, f)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get identity usage"}},
		})
		return
	}
	c.JSON(http.StatusOK, usage)
}
