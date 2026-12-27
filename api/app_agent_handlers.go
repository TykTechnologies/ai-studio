package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// appAgentOption turns an App request's kind and agent fields into a
// services.WithAgent option (nil when the request names none). stored is
// the App being updated, nil on create. It writes a 400 and returns false
// for a request that changes a kind, sets agent fields on an App that is
// not an agent, or names an unknown kind or owner.
func appAgentOption(c *gin.Context, in *AppInput, stored *models.App) (services.AppOption, bool) {
	at := in.Data.Attributes
	bad := func(msg string) (services.AppOption, bool) {
		jsonError(c, http.StatusBadRequest, "Bad Request", msg)
		return nil, false
	}
	kind := ""
	if at.Kind != nil {
		kind = *at.Kind
	}
	if stored != nil {
		if kind != "" && kind != stored.Kind {
			return bad("kind is set when the App is created and cannot change")
		}
		if at.OwnerType != nil && *at.OwnerType != stored.OwnerType {
			return bad("owner_type is set when the App is created and cannot change")
		}
		if at.AgentType == nil && at.MinAssurance == nil && at.MayAssertSubject == nil && at.AssertSubjectPattern == nil {
			return nil, true
		}
		if !stored.IsAgent() {
			return bad("agent_type, min_assurance, may_assert_subject and assert_subject_pattern are only for agent Apps")
		}
		if !subjectAssertionAllowed(c, in, stored) {
			return nil, false
		}
		may, pattern := changedSubjectAssertion(in, stored)
		return services.WithAgent(services.AgentSpec{AgentType: at.AgentType, MinAssurance: at.MinAssurance,
			MayAssertSubject: may, AssertSubjectPattern: pattern, Admin: fullAdminActor(c)}), true
	}
	switch kind {
	case "", models.AppKindApp:
		if at.AgentType != nil || at.MinAssurance != nil || at.MayAssertSubject != nil || at.AssertSubjectPattern != nil || (at.OwnerType != nil && *at.OwnerType != models.AppOwnerUser) {
			return bad("agent_type, min_assurance, may_assert_subject, assert_subject_pattern and a project owner are only for agent Apps (kind agent)")
		}
		return nil, true
	case models.AppKindAgent:
	default:
		return bad("kind must be app or agent")
	}
	if !subjectAssertionAllowed(c, in, &models.App{}) {
		return nil, false
	}
	spec := services.AgentSpec{AgentType: at.AgentType, MinAssurance: at.MinAssurance,
		MayAssertSubject: at.MayAssertSubject, AssertSubjectPattern: at.AssertSubjectPattern, Admin: fullAdminActor(c)}
	if at.OwnerType != nil {
		switch *at.OwnerType {
		case models.AppOwnerUser:
		case models.AppOwnerProject:
			if at.ProjectID == nil {
				return bad("a project-owned agent needs project_id")
			}
			spec.OwnedByProject = true
		default:
			return bad("owner_type must be user or project")
		}
	}
	return services.WithAgent(spec), true
}

// fullAdminActor is the caller when they are a full administrator, else nil.
func fullAdminActor(c *gin.Context) *services.AdminActor {
	if !authz.Can(c, authz.FullAdmin) {
		return nil
	}
	return &services.AdminActor{UserID: currentUserID(c), RequestID: audit.RequestIDFrom(c.Request.Context())}
}

// subjectAssertionAllowed refuses (403) a change of which subjects an agent
// may assert by anyone but a full administrator: whoever may write the App,
// its owner included, would otherwise decide whom it can claim to act for.
// Writing back the stored values is no change. The service refuses it too;
// here it is refused before anything else about the request is looked at.
func subjectAssertionAllowed(c *gin.Context, in *AppInput, stored *models.App) bool {
	may, pattern := changedSubjectAssertion(in, stored)
	if (may != nil || pattern != nil) && !authz.Can(c, authz.FullAdmin) {
		jsonError(c, http.StatusForbidden, "Forbidden", services.ErrSubjectAssertionAdmin.Error())
		return false
	}
	return true
}

// changedSubjectAssertion is which subjects an agent may assert as the
// request changes it: nil for what it leaves out or writes back as stored.
// Only these are saved, so that a value written back cannot undo an
// administrator's change made since stored was read.
func changedSubjectAssertion(in *AppInput, stored *models.App) (may *bool, pattern *string) {
	at := in.Data.Attributes
	if at.MayAssertSubject != nil && *at.MayAssertSubject != stored.MayAssertSubject {
		may = at.MayAssertSubject
	}
	if at.AssertSubjectPattern != nil {
		// One that is not valid is a change, refused when it is saved.
		p, err := authidentity.NormalizeSubjectPattern(*at.AssertSubjectPattern)
		if err != nil || p != stored.AssertSubjectPattern {
			pattern = at.AssertSubjectPattern
		}
	}
	return may, pattern
}

// writeAgentError answers the App kind, agent and binding errors, and
// reports whether it did.
func writeAgentError(c *gin.Context, err error) bool {
	var ee *services.BindingEditionError
	var pe *models.SubjectPatternError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ee):
		jsonError(c, ee.Status(), "Enterprise Feature", ee.Error())
	case errors.Is(err, services.ErrAgentKeyNeedsPublish):
		writeAgentKeyNeedsPublish(c)
	case errors.Is(err, models.ErrAgentRevoked), errors.Is(err, models.ErrProjectOwnedAgent), errors.Is(err, models.ErrBindingTaken),
		errors.Is(err, models.ErrTokenClientRoute), errors.Is(err, services.ErrAgentAdminHold),
		errors.Is(err, services.ErrAgentSuspended), errors.Is(err, services.ErrAgentAwaitsApproval):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, models.ErrBindingNotOwner), errors.Is(err, services.ErrSubjectAssertionAdmin):
		jsonError(c, http.StatusForbidden, "Forbidden", err.Error())
	case errors.As(err, &pe):
		e := FieldError{Title: "Bad Request", Detail: pe.Error()}
		e.Source.Pointer = "/data/attributes/assert_subject_pattern"
		c.JSON(http.StatusBadRequest, FieldErrorResponse{Errors: []FieldError{e}})
	case errors.Is(err, models.ErrInvalidAppKind), errors.Is(err, models.ErrInvalidBinding):
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
	default:
		return false
	}
	return true
}

// agentListFilters reads GET /apps' agent filters: agent_status (the status
// shown: models.AgentsWithShownStatus), agent_type and min_assurance (exact
// matches), and user_id and project_id
// (the App's user and project). It writes a 400 and returns false for a
// value that is not one the field can hold.
func (a *API) agentListFilters(c *gin.Context) ([]func(*gorm.DB) *gorm.DB, bool) {
	var scopes []func(*gorm.DB) *gorm.DB
	where := func(cond string, v interface{}) {
		scopes = append(scopes, func(db *gorm.DB) *gorm.DB { return db.Where(cond, v) })
	}
	if v, ok := c.GetQuery("agent_status"); ok {
		if err := models.ValidateShownAgentStatus(v); err != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", "agent_status must be active, suspended, revoked or awaiting_approval")
			return nil, false
		}
		scopes = append(scopes, models.AgentsWithShownStatus(v))
	}
	if v, ok := c.GetQuery("agent_type"); ok {
		if v == "" {
			jsonError(c, http.StatusBadRequest, "Bad Request", "agent_type must not be empty")
			return nil, false
		}
		where("apps.agent_type = ?", v)
	}
	if v, ok := c.GetQuery("min_assurance"); ok {
		if v == "" || models.ValidateMinAssurance(v) != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", "min_assurance must be key, jwt, delegated or attested")
			return nil, false
		}
		where("apps.min_assurance = ?", v)
	}
	for _, f := range []struct{ param, column string }{{"user_id", "apps.user_id = ?"}, {"project_id", "apps.project_id = ?"}} {
		v, ok := c.GetQuery(f.param)
		if !ok {
			continue
		}
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil || id == 0 {
			jsonError(c, http.StatusBadRequest, "Bad Request", f.param+" must be a positive integer")
			return nil, false
		}
		where(f.column, uint(id))
	}
	return scopes, true
}

// AgentStatusResponse is an agent App after a status change.
type AgentStatusResponse struct {
	Data AppResponse `json:"data"`
	// Warnings, after a suspend or revoke, name the agent's Tyk keys that
	// Tyk has not confirmed to be off.
	Warnings []string `json:"warnings,omitempty"`
}

// setAgentStatus returns a handler moving an agent App to status.
//
// @Summary Suspend, reactivate or revoke an agent App
// @Description Sets an agent App's status (active, suspended, revoked). Suspend and revoke switch the App's key off (suspended_reason agent_suspended) and take its token client off the edges; reactivate switches the key back on only if the suspension switched it off (a key deactivated by hand stays off). An agent suspended here, its owner's suspension included, can be resumed only here: the portal's resume answers 409. Revoked is final (409 afterwards). Reactivating an agent that awaits approval answers 409: approve or reject it. After a suspend or revoke, warnings names the agent's Tyk keys that Tyk has not confirmed to be off. 400 for an App that is not an agent.
// @Tags apps
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} AgentStatusResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/suspend [post]
// @Router /apps/{id}/reactivate [post]
// @Router /apps/{id}/revoke [post]
// @Security BearerAuth
func (a *API) setAgentStatus(status string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 32)
		if err != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", "invalid App id")
			return
		}
		app, err := a.service.SetAgentStatus(uint(id), status, currentUserID(c))
		if writeAgentError(c, err) || writeProjectRefusal(c, err) {
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(c, http.StatusNotFound, "Not Found", "App not found")
			return
		}
		if err != nil {
			jsonError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
			return
		}
		data, ok := a.savedAppResponse(c, app, serializeApp(app))
		if !ok {
			return
		}
		out := AgentStatusResponse{Data: data}
		if status != models.AgentStatusActive {
			out.Warnings = a.service.MCPKeyWarnings(c.Request.Context(), app.ID, authz.Can(c, authz.FullAdmin))
		}
		c.JSON(http.StatusOK, out)
	}
}

// AppBindingInput adds an identity binding to an App.
type AppBindingInput struct {
	// Kind is key, token_client, token_subject, entra_agent, oauth_client,
	// cimd or spiffe. Token, SPIFFE and CIMD kinds need the Enterprise
	// Edition (402).
	Kind string `json:"kind" binding:"required"`
	// IssuerID and TenantID are a token kind's issuer and tenant.
	IssuerID uint   `json:"issuer_id,omitempty"`
	TenantID string `json:"tenant_id,omitempty"`
	// Value is what is bound: the App's credential id (key), the client
	// id, subject or agent object id (token kinds), the OAuth client id,
	// the client metadata URL (cimd) or the SPIFFE ID.
	Value string `json:"value" binding:"required"`
}

// AppBindingOutput is one identity binding of an App.
type AppBindingOutput struct {
	ID             uint   `json:"id"`
	Kind           string `json:"kind"`
	IssuerID       uint   `json:"issuer_id,omitempty"`
	TenantID       string `json:"tenant_id,omitempty"`
	Value          string `json:"value"`
	ApprovalStatus string `json:"approval_status"`
	// SwitchedOff is true for the App's own key when it is switched off: it
	// identifies no call until it is on. Only the portal's agent detail and
	// the list of an App's bindings say so.
	SwitchedOff bool `json:"switched_off,omitempty"`
	// AssuranceLevels are the assurance levels the gateways record for calls
	// identified this way, weakest first. An identity provider's client,
	// subject or Entra agent has two: jwt when the agent calls on its own,
	// delegated when its token also proves the user it acts for.
	AssuranceLevels []string `json:"assurance_levels" enums:"key,jwt,delegated,attested"`
}

// AppBindingsResponse lists an App's identity bindings.
type AppBindingsResponse struct {
	Data []AppBindingOutput `json:"data"`
	// OwnKey is there when the App has a key of its own, which identifies it
	// without a binding, whether or not a key binding is stored too.
	OwnKey *AppOwnKeyOutput `json:"own_key,omitempty"`
}

// AppOwnKeyOutput says that an App has a key of its own, and the assurance
// levels the gateways record for calls with it. It names nothing of the key.
type AppOwnKeyOutput struct {
	// SwitchedOff: the key is switched off, so it identifies no call until it
	// is on.
	SwitchedOff     bool     `json:"switched_off,omitempty"`
	AssuranceLevels []string `json:"assurance_levels" enums:"key,jwt,delegated,attested"`
}

func bindingOutput(b models.AppTokenBinding) AppBindingOutput {
	return AppBindingOutput{ID: b.ID, Kind: b.Kind, IssuerID: b.IssuerID, TenantID: b.TenantID, Value: b.ClientID, ApprovalStatus: b.ApprovalStatus,
		AssuranceLevels: assuranceLevels(b.Kind)}
}

// assuranceLevels is models.BindingAssurances for an answer: never null.
func assuranceLevels(kind string) []string {
	out := []string{}
	for _, level := range models.BindingAssurances(kind) {
		out = append(out, string(level))
	}
	return out
}

// listAppBindings lists an App's identity bindings.
//
// @Summary List an App's identity bindings
// @Description Every identity that resolves to the App: its key, token clients and subjects, Entra agent ids, OAuth clients, CIMD URLs and SPIFFE IDs. A binding resolves to one App only. assurance_levels are the assurance levels the gateways record for calls identified by the binding, weakest first (key, jwt, delegated, attested): two when it depends on whether the agent calls on its own (jwt) or for a user its token proves (delegated). own_key is there when the App has a key of its own, which identifies it without a stored binding. switched_off says, on both, that the key is switched off and identifies no call.
// @Tags apps
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} AppBindingsResponse
// @Failure 404 {object} ErrorResponse
// @Router /apps/{id}/bindings [get]
// @Security BearerAuth
func (a *API) listAppBindings(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid App id")
		return
	}
	bs, err := a.service.ListAppBindings(uint(id))
	var keyID uint
	var keyOn bool
	if err == nil {
		keyID, keyOn, err = a.service.AppOwnKey(uint(id))
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "App not found")
		return
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		return
	}
	out := make([]AppBindingOutput, 0, len(bs))
	for _, b := range bs {
		o := bindingOutput(b)
		o.SwitchedOff = keyID != 0 && !keyOn && b.Kind == models.AppBindingKey && b.ClientID == strconv.FormatUint(uint64(keyID), 10)
		out = append(out, o)
	}
	res := AppBindingsResponse{Data: out}
	if keyID != 0 {
		res.OwnKey = &AppOwnKeyOutput{AssuranceLevels: assuranceLevels(models.AppBindingKey), SwitchedOff: !keyOn}
	}
	c.JSON(http.StatusOK, res)
}

// createAppBinding adds an identity binding to an App.
//
// @Summary Add an identity binding to an App
// @Description 409 when the identity is already bound (to this App or another), or the App already has a token_client binding (change that one with PUT /apps/{id}/token-binding). 402 for a token, SPIFFE or CIMD binding in the Community Edition. 403 for an oauth_client binding of a client the caller does not own (admins may bind any client), and for a token_subject, entra_agent, spiffe or cimd binding by anyone but an admin; a subject or Entra agent already bound under another tenant of the issuer is 409.
// @Tags apps
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Param binding body AppBindingInput true "Binding"
// @Success 201 {object} AppBindingOutput
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/bindings [post]
// @Security BearerAuth
func (a *API) createAppBinding(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid App id")
		return
	}
	var in AppBindingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	b, err := a.service.CreateAppBinding(uint(id), models.AppTokenBinding{Kind: in.Kind, IssuerID: in.IssuerID, TenantID: in.TenantID, ClientID: in.Value}, currentUserID(c))
	if writeAgentError(c, err) {
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "App not found")
		return
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		return
	}
	c.JSON(http.StatusCreated, bindingOutput(*b))
}

// deleteAppBinding removes one identity binding of an App.
//
// @Summary Remove an identity binding from an App
// @Description 409 for the App's token_client binding: remove that one with DELETE /apps/{id}/token-binding.
// @Tags apps
// @Param id path int true "App ID"
// @Param bindingId path int true "Binding ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/bindings/{bindingId} [delete]
// @Security BearerAuth
func (a *API) deleteAppBinding(c *gin.Context) {
	id, err1 := strconv.ParseUint(c.Param("id"), 10, 32)
	bid, err2 := strconv.ParseUint(c.Param("bindingId"), 10, 32)
	if err1 != nil || err2 != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid id")
		return
	}
	err := a.service.DeleteAppBinding(uint(id), uint(bid), currentUserID(c))
	if writeAgentError(c, err) {
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "binding not found")
		return
	}
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", err.Error())
		return
	}
	c.Status(http.StatusNoContent)
}
