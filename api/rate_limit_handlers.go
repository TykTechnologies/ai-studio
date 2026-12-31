package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// Built-in rate limiting (TAS-50, features/RateLimiting.md): an LLM's
// rate-limit rules (LLM read/write) and the per-namespace counter storage
// settings (full administrators).

// RateLimitRuleInput is one rule of a rule set write. id names a stored
// rule of the LLM to keep (with its counters); a rule without one is new.
type RateLimitRuleInput struct {
	ID      uint   `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Action is enforce (default) or log.
	Action string `json:"action"`
	// LimitType is requests, tokens or concurrent.
	LimitType  string `json:"limit_type"`
	LimitValue int    `json:"limit_value"`
	// WindowSeconds is 10..3600; 0 or absent is 60. Unused by concurrent.
	WindowSeconds int `json:"window_seconds"`
	// Models the rule covers by requested model name; empty is every model.
	Models []string `json:"models"`
	// Match conditions (app_id, user_id, identity_user_id, agent_type,
	// api_key, llm_slug, model), all of which must hold.
	Match map[string]string `json:"match"`
	// Dimensions bucket the counters (app_id, user_id, identity_user_id,
	// agent_type, api_key, global, llm_slug, model). user_id is the App's
	// owner. identity_user_id is the Studio user the request is made for and
	// agent_type the caller's agent type, both only when verified: a request
	// without one is not counted by the rule. A personal key and a project
	// member's key are for that user, other App keys for no user. An App key
	// has an agent type only when the App is an agent with one.
	Dimensions []string `json:"dimensions"`
}

// RateLimitRulesInput replaces an LLM's whole rule set, in evaluation
// order. Version is the version the writer read.
type RateLimitRulesInput struct {
	Version int64                `json:"version"`
	Rules   []RateLimitRuleInput `json:"rules"`
}

// RateLimitRuleResponse is one stored rule.
type RateLimitRuleResponse struct {
	ID            uint              `json:"id"`
	LLMID         uint              `json:"llm_id"`
	Position      int               `json:"position"`
	Name          string            `json:"name"`
	Enabled       bool              `json:"enabled"`
	Action        string            `json:"action"`
	LimitType     string            `json:"limit_type"`
	LimitValue    int               `json:"limit_value"`
	WindowSeconds int               `json:"window_seconds"`
	Models        []string          `json:"models"`
	Match         map[string]string `json:"match"`
	Dimensions    []string          `json:"dimensions"`
	// CounterGroup names the rule's counters; read-only (the server keeps it
	// across edits, and gives a fresh one when the limit type or window
	// changes).
	CounterGroup string    `json:"counter_group"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RateLimitRulesResponse is an LLM's rule set in evaluation order and its
// version, which a write sends back.
type RateLimitRulesResponse struct {
	LLMID   uint                    `json:"llm_id"`
	Version int64                   `json:"version"`
	Rules   []RateLimitRuleResponse `json:"rules"`
	// SomeEdgesWithoutIdentityLimits says that a connected Microgateway
	// serves this LLM but skips a rule using identity_user_id or agent_type,
	// because it predates those dimensions. It is set whatever the rules
	// use, and null when it could not be checked.
	SomeEdgesWithoutIdentityLimits *bool `json:"some_edges_without_identity_limits" extensions:"x-nullable"`
	// EdgesWithoutIdentityLimits lists those Microgateways, only for callers
	// who may list Microgateways (edges:read, as GET /edges).
	EdgesWithoutIdentityLimits []services.OlderProjectEdge `json:"edges_without_identity_limits,omitempty"`
}

func serializeRateLimitRules(llmID uint, set *services.LLMRateLimitRules) RateLimitRulesResponse {
	out := RateLimitRulesResponse{LLMID: llmID, Version: set.Version, Rules: make([]RateLimitRuleResponse, len(set.Rules))}
	for i, r := range set.Rules {
		models, match, dims := r.Models, r.Match, r.Dimensions
		if models == nil {
			models = []string{}
		}
		if match == nil {
			match = map[string]string{}
		}
		if dims == nil {
			dims = []string{}
		}
		out.Rules[i] = RateLimitRuleResponse{
			ID: r.ID, LLMID: r.LLMID, Position: r.Position, Name: r.Name, Enabled: r.Enabled, Action: r.Action,
			LimitType: r.LimitType, LimitValue: r.LimitValue, WindowSeconds: r.WindowSeconds,
			Models: models, Match: match, Dimensions: dims, CounterGroup: r.CounterGroup,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		}
	}
	return out
}

// respondRateLimitRules answers with an LLM's rule set, whether some
// Microgateways would skip its identity rules and, to a caller with
// edges:read, which. Failing to check does not fail the request, which may
// have saved the rules already.
func (a *API) respondRateLimitRules(c *gin.Context, llmID uint, set *services.LLMRateLimitRules) {
	out := serializeRateLimitRules(llmID, set)
	llm, err := a.service.GetLLMByID(llmID)
	if err == nil {
		var edges []services.OlderProjectEdge
		if edges, err = a.service.EdgeService.EdgesWithoutIdentityRateLimits(c.Request.Context(), llm.Namespace); err == nil {
			some := len(edges) > 0
			out.SomeEdgesWithoutIdentityLimits = &some
			if a.holds(c, authz.Read("edges")) {
				out.EdgesWithoutIdentityLimits = edges
			}
		}
	}
	if err != nil {
		logger.Errorf("rate limit rules: listing older Microgateways: %v", err)
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func rateLimitError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, errorResponse("Not Found", "LLM or rate-limit settings not found"))
	case errors.Is(err, models.ErrRateLimitRulesVersion):
		c.JSON(http.StatusConflict, errorResponse("Conflict", err.Error()))
	case errors.Is(err, services.ErrInvalidRateLimit), errors.Is(err, services.ErrDefaultRateLimitSettings):
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", err.Error()))
	default:
		c.JSON(http.StatusInternalServerError, errorResponse("Internal Server Error", "Could not process the rate limit configuration"))
	}
}

func rateLimitLLMID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", "Invalid LLM ID"))
		return 0, false
	}
	return uint(id), true
}

// @Summary Get an LLM's rate-limit rules
// @Description Lists the LLM's rate-limit rules in evaluation order, with the rule set's version (send it back on PUT). Microgateways enforce the rules; Studio's embedded gateway does not.
// @Tags llms
// @Produce json
// @Param id path int true "LLM ID"
// @Success 200 {object} RateLimitRulesResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/rate-limit-rules [get]
// @Security BearerAuth
func (a *API) getLLMRateLimitRules(c *gin.Context) {
	llmID, ok := rateLimitLLMID(c)
	if !ok {
		return
	}
	set, err := a.service.GetLLMRateLimitRules(llmID)
	if err != nil {
		rateLimitError(c, err)
		return
	}
	a.respondRateLimitRules(c, llmID, set)
}

// @Summary Replace an LLM's rate-limit rules
// @Description Replaces the LLM's whole rule set; the order of rules is their evaluation order. A rule with an id updates that rule and keeps its counters (unless its limit type or window changes); rules left out are deleted. counter_group is read-only and ignored. version must be the version last read: a stale one answers 409. An invalid rule answers 400 naming the rule.
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param rules body RateLimitRulesInput true "Rule set"
// @Success 200 {object} RateLimitRulesResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /llms/{id}/rate-limit-rules [put]
// @Security BearerAuth
func (a *API) replaceLLMRateLimitRules(c *gin.Context) {
	llmID, ok := rateLimitLLMID(c)
	if !ok {
		return
	}
	var in RateLimitRulesInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", err.Error()))
		return
	}
	rules := make([]models.LLMRateLimitRule, len(in.Rules))
	for i, r := range in.Rules {
		rules[i] = models.LLMRateLimitRule{
			ID: r.ID, Name: r.Name, Enabled: r.Enabled, Action: r.Action,
			LimitType: r.LimitType, LimitValue: r.LimitValue, WindowSeconds: r.WindowSeconds,
			Models: r.Models, Match: r.Match, Dimensions: r.Dimensions,
		}
	}
	set, err := a.service.ReplaceLLMRateLimitRules(llmID, in.Version, rules, currentUserID(c))
	if err != nil {
		rateLimitError(c, err)
		return
	}
	a.respondRateLimitRules(c, llmID, set)
}

// RateLimitSettingsInput stores a namespace's settings.
type RateLimitSettingsInput struct {
	// Backend is memory (each edge counts on its own) or redis (shared).
	Backend string `json:"backend"`
	// RedisURL as read back (its password "[redacted]") keeps the stored
	// password; with a changed host or user it is refused (400).
	RedisURL string `json:"redis_url"`
	// RedisPassword is a literal, a $SECRET/name or $ENV/NAME reference
	// (needs secrets read), or "" for none. Absent or "[redacted]" keeps
	// the stored password.
	RedisPassword *string `json:"redis_password"`
	// FailOpen allows requests when the store is unavailable (default
	// true); false refuses them with 503.
	FailOpen *bool `json:"fail_open"`
}

// RateLimitSettingsResponse is one namespace's settings. A literal
// password, and a password in redis_url's userinfo, read "[redacted]"; a
// reference is shown as written.
type RateLimitSettingsResponse struct {
	// Namespace "" is the default row.
	Namespace        string    `json:"namespace"`
	Backend          string    `json:"backend"`
	RedisURL         string    `json:"redis_url"`
	RedisPassword    string    `json:"redis_password"`
	RedisPasswordSet bool      `json:"redis_password_set"`
	FailOpen         bool      `json:"fail_open"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// RateLimitSettingsListResponse is every settings row and the namespaces
// LLMs are in (other than the default), so a UI can show the namespaces
// that have no row of their own.
type RateLimitSettingsListResponse struct {
	Settings      []RateLimitSettingsResponse `json:"settings"`
	LLMNamespaces []string                    `json:"llm_namespaces"`
	// ClientAddress is the caller's own address as Studio sees it, for the
	// check that TRUSTED_PROXIES fits.
	ClientAddress string `json:"client_address"`
}

func serializeRateLimitSettings(s *models.RateLimitSettings) RateLimitSettingsResponse {
	pw := s.RedisPassword
	if _, literal := models.LLMCredentialValue(pw); literal {
		pw = models.CredentialRedacted
	}
	return RateLimitSettingsResponse{
		Namespace: s.Namespace, Backend: s.Backend, RedisURL: models.RedactConnString(s.RedisURL),
		RedisPassword: pw, RedisPasswordSet: s.RedisPassword != "",
		FailOpen: s.FailOpen, UpdatedAt: s.UpdatedAt,
	}
}

// @Summary List rate-limit settings
// @Description Lists the counter storage settings of every namespace that has them (namespace "" is the default, used by namespaces without their own) and the namespaces LLMs are in. Passwords are never returned in clear. Full administrators only.
// @Tags rate-limiting
// @Produce json
// @Success 200 {object} RateLimitSettingsListResponse
// @Router /rate-limit-settings [get]
// @Security BearerAuth
func (a *API) listRateLimitSettings(c *gin.Context) {
	ov, err := a.service.GetRateLimitSettingsOverview()
	if err != nil {
		rateLimitError(c, err)
		return
	}
	out := RateLimitSettingsListResponse{Settings: make([]RateLimitSettingsResponse, len(ov.Settings)), LLMNamespaces: ov.LLMNamespaces, ClientAddress: c.ClientIP()}
	for i := range ov.Settings {
		out.Settings[i] = serializeRateLimitSettings(&ov.Settings[i])
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Save a namespace's rate-limit settings
// @Description Creates or replaces the counter storage settings of a namespace ("default" is the default row). A $SECRET/ or $ENV/ reference in redis_password needs secrets read. Full administrators only.
// @Tags rate-limiting
// @Accept json
// @Produce json
// @Param namespace path string true "Namespace (default for the default row)"
// @Param settings body RateLimitSettingsInput true "Settings"
// @Success 200 {object} RateLimitSettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /rate-limit-settings/{namespace} [put]
// @Security BearerAuth
func (a *API) upsertRateLimitSettings(c *gin.Context) {
	ns := c.Param("namespace")
	var in RateLimitSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", err.Error()))
		return
	}
	stored, err := a.service.GetRateLimitSettings(ns)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		rateLimitError(c, err)
		return
	}
	var storedPW, storedURL string
	if stored != nil {
		storedPW, storedURL = stored.RedisPassword, stored.RedisURL
	}
	// The URL is read with its userinfo password redacted; sent back so, it
	// keeps the stored one. Under a changed host or user it is refused: the
	// password must be entered again.
	redisURL, ok := models.RestoreConnString(in.RedisURL, storedURL)
	if !ok {
		c.JSON(http.StatusBadRequest, errorResponse("Bad Request", "redis_url still carries the redacted password but its host or user changed; enter the password again"))
		return
	}
	if in.RedisPassword != nil && *in.RedisPassword == models.CredentialRedacted {
		in.RedisPassword = nil
	}
	if in.RedisPassword != nil && !requireSecretReadForCredentials(c,
		map[string]string{"redis_password": storedPW}, map[string]string{"redis_password": *in.RedisPassword}) {
		return
	}
	row, err := a.service.UpsertRateLimitSettings(ns, services.RateLimitSettingsInput{
		Backend: in.Backend, RedisURL: redisURL, RedisPassword: in.RedisPassword, FailOpen: in.FailOpen,
	})
	if err != nil {
		rateLimitError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeRateLimitSettings(row)})
}

// @Summary Delete a namespace's rate-limit settings
// @Description Deletes a namespace's settings; its edges then use the default row. The default row cannot be deleted (400). Full administrators only.
// @Tags rate-limiting
// @Param namespace path string true "Namespace"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /rate-limit-settings/{namespace} [delete]
// @Security BearerAuth
func (a *API) deleteRateLimitSettings(c *gin.Context) {
	if err := a.service.DeleteRateLimitSettings(c.Param("namespace")); err != nil {
		rateLimitError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
