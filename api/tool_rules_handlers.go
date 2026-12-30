package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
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
		refuseUpload(c, wait)
		return
	}
	var in ToolDecisionsInput
	err = json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxDecisionsBody)).Decode(&in)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || len(in.Decisions) > toolrules.MaxBatch {
		c.JSON(http.StatusRequestEntityTooLarge, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Send at most " + strconv.Itoa(toolrules.MaxBatch) + " decisions at a time."})
		return
	}
	if err != nil || in.Decisions == nil {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "The body has to be a JSON object with a list of decisions."})
		return
	}
	var appID uint
	if token.AppID != nil {
		appID = *token.AppID
	}
	now := time.Now()
	db := a.config.DB.WithContext(c.Request.Context())
	from := toolrules.Client{UserID: token.UserID, AppID: appID, ProjectID: token.ProjectID, AgentType: agentType}
	if wait, ok := a.uploads.take(token.UserID, uploadDecisions, len(in.Decisions)); !ok {
		if err := toolrules.ReportLimited(db, from, now); err != nil {
			slog.Warn("tool rules: an upload over the limit could not be reported", "user_id", from.UserID, "error", err)
		}
		refuseUpload(c, wait)
		return
	}
	out, err := toolrules.Save(db, from, in.Decisions, now)
	if err != nil {
		a.uploads.giveBack(token.UserID, uploadDecisions, len(in.Decisions))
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

// refuseUpload answers an upload that is over a limit of its user.
func refuseUpload(c *gin.Context, wait time.Duration) {
	c.Header("Retry-After", strconv.Itoa(int(wait/time.Second)))
	c.JSON(http.StatusTooManyRequests, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Too Many Requests", Detail: "Too many decisions. None of this upload was stored. Send it again later."}},
	})
}

func toolDecisionsFailed(c *gin.Context, agentType string, err error) {
	slog.Error("tool rules: decisions could not be stored", "agent_type", agentType, "error", err)
	c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The decisions could not be stored. Send them again later."})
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
