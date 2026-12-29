package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Workload Authorization Grants at Studio's OAuth server (TAS-154, preview).
// The API layer validates the grant and looks up or registers its agent
// (Enterprise); this file issues the approved agent's token.

// WAGRefusal is a refused WAG, in the form of a refused ID-JAG.
type WAGRefusal = IDJAGRefusal

// WAGClientGrantType is the only grant type an internal client (WAGClientID)
// lists. No endpoint offers it: an empty list would mean the default grants.
const WAGClientGrantType = "urn:tyk:params:oauth:grant-type:internal-wag"

// AnyIssuerAcceptsWAG reports whether an enabled token issuer accepts WAGs:
// the grant is offered only then.
func AnyIssuerAcceptsWAG(db *gorm.DB) (bool, error) {
	var n int64
	err := db.Model(&models.TokenIssuer{}).Where("enabled = ? AND accept_wag = ?", true, true).Limit(1).Count(&n).Error
	return n > 0, err
}

// WAGNotRegistered refuses an agent that has no approved Agent App and is not
// waiting for one.
func WAGNotRegistered(reason string) *WAGRefusal {
	return &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant",
		Description: "The agent is not registered. Ask an AI Studio administrator.", Reason: reason}
}

// WAGAppRefusal says why the App of an approved agent is not served:
// agent_suspended for a suspended or revoked Agent, invalid_grant otherwise.
// It is nil for an App in service.
func WAGAppRefusal(db *gorm.DB, appID uint) (*models.App, *WAGRefusal, error) {
	inactive := func(format string, args ...any) *WAGRefusal {
		return &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant",
			Description: "The agent's App is not active.", Reason: fmt.Sprintf(format, args...)}
	}
	var app models.App
	err := db.First(&app, appID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, inactive("App %d no longer exists", appID), nil
	}
	if err != nil {
		return nil, nil, err
	}
	// AgentUsable is true for an App that is no agent.
	if !app.IsAgent() {
		return nil, WAGNotRegistered(fmt.Sprintf("App %d is not an Agent", appID)), nil
	}
	if !app.AgentUsable() {
		return nil, &WAGRefusal{Status: http.StatusForbidden, Code: IDJAGErrAgentSuspended,
			Description: "The client's Agent is suspended or revoked.",
			Reason:      fmt.Sprintf("agent App %d is %s", appID, app.AgentStatus)}, nil
	}
	if !app.IsActive {
		return nil, inactive("agent App %d is inactive", appID), nil
	}
	// The token carries App.UserID, and Studio refuses a token whose user is
	// gone or disabled. This is stricter than AppsNotServed on purpose: a
	// project's App stays in service without its creator, but a token that
	// names a disabled creator would not work.
	var owner models.User
	err = db.Select("id", "disabled").First(&owner, app.UserID).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	if err != nil || owner.Disabled {
		return nil, inactive("user %d, who owns agent App %d, is not active", app.UserID, appID), nil
	}
	return &app, nil, nil
}

// WAGTokenRequest is a validated WAG of an approved agent.
type WAGTokenRequest struct {
	Grant *ta.WAGResult
	// AppID is the Agent App that the agent's binding leads to.
	AppID uint
	// Scope is the request's scope parameter ("" for llm).
	Scope string
	// Resources are the request's resource parameters (RFC 8707), and
	// GatewayURLs the base URLs of the gateways they may name.
	Resources   []string
	GatewayURLs []string
	// At is where the request came from, for the audit trail.
	At TokenRequest
}

// IssueWAGToken issues the access token of a validated WAG: scope llm, for the
// agent's App, for as long as the issuer says (not cut at the grant's exp).
// There is no refresh token: the agent presents a new grant.
//
// The grant is used up (its jti) once everything else has been checked, so a
// refused one can be presented again, and before the token is written, so that
// it gives one token at most.
func (s *Service) IssueWAGToken(ctx context.Context, req WAGTokenRequest) (*IssuedTokens, *WAGRefusal, error) {
	g := req.Grant
	if refusal := wagScopeRefusal(g.Scope, req.Scope); refusal != nil {
		return nil, refusal, nil
	}
	for _, r := range req.Resources {
		if !resourceUnder(r, req.GatewayURLs) {
			return nil, &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_target",
				Description: "The resource is not served by this server.",
				Reason:      "the resource is not under PROXY_URL or AGENT_GATEWAY_URL"}, nil
		}
	}

	// The token names this binding, and is accepted only while it leads to
	// the App.
	binding, err := models.FindAppBinding(s.DB, models.AppBindingTokenClient, g.IssuerID, g.TenantID, g.Subject)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, err
	}
	if err != nil || binding.AppID != req.AppID || binding.ApprovalStatus != models.TokenBindingApproved {
		return nil, WAGNotRegistered(fmt.Sprintf("no approved binding leads to App %d", req.AppID)), nil
	}
	app, refusal, err := WAGAppRefusal(s.DB, req.AppID)
	if err != nil || refusal != nil {
		return nil, refusal, err
	}
	var issuer models.TokenIssuer
	if err := s.DB.First(&issuer, g.IssuerID).Error; err != nil {
		return nil, nil, fmt.Errorf("token issuer %d of a validated WAG: %w", g.IssuerID, err)
	}
	// Validation can take a while (it may fetch the issuer's keys), so the
	// issuer may have been switched off since.
	switchedOff := &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant",
		Description: "The assertion is not valid for this server.",
		Reason:      "the issuer no longer accepts workload authorization grants"}
	if !issuer.Enabled || !issuer.AcceptWAG {
		return nil, switchedOff, nil
	}
	if issuer.WAGTokenTTLSeconds <= 0 {
		return nil, nil, fmt.Errorf("token issuer %d has no lifetime for the tokens of WAGs", issuer.ID)
	}
	identity, err := json.Marshal(models.AccessTokenIdentity{
		Actor:   &authidentity.Principal{Issuer: g.Issuer, ID: g.Subject, Verification: authidentity.VerificationVerified},
		Binding: &models.AccessTokenBinding{IssuerID: g.IssuerID, TenantID: g.TenantID, ClientID: g.Subject},
	})
	if err != nil {
		return nil, nil, err
	}
	clientID, err := s.ensureWAGClient(&issuer)
	if err != nil {
		return nil, nil, err
	}

	// Not in a transaction: on PostgreSQL a refused insert aborts one.
	err = models.ConsumeClientAssertionJTI(s.DB, clientID, g.JTI, g.ExpiresAt, time.Now())
	if errors.Is(err, models.ErrAssertionReplayed) {
		if s.auditWAGOnce(clientID+"/reused", g.JTI, g.ExpiresAt) {
			s.auditWAG(ctx, "WAG Reused", http.StatusBadRequest,
				"a workload authorization grant that already gave a token was presented again; it was refused", g, app.ID, req.At)
		}
		return nil, &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant",
			Description: "The assertion was already used.", Reason: "the grant's jti was used before"}, nil
	}
	if err != nil {
		return nil, nil, err
	}

	lifetime := time.Duration(issuer.WAGTokenTTLSeconds) * time.Second
	_, value, err := NewAccessTokenService(s.DB).CreateAccessToken(CreateAccessTokenArgs{
		ClientID:  clientID,
		UserID:    app.UserID,
		Scope:     oauthscope.LLM,
		ExpiresIn: lifetime,
		AppID:     &app.ID,
		Grant:     models.AccessTokenGrantWAG,
		Identity:  string(identity),
	})
	if err != nil {
		return nil, nil, err
	}
	// Switching WAG off saves the issuer and then ends its tokens. So either
	// that ended this token too, or the switch shows here. Without this check
	// a Microgateway could accept the token until it expires.
	var now models.TokenIssuer
	err = s.DB.Select("id", "enabled", "accept_wag").First(&now, issuer.ID).Error
	if err != nil || !now.Enabled || !now.AcceptWAG {
		if err := errors.Join(err, s.RevokeOAuthClientTokens(clientID)); err != nil {
			return nil, nil, fmt.Errorf("token issuer %d after issuing a token: %w", issuer.ID, err)
		}
		return nil, switchedOff, nil
	}
	s.auditWAG(ctx, "WAG Token Issued", http.StatusOK, "", g, app.ID, req.At)
	return &IssuedTokens{AccessToken: value, ExpiresIn: lifetime, Scope: oauthscope.LLM}, nil, nil
}

// wagScopeRefusal refuses a request for anything but llm, and a grant whose own
// scope claim leaves llm out.
func wagScopeRefusal(granted, requested string) *WAGRefusal {
	refuse := func(reason string) *WAGRefusal {
		return &WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_scope",
			Description: "Only the llm scope is issued for this grant.", Reason: reason}
	}
	if slices.ContainsFunc(strings.Fields(requested), func(s string) bool { return s != oauthscope.LLM }) {
		return refuse("the request asks for another scope than llm")
	}
	if g := strings.Fields(granted); len(g) > 0 && !slices.Contains(g, oauthscope.LLM) {
		return refuse("the grant's scope claim does not include llm")
	}
	return nil
}

// resourceUnder reports whether resource is one of the base URLs or below it.
func resourceUnder(resource string, bases []string) bool {
	r, ok := comparableURL(resource)
	return ok && slices.ContainsFunc(bases, func(base string) bool {
		b, ok := comparableURL(base)
		return ok && r.Scheme == b.Scheme && r.Host == b.Host &&
			(r.Path == b.Path || strings.HasPrefix(r.Path, strings.TrimSuffix(b.Path, "/")+"/"))
	})
}

// comparableURL is an http(s) URL with its scheme and host in lower case, no
// default port and a clean path. RFC 8707 allows a resource no fragment.
func comparableURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.Contains(raw, "#") {
		return nil, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Host), ":")
	host = strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[u.Scheme])
	return &url.URL{Scheme: u.Scheme, Host: host, Path: path.Clean("/" + u.Path)}, true
}

// ensureWAGClient returns the client id that the tokens of the issuer's WAGs
// belong to, and creates its row on first use: an edge accepts no token whose
// client is unknown. Nobody can use the client itself: it has no secret, no
// redirect URI and no grant that an endpoint offers.
func (s *Service) ensureWAGClient(issuer *models.TokenIssuer) (string, error) {
	clientID := WAGClientID(issuer.ID)
	var n int64
	if err := s.DB.Model(&models.OAuthClient{}).Where("client_id = ?", clientID).Count(&n).Error; err != nil || n > 0 {
		return clientID, err
	}
	err := s.DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "client_id"}}, DoNothing: true}).
		Omit(clause.Associations).Create(&models.OAuthClient{
		ClientID:                clientID,
		ClientName:              "Workload Authorization Grants of token issuer " + strconv.FormatUint(uint64(issuer.ID), 10),
		Scope:                   oauthscope.LLM,
		TokenEndpointAuthMethod: "none",
		GrantTypes:              WAGClientGrantType,
	}).Error
	return clientID, err
}

// AuditWAGAgentRegistered records in the audit trail (a no-op in Community
// Edition) that g registered its agent, whose App appID awaits approval. Of
// several first grants presented at once, one is recorded.
func (s *Service) AuditWAGAgentRegistered(ctx context.Context, g *ta.WAGResult, appID uint, at TokenRequest) {
	if s.auditWAGOnce(WAGClientID(g.IssuerID)+"/registered", strconv.FormatUint(uint64(appID), 10), time.Now().Add(time.Hour)) {
		s.auditWAG(ctx, "WAG Agent Registered", http.StatusBadRequest,
			"an unknown agent presented a workload authorization grant; it awaits approval by an administrator", g, appID, at)
	}
}

// AuditWAGLimitReached records in the audit trail that g's agent was not
// registered, because too many agents of its issuer await approval: once an
// hour for each issuer, whichever agent asked.
func (s *Service) AuditWAGLimitReached(ctx context.Context, g *ta.WAGResult, at TokenRequest) {
	hour := time.Now().UTC().Truncate(time.Hour)
	if s.auditWAGOnce(WAGClientID(g.IssuerID)+"/waiting-limit", hour.Format(time.RFC3339), hour.Add(time.Hour)) {
		s.auditWAG(ctx, "WAG Waiting Limit Reached", http.StatusBadRequest,
			"too many agents of this issuer await approval, so new ones are not registered. Recorded at most once an hour for each issuer", g, 0, at)
	}
}

// auditWAGOnce reports whether a record about key is the first until expires,
// across every replica, so that a grant presented over and over cannot fill the
// audit trail. It remembers in the table of used assertions, where scope
// cannot be the id of a client.
func (s *Service) auditWAGOnce(scope, key string, expires time.Time) bool {
	if s.Audit() == nil {
		return false
	}
	err := models.ConsumeClientAssertionJTI(s.DB, scope, key, expires, time.Now())
	if err != nil && !errors.Is(err, models.ErrAssertionReplayed) {
		logger.Warnf("Audit trail: whether a record of %s was written before could not be read, so none is: %v", scope, err)
	}
	return err == nil
}

// auditWAG stores a record about g, which was verified. It holds neither the
// grant nor a token. appID is 0 for an agent without an App.
func (s *Service) auditWAG(ctx context.Context, action string, status int, message string, g *ta.WAGResult, appID uint, at TokenRequest) {
	a := s.Audit()
	if a == nil {
		return
	}
	// The record outlives the request, which the client may have left.
	ctx = context.WithoutCancel(ctx)
	id := audit.RequestIDFrom(ctx)
	if id == "" {
		id = fmt.Sprintf("wag-%d-%d", g.IssuerID, time.Now().UnixNano())
	}
	rec := &models.AuditRecord{
		RequestID: id, Timestamp: time.Now().UTC(),
		IP: at.IP, UserAgent: auditUserAgent(at.UserAgent), URL: at.Path, Route: at.Route, Method: http.MethodPost,
		UserName: g.Subject, ActorType: models.AuditActorAgent, ActorVerification: string(authidentity.VerificationVerified),
		Action: action, Status: status, Error: message,
		ResourceType: "token_issuer", ResourceID: strconv.FormatUint(uint64(g.IssuerID), 10), ResourceName: g.IssuerSlug,
	}
	if appID != 0 {
		rec.ResourceType, rec.ResourceID, rec.ResourceName = "app", strconv.FormatUint(uint64(appID), 10), ""
	}
	details := map[string]any{"issuer_id": g.IssuerID, "issuer": g.IssuerSlug, "iss": g.Issuer, "tenant": g.TenantID,
		"sub": g.Subject, "app_id": appID, "jti": g.JTI, "address": at.IP}
	if b, err := json.Marshal(details); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Audit record %q of token issuer %d lost: %v", action, g.IssuerID, err)
	}
}
