package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The audit events of the identity contract's section 9 (TAS-119). They are
// no-ops in the Community Edition, like the rest of the audit trail.

// agentAuditActions names a change to each agent status.
var agentAuditActions = map[string]string{
	models.AgentStatusActive:    "Agent reactivated",
	models.AgentStatusSuspended: "Agent suspended",
	models.AgentStatusRevoked:   "Agent revoked",
}

// auditDetails is an audit record's Diff holding facts rather than changes:
// each value is shown as the field's new one.
func auditDetails(facts map[string]any) map[string]any {
	out := make(map[string]any, len(facts))
	for k, v := range facts {
		out[k] = map[string]any{"new": v}
	}
	return out
}

// setAuditDiff stores diff on rec.
func setAuditDiff(rec *models.AuditRecord, diff map[string]any) {
	if b, err := json.Marshal(diff); err == nil {
		rec.Diff = models.RawJSON(b)
	}
}

// auditAgentStatus records that an agent's status changed from previous to
// status; nothing when it did not. userID is who changed it. A change that
// came through a project membership (viaMembership) reaches here without
// its user: the record then has no actor and says how the change came, and
// carries the request's audit id when ctx has it, which leads to the user.
func (s *Service) auditAgentStatus(ctx context.Context, appID uint, previous, status string, userID uint, viaMembership bool) {
	a := s.Audit()
	if a == nil || previous == status {
		return
	}
	id := strconv.FormatUint(uint64(appID), 10)
	now := time.Now().UTC()
	rec := &models.AuditRecord{
		RequestID:    audit.RequestIDFrom(ctx),
		Timestamp:    now,
		Action:       agentAuditActions[status],
		Method:       "SYSTEM",
		URL:          "agent://" + id + "/status",
		Route:        "agent/status",
		Status:       200,
		ResourceType: "agent",
		ResourceID:   id,

		ActorVerification:   string(authidentity.VerificationNone),
		SubjectVerification: string(authidentity.VerificationNone),
	}
	if rec.RequestID == "" {
		rec.RequestID = fmt.Sprintf("agent-status-%d-%d", appID, now.UnixNano())
	}
	diff := map[string]any{"agent_status": map[string]any{"old": previous, "new": status}}
	var app models.App
	if err := s.DB.Select("id", "name", "project_id").First(&app, appID).Error; err == nil {
		rec.ResourceName = app.Name
		if viaMembership && app.ProjectID != nil {
			diff["project_id"] = map[string]any{"new": *app.ProjectID}
		}
	}
	if viaMembership {
		diff["changed_through"] = map[string]any{"new": "project membership"}
	}
	setAuditUser(s.DB, rec, userID)
	setAuditDiff(rec, diff)
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Agent App %d: audit record of its status change to %s dropped: %v", appID, status, err)
	}
}

// auditSubjectAssertion records that spec's administrator changed which
// subjects an agent may assert (R9), from was to is: the fields that changed
// only. It says when the pattern allows any value.
func (s *Service) auditSubjectAssertion(app *models.App, spec *AgentSpec, was, is models.SubjectAssertion) {
	a := s.Audit()
	if a == nil || spec == nil || spec.Admin == nil || was == is {
		return
	}
	id := strconv.FormatUint(uint64(app.ID), 10)
	now := time.Now().UTC()
	rec := &models.AuditRecord{
		RequestID:    spec.Admin.RequestID,
		Timestamp:    now,
		Action:       "Agent subject assertion changed",
		Method:       "SYSTEM",
		URL:          "agent://" + id + "/subject-assertion",
		Route:        "agent/subject-assertion",
		Status:       200,
		ResourceType: "agent",
		ResourceID:   id,
		ResourceName: app.Name,

		ActorVerification:   string(authidentity.VerificationNone),
		SubjectVerification: string(authidentity.VerificationNone),
	}
	if rec.RequestID == "" {
		rec.RequestID = fmt.Sprintf("agent-subject-assertion-%d-%d", app.ID, now.UnixNano())
	}
	diff := map[string]any{}
	if was.May != is.May {
		diff["may_assert_subject"] = map[string]any{"old": was.May, "new": is.May}
	}
	if was.Pattern != is.Pattern {
		diff["assert_subject_pattern"] = map[string]any{"old": was.Pattern, "new": is.Pattern}
	}
	if is.May && is.Pattern == "" {
		diff["subjects_allowed"] = map[string]any{"new": "any value"}
	}
	setAuditUser(s.DB, rec, spec.Admin.UserID)
	setAuditDiff(rec, diff)
	if err := a.Record(context.Background(), rec); err != nil {
		logger.Warnf("Agent App %d: audit record of its subject assertion change dropped: %v", app.ID, err)
	}
}

// setAuditUser makes the user, who is signed in, the record's actor. One
// that cannot be read is recorded by id alone.
func setAuditUser(db *gorm.DB, rec *models.AuditRecord, userID uint) {
	if userID == 0 {
		return
	}
	rec.UserID, rec.ActorVerification = userID, string(authidentity.VerificationVerified)
	var u models.User
	if err := db.Select("id", "email", "name", "account_type").First(&u, userID).Error; err != nil {
		return
	}
	rec.UserEmail, rec.UserName, rec.ActorType = u.Email, u.Name, u.AuditActorType()
}

// IdentityDenialEdge is the edge that reported a refusal, as its connection
// authenticated it.
type IdentityDenialEdge struct {
	EdgeID    string
	Namespace string
}

// ErrIdentityDenialRefused is returned for an edge's report that names an
// App or resource the edge does not serve, or a code that is not audited.
var ErrIdentityDenialRefused = errors.New("the report does not match this control plane's objects")

// identityDenialActions names the audited refusals.
var identityDenialActions = map[string]string{
	authidentity.ErrInsufficientIdentityAssurance: "Identity assurance denied",
	authidentity.ErrDelegationDepthExceeded:       "Delegation depth denied",
	authidentity.ErrOnBehalfOfNotPermitted:        "On-behalf-of hint rejected",
	authidentity.ErrInvalidToken:                  "Agent token refused",
}

// identityDenialTimeout bounds recording one refusal. It is under the time
// identityaudit.Reporter.Close waits, so none is still being recorded when
// the audit trail stops.
const identityDenialTimeout = identityaudit.CloseWait - time.Second

// maxDenialDetail bounds a refusal's reason, which may come from an edge.
const maxDenialDetail = 512

// IdentityDenialRecorder writes refused requests to the audit trail. A
// headless control plane, which has no Service, builds its own.
type IdentityDenialRecorder struct {
	DB *gorm.DB
	// Audit is the audit trail; nil, or returning nil, records nothing.
	Audit func() audit.Service
}

// RecordIdentityDenial is IdentityDenialRecorder.RecordIdentityDenial with
// this service's database and audit trail.
func (s *Service) RecordIdentityDenial(ctx context.Context, d identityaudit.Denial, edge *IdentityDenialEdge) error {
	return (&IdentityDenialRecorder{DB: s.DB, Audit: s.Audit}).RecordIdentityDenial(ctx, d, edge)
}

// RecordIdentityDenial writes a refused request to the audit trail
// (contract section 9). edge is nil for Studio's own gateway; for a
// Microgateway's report, the App and the resource must exist and be served
// in its namespace, and the names in the record are read here.
func (s *IdentityDenialRecorder) RecordIdentityDenial(ctx context.Context, d identityaudit.Denial, edge *IdentityDenialEdge) error {
	if s.Audit == nil {
		return nil
	}
	a := s.Audit()
	if a == nil {
		return nil
	}
	action, ok := identityDenialActions[d.Code]
	if !ok || !d.Recordable() || d.Ignored && d.Code != authidentity.ErrOnBehalfOfNotPermitted {
		return ErrIdentityDenialRefused
	}
	ctx, cancel := context.WithTimeout(ctx, identityDenialTimeout)
	defer cancel()
	db := s.DB.WithContext(ctx)
	app, err := denialObject(db, "apps", d.AppID, edge)
	if err != nil {
		return err
	}
	// Studio's own gateway has no agent registry: an agent's key gives the App
	// as the actor (rule R7), and no agent id.
	if d.AgentID == 0 && app.Kind == models.AppKindAgent && d.ActorVerification == authidentity.VerificationVerified &&
		d.ActorID == strconv.FormatUint(uint64(d.AppID), 10) {
		d.AgentID = d.AppID
	}
	agent := auditObject{}
	if d.AgentID != 0 {
		if agent, err = denialObject(db, "apps", d.AgentID, edge); err != nil {
			return err
		}
		if agent.Kind != models.AppKindAgent {
			return ErrIdentityDenialRefused
		}
	}
	now := time.Now().UTC()
	rec := &models.AuditRecord{
		RequestID: models.BoundAuditText(d.RequestID, 64),
		Timestamp: now,
		Action:    action,
		Method:    "SYSTEM",
		Route:     "gateway/identity-denial",
		Status:    authidentity.NewError(d.Code, "").Status(),
		Error:     d.Code,

		ActorVerification:   string(authidentity.VerificationNone),
		SubjectVerification: string(authidentity.VerificationNone),
	}
	if rec.RequestID == "" {
		rec.RequestID = fmt.Sprintf("identity-denial-%d-%d", d.AppID, now.UnixNano())
	}
	if detail := models.BoundAuditText(d.Detail, maxDenialDetail); detail != "" {
		rec.Error += ": " + detail
	}
	if d.Ignored {
		// The request went on; what became of it is not known here.
		rec.Action, rec.Status = "On-behalf-of hint ignored", http.StatusOK
	}

	// The resource; the caller's App when the request named none.
	switch {
	case d.ResourceType != "":
		table, ok := denialResourceTables[d.ResourceType]
		if !ok {
			return ErrIdentityDenialRefused
		}
		res, err := denialObject(db, table, d.ResourceID, edge)
		if err != nil {
			return err
		}
		rec.ResourceType, rec.ResourceID, rec.ResourceName = d.ResourceType, strconv.FormatUint(uint64(d.ResourceID), 10), res.Name
	case d.AgentID != 0:
		rec.ResourceType, rec.ResourceID, rec.ResourceName = "agent", strconv.FormatUint(uint64(d.AgentID), 10), agent.Name
	default:
		rec.ResourceType, rec.ResourceID, rec.ResourceName = "app", strconv.FormatUint(uint64(d.AppID), 10), app.Name
	}
	rec.URL = "gateway://" + rec.ResourceType + "/" + rec.ResourceID

	// The actor: the agent, which the gateway resolved from the credential,
	// then an actor that is no agent here, then the user whose own
	// credential it was. An App's shared key names nobody. An actor or
	// subject the caller only declared is recorded as that. The edge is
	// trusted for user_id, as for who authenticated at all: the record
	// names the edge.
	facts := map[string]any{"code": d.Code, "app_id": d.AppID, "app": app.Name}
	subject := models.BoundTraceIdentity(d.SubjectID)
	switch {
	case d.AgentID != 0:
		rec.ActorType, rec.UserName, rec.OnBehalfOf = models.AuditActorAgent, agent.Name, subject
		rec.ActorVerification = string(authidentity.VerificationVerified)
		facts["agent_id"] = d.AgentID
	case d.ActorID != "":
		rec.ActorType, rec.UserName, rec.OnBehalfOf = models.AuditActorAgent, models.BoundTraceIdentity(d.ActorID), subject
		rec.ActorVerification = auditVerification(d.ActorVerification)
		// Its name alone may read like an agent's here: say whose it is.
		if d.ActorIssuer != "" {
			facts["actor_issuer"] = models.BoundTraceIdentity(d.ActorIssuer)
		}
	case d.UserID != 0:
		setAuditUser(db, rec, d.UserID)
		rec.ActorVerification = auditVerification(d.SubjectVerification)
	default:
		rec.OnBehalfOf = subject
	}
	if rec.OnBehalfOf != "" {
		rec.SubjectVerification = auditVerification(d.SubjectVerification)
		if d.SubjectIssuer != "" {
			facts["on_behalf_of_issuer"] = models.BoundTraceIdentity(d.SubjectIssuer)
		}
	}
	if d.Suppressed > 0 {
		facts["suppressed_since_last_record"] = d.Suppressed
	}
	if edge != nil {
		facts["edge_id"], facts["edge_namespace"] = edge.EdgeID, edge.Namespace
	}
	setAuditDiff(rec, auditDetails(facts))
	return a.Record(ctx, rec)
}

// auditVerification is how an identity was established, for a record. One
// a gateway does not say, or says in a way unknown here, is declared.
func auditVerification(v authidentity.Verification) string {
	switch v {
	case authidentity.VerificationVerified, authidentity.VerificationAsserted:
		return string(v)
	}
	return string(authidentity.VerificationDeclared)
}

// denialResourceTables are the tables of the resources a refusal can name,
// by the type the proxy gives them (proxy.AuthTarget*).
var denialResourceTables = map[string]string{
	"llm":             "llms",
	"datasource":      "datasources",
	"tool":            "tools",
	"model_router":    "model_routers",
	"semantic_router": "semantic_routers",
	"plugin":          "plugins",
}

// BoundEdgeDenial prepares an edge's report for the rate limit, which holds
// on to it: false when it cannot be recorded, otherwise its texts are cut to
// what a record keeps.
func BoundEdgeDenial(d *identityaudit.Denial) bool {
	if _, ok := denialResourceTables[d.ResourceType]; !ok && d.ResourceType != "" {
		return false
	}
	if !d.Recordable() || d.Suppressed < 0 || d.Ignored && d.Code != authidentity.ErrOnBehalfOfNotPermitted {
		return false
	}
	d.Suppressed = min(d.Suppressed, math.MaxInt32)
	d.RequestID = models.BoundAuditText(d.RequestID, 64)
	d.Detail = models.BoundAuditText(d.Detail, maxDenialDetail)
	for _, id := range []*string{&d.ActorID, &d.ActorIssuer, &d.SubjectID, &d.SubjectIssuer} {
		*id = models.BoundTraceIdentity(*id)
	}
	if d.ActorVerification != "" {
		d.ActorVerification = authidentity.Verification(auditVerification(d.ActorVerification))
	}
	if d.SubjectVerification != "" {
		d.SubjectVerification = authidentity.Verification(auditVerification(d.SubjectVerification))
	}
	return true
}

// auditObject is what a record says about an App or a resource.
type auditObject struct {
	Name, Namespace, Kind string
}

// denialObject reads the object a refusal names from table. An edge may
// name only one it serves: global, or in its namespace.
func denialObject(db *gorm.DB, table string, id uint, edge *IdentityDenialEdge) (auditObject, error) {
	var o auditObject
	cols := []string{"name", "namespace"}
	if table == "apps" {
		cols = append(cols, "kind")
	}
	err := db.Table(table).Select(cols).Where("id = ? AND deleted_at IS NULL", id).Take(&o).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return o, ErrIdentityDenialRefused
	}
	if err != nil {
		return o, err
	}
	if edge != nil && o.Namespace != "" && models.CanonicalNamespace(o.Namespace) != models.CanonicalNamespace(edge.Namespace) {
		return o, ErrIdentityDenialRefused
	}
	return o, nil
}
