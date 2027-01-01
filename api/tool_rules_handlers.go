package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// The tool rules of coding agents (TAS-109, Enterprise): the signed rules and
// the upload of their decisions, for tyk-ai on the developer's machine, and
// the signing keys, for administrators.

// maxDecisionsBody fits toolrules.MaxBatch decisions with long names.
const maxDecisionsBody = 1 << 20

func (a *API) toolRuleBundles() *toolrules.Bundles {
	a.toolRulesOnce.Do(func() { a.toolRules = toolrules.NewBundles(a.config.DB) })
	return a.toolRules
}

// handleToolRulesBundle serves the signed tool rules in force to a signed-in
// client. A bundle without rules says that there are none, so every doubt is
// an error, on which the client keeps the rules it has.
//
// @Summary Signed tool rules
// @Description The tool rules of the policy pack in force for the user, project and agent type of the sign-in token, signed (Enterprise). For tyk-ai. The bundle has no rules when none is assigned.
// @Tags oauth
// @Produce json
// @Param agentType path string true "The agent's name in its sign-in URL, such as claude-code"
// @Param If-None-Match header string false "ETag of the bundle the caller has"
// @Success 200 {object} map[string]interface{}
// @Success 304 "The caller has the current bundle"
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 500 {object} OAuthErrorResponse
// @Router /x/{agentType}/tool-rules/bundle [get]
func (a *API) handleToolRulesBundle(c *gin.Context) {
	c.Header("Cache-Control", "private, no-cache")
	agentType := c.MustGet(ctxSignInClient).(*models.OAuthClient).AgentType
	token, ok := a.requireSignInToken(c, agentType, toolRulesFailed)
	if !ok {
		return
	}
	b, err := a.toolRuleBundles().For(agentType, token.ProjectID, token.UserID)
	if err != nil {
		toolRulesFailed(c, agentType, err)
		return
	}
	if token.FamilyID != "" {
		if err := models.SavePolicyClientBundle(a.config.DB, token.FamilyID, b.Version); err != nil {
			slog.Warn("policy status: the tool rules of a client could not be recorded", "agent_type", agentType, "user_id", token.UserID, "error", err)
		}
	}
	c.Header("ETag", b.ETag)
	if etagMatches(c.GetHeader("If-None-Match"), b.ETag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, gin.MIMEJSON, b.Raw)
}

func toolRulesFailed(c *gin.Context, agentType string, err error) {
	slog.Error("tool rules: the rules could not be served", "agent_type", agentType, "error", err)
	c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "The tool rules could not be loaded."})
}

// ToolDecisionsInput is a batch of up to 500 decisions.
type ToolDecisionsInput struct {
	Decisions []*toolrules.Decision `json:"decisions"`
	// Dropped is how many decisions the client could not keep, if any.
	Dropped *toolrules.Dropped `json:"dropped,omitempty"`
}

// handleToolDecisions stores what the tool rules decided on a developer's
// machine. The client keeps a batch until it gets a 200, and may send it again.
// After a 429 nothing of it was stored, and Retry-After says when to send it.
// On a 400 or 413 it gets the same answer every time.
//
// @Summary Upload decisions of tool rules
// @Description What the tool rules decided about the agent's calls (Enterprise). For tyk-ai. Whose they are is in the sign-in token. A decision that was sent before counts in none of the three numbers.
// @Tags oauth
// @Accept json
// @Produce json
// @Param agentType path string true "The agent's name in its sign-in URL, such as claude-code"
// @Param decisions body ToolDecisionsInput true "The decisions"
// @Success 200 {object} toolrules.Result
// @Failure 400 {object} OAuthErrorResponse
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 413 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} OAuthErrorResponse
// @Router /x/{agentType}/tool-rules/decisions [post]
func (a *API) handleToolDecisions(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	agentType := c.MustGet(ctxSignInClient).(*models.OAuthClient).AgentType
	token, err := a.signInToken(c.GetHeader("Authorization"), agentType)
	if errors.Is(err, errInvalidSignInToken) && !a.authThrottle.allow(c, throttleCheck{limitDecisionsPerIP, throttleIPKey(c)}) {
		return
	}
	if err != nil {
		refuseSignInToken(c, agentType, err, toolDecisionsFailed)
		return
	}
	if wait, ok := a.uploads.take(token.UserID, uploadRequests, 1); !ok {
		refuseUpload(c, wait, "decisions")
		return
	}
	var in ToolDecisionsInput
	err = json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxDecisionsBody)).Decode(&in)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || len(in.Decisions) > toolrules.MaxBatch {
		c.JSON(http.StatusRequestEntityTooLarge, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Send at most " + strconv.Itoa(toolrules.MaxBatch) + " decisions at a time."})
		return
	}
	if err != nil || in.Decisions == nil || in.Dropped != nil && !in.Dropped.Valid() {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "The body has to be a JSON object with a list of decisions, and dropped, if it is there, an id and a count."})
		return
	}
	var appID uint
	if token.AppID != nil {
		appID = *token.AppID
	}
	now := time.Now()
	db := a.config.DB.WithContext(c.Request.Context())
	from := toolrules.Client{UserID: token.UserID, AppID: appID, ProjectID: token.ProjectID, AgentType: agentType}
	size := len(in.Decisions)
	if in.Dropped != nil {
		size++
	}
	if wait, ok := a.uploads.take(token.UserID, uploadDecisions, size); !ok {
		if err := toolrules.ReportLimited(db, from, now); err != nil {
			slog.Warn("tool rules: an upload over the limit could not be reported", "user_id", from.UserID, "error", err)
		}
		refuseUpload(c, wait, "decisions")
		return
	}
	out, err := toolrules.Save(db, from, in.Decisions, now)
	if err == nil && in.Dropped != nil {
		err = toolrules.ReportLost(db, from, *in.Dropped, now)
	}
	if err != nil {
		a.uploads.giveBack(token.UserID, uploadDecisions, size)
		toolDecisionsFailed(c, agentType, err)
		return
	}
	if token.FamilyID != "" {
		if err := models.SavePolicyClientUpload(a.config.DB, token.FamilyID, now); err != nil {
			slog.Warn("policy status: a client's upload could not be recorded", "agent_type", agentType, "user_id", token.UserID, "error", err)
		}
	}
	c.JSON(http.StatusOK, out)
}

// refuseUpload answers an upload of what that is over a limit of its user.
func refuseUpload(c *gin.Context, wait time.Duration, what string) {
	c.Header("Retry-After", strconv.Itoa(int(wait/time.Second)))
	c.JSON(http.StatusTooManyRequests, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Too Many Requests", Detail: "Too many " + what + ". None of this upload was stored. Send it again later."}},
	})
}

func toolDecisionsFailed(c *gin.Context, agentType string, err error) {
	slog.Error("tool rules: decisions could not be stored", "agent_type", agentType, "error", err)
	c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The decisions could not be stored. Send them again later."})
}

const (
	// defaultDecisionRange is how far back the list goes without a from.
	defaultDecisionRange = 24 * time.Hour
	maxDecisionsPage     = 200
	// decisionsTimeout ends a search that finds little in many decisions.
	decisionsTimeout = 20 * time.Second
)

// ToolDecisionResponse is a decision with the user it is of.
type ToolDecisionResponse struct {
	models.ToolDecision
	// The user's name and address, only for callers that may read users.
	UserName  string `json:"user_name,omitempty"`
	UserEmail string `json:"user_email,omitempty"`
}

// @Summary List decisions of tool rules
// @Description What the tool rules decided about the calls of coding agents, the newest first (Enterprise). It is what the clients reported. It never has the command, a path or the arguments. Users are named only for callers that may read users.
// @Tags policy-packs
// @Produce json
// @Param from query string false "Decided at this time (RFC 3339) or later; if missing, a day before to, or a day ago"
// @Param to query string false "Decided before this time (RFC 3339); a day from now if missing"
// @Param user_id query int false "Only this user's"
// @Param agent_type query string false "Only this agent type"
// @Param session_id query string false "Only this session, as the client named it"
// @Param pack_id query string false "Only rules of this policy pack"
// @Param rule_id query string false "Only this rule"
// @Param outcome query string false "Only this outcome; none is the calls that no rule decided" Enums(allow, deny, ask, none)
// @Param gap query string false "any: the rules could not decide in full; none: they could; or one gap, such as not_evaluable"
// @Param limit query int false "Decisions per page, 50 if missing and at most 200"
// @Param cursor query string false "next_cursor of the previous page"
// @Success 200 {object} map[string]interface{} "{data: [ToolDecisionResponse], next_cursor}"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Router /tool-decisions [get]
// @Security BearerAuth
func (a *API) listToolDecisions(c *gin.Context) {
	c.Header("Cache-Control", "no-store") // names and sessions
	f, after, limit, err := toolDecisionQuery(c, time.Now())
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), decisionsTimeout)
	defer cancel()
	db := a.config.DB.WithContext(ctx)
	rows, next, err := toolrules.List(db, f, after, limit)
	users := map[uint]models.User{}
	if err == nil && authz.Can(c, authz.Read("users")) {
		users, err = decisionUsers(db, rows)
	}
	switch {
	case err != nil && ctx.Err() != nil:
		jsonError(c, http.StatusServiceUnavailable, "Service Unavailable", "The search took too long. Choose a shorter time, or add a policy, a user, a session or an outcome.")
		return
	case err != nil:
		slog.Error("tool rules: the decisions could not be read", "error", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("The decisions could not be read"))
		return
	}
	out := make([]ToolDecisionResponse, len(rows))
	for i, d := range rows {
		out[i] = ToolDecisionResponse{ToolDecision: d, UserName: users[d.UserID].Name, UserEmail: users[d.UserID].Email}
	}
	var cursor *string
	if next != nil {
		s := next.String()
		cursor = &s
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "next_cursor": cursor})
}

// ToolDecisionSettingsInput is the body of PUT /tool-decision-settings.
type ToolDecisionSettingsInput struct {
	// RetentionDays is how long decisions are kept, from 1 to max_retention_days.
	RetentionDays *int `json:"retention_days" binding:"required"`
}

// ToolDecisionSettingsResponse is how long tool decisions are kept.
type ToolDecisionSettingsResponse struct {
	RetentionDays        int `json:"retention_days"`
	DefaultRetentionDays int `json:"default_retention_days"`
	MaxRetentionDays     int `json:"max_retention_days"`
	// OldestDecisionAt, at the server's time Now, says what a shorter retention
	// removes; null without any.
	OldestDecisionAt *time.Time `json:"oldest_decision_at"`
	Now              time.Time  `json:"now"`
}

// @Summary Get how long tool decisions are kept
// @Description The retention of the decision log, 30 days until saved, and when its oldest decision was made, which says what a shorter one would remove (Enterprise).
// @Tags policy-packs
// @Produce json
// @Success 200 {object} map[string]ToolDecisionSettingsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /tool-decision-settings [get]
// @Security BearerAuth
func (a *API) getToolDecisionSettings(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), decisionsTimeout)
	defer cancel()
	db := a.config.DB.WithContext(ctx)
	out, err := toolDecisionSettings(db)
	if err == nil {
		out.RetentionDays, err = models.ToolDecisionRetentionDays(db)
	}
	sendToolDecisionSettings(c, out, err)
}

// toolDecisionSettings is all but the retention.
func toolDecisionSettings(db *gorm.DB) (ToolDecisionSettingsResponse, error) {
	oldest, err := toolrules.Oldest(db)
	return ToolDecisionSettingsResponse{DefaultRetentionDays: models.DefaultToolDecisionRetentionDays,
		MaxRetentionDays: toolrules.MaxRetentionDays, OldestDecisionAt: oldest, Now: time.Now().UTC()}, err
}

// @Summary Change how long tool decisions are kept
// @Description A shorter retention removes the older decisions for good, on PostgreSQL a whole UTC day at a time, so a decision can stay up to about a day longer. Full administrators only (Enterprise).
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param settings body ToolDecisionSettingsInput true "Settings"
// @Success 200 {object} map[string]ToolDecisionSettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /tool-decision-settings [put]
// @Security BearerAuth
func (a *API) updateToolDecisionSettings(c *gin.Context) {
	var in ToolDecisionSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("retention_days must be a whole number of days"))
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), decisionsTimeout)
	defer cancel()
	db := a.config.DB.WithContext(ctx)
	// First, so that nothing can fail once the retention is saved.
	out, err := toolDecisionSettings(db)
	if err != nil {
		sendToolDecisionSettings(c, out, err)
		return
	}
	before, after, err := toolrules.SaveRetention(db, *in.RetentionDays)
	if errors.Is(err, toolrules.ErrRetention) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	if err == nil {
		audit.ReportChange(c, audit.Change{ID: "1", Old: &before, New: &after})
	}
	out.RetentionDays = after.RetentionDays
	sendToolDecisionSettings(c, out, err)
}

func sendToolDecisionSettings(c *gin.Context, out ToolDecisionSettingsResponse, err error) {
	if err != nil {
		slog.Error("tool rules: the retention of decisions", "error", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("The retention could not be read or changed"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

func decisionUsers(db *gorm.DB, rows []models.ToolDecision) (map[uint]models.User, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(rows))
	for _, d := range rows {
		ids = append(ids, d.UserID)
	}
	slices.Sort(ids)
	var found []models.User
	if err := db.Select("id", "name", "email").Where("id IN ?", slices.Compact(ids)).Find(&found).Error; err != nil {
		return nil, err
	}
	users := map[uint]models.User{}
	for _, u := range found {
		users[u.ID] = u
	}
	return users, nil
}

// toolDecisionQuery reads the parameters of listToolDecisions.
func toolDecisionQuery(c *gin.Context, now time.Time) (f toolrules.Filter, after *toolrules.Cursor, limit int, err error) {
	bad := func(name string) (toolrules.Filter, *toolrules.Cursor, int, error) {
		return toolrules.Filter{}, nil, 0, errors.New("Invalid " + name)
	}
	f = toolrules.Filter{AgentType: c.Query("agent_type"), SessionID: c.Query("session_id"), PackID: c.Query("pack_id"), RuleID: c.Query("rule_id"), Gap: c.Query("gap")}
	// A client's clock may run ahead by as much.
	f.To = now.Add(24 * time.Hour)
	if v := c.Query("to"); v != "" {
		if f.To, err = time.Parse(time.RFC3339, v); err != nil {
			return bad("to")
		}
		f.From = f.To.Add(-defaultDecisionRange)
	} else {
		f.From = now.Add(-defaultDecisionRange)
	}
	if v := c.Query("from"); v != "" {
		if f.From, err = time.Parse(time.RFC3339, v); err != nil {
			return bad("from")
		}
	}
	if !f.From.Before(f.To) {
		return bad("from: it is not before to")
	}
	if v := c.Query("user_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil || id == 0 {
			return bad("user_id")
		}
		f.UserID = uint(id)
	}
	if v := c.Query("outcome"); v != "" {
		if !slices.Contains([]string{"allow", "deny", "ask", "none"}, v) {
			return bad("outcome")
		}
		if v == "none" {
			v = ""
		}
		f.Outcome = &v
	}
	limit = 50
	if v := c.Query("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > maxDecisionsPage {
			return bad("limit")
		}
	}
	if v := c.Query("cursor"); v != "" {
		if after, err = toolrules.ParseCursor(v); err != nil {
			return bad("cursor")
		}
	}
	return f, after, limit, nil
}

// PolicySigningKeyResponse is a key that signs tool rules, without its private
// half.
type PolicySigningKeyResponse struct {
	ID string `json:"id"`
	// PublicKey is the Ed25519 key in base64.
	PublicKey []byte    `json:"public_key" swaggertype:"string" format:"base64"`
	CreatedAt time.Time `json:"created_at"`
	// ActivatedAt is null for the next key, which signs nothing yet.
	ActivatedAt *time.Time `json:"activated_at"`
	// Active is the key that signs now. Clients accept the older ones too.
	Active bool `json:"active"`
}

func signingKeyResponse(k *models.PolicySigningKey, active bool) (PolicySigningKeyResponse, error) {
	public, err := k.Public()
	return PolicySigningKeyResponse{ID: k.ID, PublicKey: public, CreatedAt: k.CreatedAt, ActivatedAt: k.ActivatedAt, Active: active}, err
}

// @Summary List the signing keys of tool rules
// @Description The public keys that clients accept, and which one signs (Enterprise). The first is made when it is needed.
// @Tags policy-packs
// @Produce json
// @Success 200 {object} map[string][]PolicySigningKeyResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /policy-signing-keys [get]
// @Security BearerAuth
func (a *API) listPolicySigningKeys(c *gin.Context) {
	keys, err := toolrules.Keys(a.config.DB)
	if err != nil {
		sendSigningKeyError(c, err)
		return
	}
	out := make([]PolicySigningKeyResponse, len(keys.All))
	for i := range keys.All {
		if out[i], err = signingKeyResponse(&keys.All[i], keys.All[i].ID == keys.Active.ID); err != nil {
			sendSigningKeyError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Create the next signing key of tool rules
// @Description Clients learn of it with their next bundle and with new machine packs. Activate it once they had time to (Enterprise).
// @Tags policy-packs
// @Produce json
// @Success 201 {object} map[string]PolicySigningKeyResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-signing-keys [post]
// @Security BearerAuth
func (a *API) createPolicySigningKey(c *gin.Context) {
	k, err := toolrules.CreateNextKey(a.config.DB)
	sendSigningKey(c, http.StatusCreated, k, false, err)
}

// @Summary Sign tool rules with the next key
// @Description From now on this key signs the bundles. A client that has not fetched one since the key was created refuses them (Enterprise).
// @Tags policy-packs
// @Produce json
// @Param id path string true "Key ID"
// @Success 200 {object} map[string]PolicySigningKeyResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-signing-keys/{id}/activate [post]
// @Security BearerAuth
func (a *API) activatePolicySigningKey(c *gin.Context) {
	k, err := toolrules.ActivateKey(a.config.DB, c.Param("id"))
	sendSigningKey(c, http.StatusOK, k, true, err)
}

func sendSigningKey(c *gin.Context, status int, k *models.PolicySigningKey, active bool, err error) {
	if err != nil {
		sendSigningKeyError(c, err)
		return
	}
	out, err := signingKeyResponse(k, active)
	if err != nil {
		sendSigningKeyError(c, err)
		return
	}
	c.JSON(status, gin.H{"data": out})
}

func sendSigningKeyError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, toolrules.ErrKeyNotFound):
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("There is no such signing key"))
	case errors.Is(err, toolrules.ErrNextKeyExists):
		helpers.SendErrorResponse(c, helpers.NewConflictError("There is a next signing key already. Activate it first."))
	case errors.Is(err, toolrules.ErrKeyActivated):
		helpers.SendErrorResponse(c, helpers.NewConflictError("This signing key was activated already"))
	default:
		slog.Error("tool rules: signing keys", "error", err)
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("The signing keys could not be read or changed"))
	}
}
