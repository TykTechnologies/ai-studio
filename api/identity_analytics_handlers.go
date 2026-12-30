package api

import (
	"net/http"
	"regexp"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// agentTypeQueryPattern is the shape of an agent type id in a query, such as
// claude_code.
var agentTypeQueryPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,255}$`)

// @Summary Get usage by agent, user or agent type
// @Description Spend and tokens for a period grouped by one identity dimension (identity contract section 9): agent_id (the agent App), user_id (the Studio user the request's subject resolved to, or the owner of a personal key or OAuth token; not the App owner), agent_type_id, or catalog_agent_type (the agent type as the catalog lists it: acme-bot, as a client may declare it, counts as acme_bot). key is null for records without the dimension, including records written before identity fields were stored. Edge traffic is included. Guardrail judge calls are left out: they are the judge LLM's spend.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param group_by query string true "agent_id, user_id, agent_type_id or catalog_agent_type"
// @Param agent_id query int false "Only this agent App"
// @Param user_id query int false "Only this resolved user"
// @Param agent_type_id query string false "Only this agent type, with the declared ids the catalog lists as it"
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
	if !startDate.Before(endDate) {
		analyticsBadRequest(c, "end_date must not be before start_date")
		return
	}
	groupBy := c.Query("group_by")
	if !analytics.ValidIdentityGroup(groupBy) {
		analyticsBadRequest(c, "group_by must be agent_id, user_id, agent_type_id or catalog_agent_type")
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
	if f.AgentTypeID, ok = agentTypeQuery(c); !ok {
		return
	}
	if f.AgentTypeSource, ok = agentTypeSourceQuery(c); !ok {
		return
	}

	usage, err := analytics.GetIdentityUsage(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, groupBy, f)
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

// agentTypeQuery reads the agent_type_id parameter, nil when it is not there.
func agentTypeQuery(c *gin.Context) (id *string, ok bool) {
	v, present := c.GetQuery("agent_type_id")
	if !present {
		return nil, true
	}
	if !agentTypeQueryPattern.MatchString(v) {
		analyticsBadRequest(c, "Invalid agent_type_id")
		return nil, false
	}
	return &v, true
}

// agentTypeSourceQuery reads the agent_type_source parameter, nil when it is
// not there.
func agentTypeSourceQuery(c *gin.Context) (source *string, ok bool) {
	v, present := c.GetQuery("agent_type_source")
	if !present {
		return nil, true
	}
	switch authidentity.AgentTypeSource(v) {
	case authidentity.AgentTypeRegistry, authidentity.AgentTypeToken, authidentity.AgentTypeDeclared, authidentity.AgentTypeDetected:
		return &v, true
	}
	analyticsBadRequest(c, "agent_type_source must be registry, token, declared or detected")
	return nil, false
}

// proxyLogFilterQuery reads the agent and session filters of the proxy log
// lists.
func proxyLogFilterQuery(c *gin.Context) (f analytics.ProxyLogFilter, ok bool) {
	if f.AgentType, ok = agentTypeQuery(c); !ok {
		return f, false
	}
	if f.AgentTypeSource, ok = agentTypeSourceQuery(c); !ok {
		return f, false
	}
	if v := c.Query("session_id"); v != "" {
		f.SessionID = &v
	}
	for name, only := range map[string]*bool{"agent_version_flagged": &f.VersionFlagged, "agent_type_mismatch": &f.TypeMismatch} {
		if v := c.Query(name); v != "" {
			var err error
			if *only, err = strconv.ParseBool(v); err != nil {
				analyticsBadRequest(c, name+" must be true or false")
				return f, false
			}
		}
	}
	return f, true
}
