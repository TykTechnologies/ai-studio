package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/bypassfindings"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
)

// Users and keys that seem to use a coding agent around the gateway or its policy
// (services/bypassfindings, TAS-112).

// BypassFindingResponse is a finding.
type BypassFindingResponse struct {
	ID   uint              `json:"id"`
	Type models.BypassType `json:"type"`
	// Vendor is who reported it, empty for what the gateway saw itself.
	Vendor     string `json:"vendor,omitempty"`
	VendorName string `json:"vendor_name,omitempty"`
	// Actor is the vendor's address or name of the user, or its name or id of the
	// key. What would hide or reorder text is replaced.
	Actor     string `json:"actor,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
	// User is null for a key and for someone without a Studio user.
	User *IntegrityUser `json:"user"`
	// Detail is the client's versions of old_client, of unverified_policy the
	// policy pack that applies to the user, and of a vendor's report the features
	// used, if it names them.
	Detail string `json:"detail,omitempty"`
	// Status is open, acknowledged or gateway.
	Status string `json:"status"`
	// FirstSeenOn and LastSeenOn are UTC days, as 2026-12-31.
	FirstSeenOn    string         `json:"first_seen_on"`
	LastSeenOn     string         `json:"last_seen_on"`
	AcknowledgedBy *IntegrityUser `json:"acknowledged_by"`
	AcknowledgedAt *time.Time     `json:"acknowledged_at"`
}

// UnverifiableCallsResponse are an agent type's calls with a credential that can't
// carry a verified policy.
type UnverifiableCallsResponse struct {
	// Credential is app_key or external_token.
	Credential string `json:"credential"`
	AgentType  string `json:"agent_type"`
	Calls      int64  `json:"calls"`
	// LastSeenOn is a UTC day, as 2026-12-31.
	LastSeenOn string `json:"last_seen_on"`
}

// UnverifiableCallsMeta says which UTC days were counted, both included.
type UnverifiableCallsMeta struct {
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// CountedAt is when the calls were counted.
	CountedAt *time.Time `json:"counted_at,omitempty"`
	// More says that only those with the most calls are listed.
	More bool `json:"more"`
	// Pending says that the calls are being counted, and there is no count yet:
	// ask again in a few seconds.
	Pending bool `json:"pending"`
}

// BypassStatusInput is the body of PUT /bypass-findings/{id}/status.
type BypassStatusInput struct {
	Status string `json:"status" binding:"required"`
}

// requireBypassFindings answers 402 in Community Edition. No answer is cached.
func requireBypassFindings(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !config.IsEnterprise() {
		c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired("Bypass findings need the Enterprise Edition"))
		return
	}
	c.Next()
}

func (a *API) bypassFindingResponses(c *gin.Context, rows []models.BypassFinding) ([]BypassFindingResponse, error) {
	var ids []uint
	for _, r := range rows {
		ids = append(ids, r.UserID, r.AcknowledgedBy)
	}
	users, err := a.integrityUsers(c, ids)
	if err != nil {
		return nil, err
	}
	vendors := map[string]string{}
	for _, v := range vendorusage.Vendors() {
		vendors[v.ID] = v.Name
	}
	show := agentgovernance.DisplayName
	out := make([]BypassFindingResponse, len(rows))
	for i, r := range rows {
		out[i] = BypassFindingResponse{ID: r.ID, Type: r.Type, Vendor: r.Vendor, VendorName: vendors[r.Vendor], Actor: show(r.Actor), AgentType: show(r.AgentType),
			User: users.of(r.UserID), Detail: strings.Join(displayNames(strings.Split(r.Detail, ", ")), ", "), Status: r.Status,
			FirstSeenOn: r.FirstSeenAt.UTC().Format(time.DateOnly), LastSeenOn: r.LastSeenAt.UTC().Format(time.DateOnly),
			AcknowledgedBy: users.of(r.AcknowledgedBy), AcknowledgedAt: r.AcknowledgedAt}
	}
	return out, nil
}

// @Summary List bypass findings
// @Description Users and keys that seem to use a coding agent around the gateway or its policy, the last seen first (Enterprise). A user or key without a finding is no proof that it doesn't.
// @Tags vendor-usage
// @Produce json
// @Param status query string false "open, acknowledged or gateway"
// @Param type query string false "not_on_gateway, unknown_key, unverified_policy or old_client"
// @Param id query int false "Only this finding"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "1 to 100, default 25"
// @Success 200 {object} map[string]interface{} "{data: [BypassFindingResponse], meta: IntegrityListMeta}"
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /bypass-findings [get]
// @Security BearerAuth
func (a *API) listBypassFindings(c *gin.Context) {
	meta, offset, ok := integrityPage(c)
	if !ok {
		return
	}
	status, ok := oneOf(c, "status", models.BypassOpen, models.BypassAcknowledged, models.BypassGateway)
	if !ok {
		return
	}
	typ, ok := oneOf(c, "type", string(models.BypassNotOnGateway), string(models.BypassUnknownKey), string(models.BypassUnverifiedPolicy), string(models.BypassOldClient))
	if !ok {
		return
	}
	q := a.integrityDB(c).Model(&models.BypassFinding{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	if typ != "" {
		q = q.Where("type = ?", typ)
	}
	if v, given := c.GetQuery("id"); given {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", "Invalid id")
			return
		}
		q = q.Where("id = ?", id)
	}
	var rows []models.BypassFinding
	err := q.Count(&meta.TotalCount).Error
	if err == nil {
		err = q.Order("last_seen_at DESC, id DESC").Offset(offset).Limit(meta.PageSize).Find(&rows).Error
	}
	var out []BypassFindingResponse
	if err == nil {
		out, err = a.bypassFindingResponses(c, rows)
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": meta})
}

// @Summary Count agent calls that cannot carry a verified policy
// @Description Calls of coding agents through the gateways with an App key or an external token in the last seven whole UTC days, per agent type, the most calls first. Each replica counts them once a day, on the first request: meta.pending says that it has no count yet, and meta.from and meta.to say which days were counted. They are no findings: only an agent's own sign-in names its policy (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Success 200 {object} map[string]interface{} "{data: [UnverifiableCallsResponse], meta: UnverifiableCallsMeta}"
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /bypass-findings/unverifiable-calls [get]
// @Security BearerAuth
func (a *API) listUnverifiableCalls(c *gin.Context) {
	count, err := a.unverifiableCounts.Get(c.Request.Context(), a.service.DB, time.Now())
	if err != nil {
		integrityError(c, err)
		return
	}
	if count == nil {
		c.JSON(http.StatusOK, gin.H{"data": []UnverifiableCallsResponse{}, "meta": UnverifiableCallsMeta{Pending: true}})
		return
	}
	out := make([]UnverifiableCallsResponse, len(count.Calls))
	for i, u := range count.Calls {
		out[i] = UnverifiableCallsResponse{Credential: u.Credential, AgentType: u.AgentType, Calls: u.Calls, LastSeenOn: u.LastOn.Format(time.DateOnly)}
	}
	c.JSON(http.StatusOK, gin.H{"data": out, "meta": UnverifiableCallsMeta{From: count.From.Format(time.DateOnly), To: count.To.AddDate(0, 0, -1).Format(time.DateOnly), CountedAt: &count.At, More: count.More}})
}

// @Summary Acknowledge a bypass finding
// @Description acknowledged keeps it quiet until something new happens, and says of a key that it is known. gateway says that the user or key is the gateway's own at the vendor: it opens no finding any more. open takes either back (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Produce json
// @Param id path int true "Finding id"
// @Param status body BypassStatusInput true "open, acknowledged or gateway"
// @Success 200 {object} map[string]BypassFindingResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /bypass-findings/{id}/status [put]
// @Security BearerAuth
func (a *API) setBypassFindingStatus(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusNotFound, "Not Found", "not found")
		return
	}
	var in BypassStatusInput
	if !identityBody(c, maxIdentityBody, &in, "status is required") {
		return
	}
	before, after, err := bypassfindings.SetStatus(a.integrityDB(c), uint(id), in.Status, currentUserID(c), time.Now())
	if errors.Is(err, bypassfindings.ErrStatus) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	var out []BypassFindingResponse
	if err == nil {
		if before.Status != after.Status {
			audit.ReportChange(c, audit.Change{ID: strconv.FormatUint(id, 10), Old: &before, New: &after})
		}
		out, err = a.bypassFindingResponses(c, []models.BypassFinding{after})
	}
	if err != nil {
		integrityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out[0]})
}
