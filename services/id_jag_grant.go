package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ID-JAG at Studio's OAuth server (contract rule R5, TAS-84 znqr.39). A
// client presents an ID-JAG with the jwt-bearer grant; the API layer
// authenticates the client and validates the assertion (Enterprise), and
// this file decides what the token is for: the Agent App the client is
// bound to, acting for the ID-JAG's subject's Studio user.

// IDJAGRefusal is a refused ID-JAG grant: the OAuth error to answer with
// (Code, Description, at Status) and why, for the log (Reason; never sent).
type IDJAGRefusal struct {
	Status      int
	Code        string
	Description string
	Reason      string
}

func (r *IDJAGRefusal) Error() string { return r.Code + ": " + r.Reason }

// ID-JAG refusal codes beyond RFC 6749's: an Agent that is suspended or
// revoked (as the gateway answers it).
const IDJAGErrAgentSuspended = "agent_suspended"

// IDJAGAgentApp returns the Agent App clientID is bound to, which an
// ID-JAG token is issued for, or the refusal: unauthorized_client when the
// client has no Agent binding or its App is inactive, agent_suspended when
// the agent is suspended or revoked.
func IDJAGAgentApp(db *gorm.DB, clientID string) (*models.App, *IDJAGRefusal, error) {
	app, err := models.OAuthClientAgentApp(db, clientID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, &IDJAGRefusal{Status: 400, Code: "unauthorized_client",
			Description: "The client is not bound to an Agent, which ID-JAG tokens are issued for.",
			Reason:      "the client has no oauth_client binding to an Agent App"}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !app.IsActive {
		return nil, &IDJAGRefusal{Status: 400, Code: "unauthorized_client",
			Description: "The client's Agent is inactive.",
			Reason:      fmt.Sprintf("agent App %d is inactive", app.ID)}, nil
	}
	if !app.AgentUsable() {
		return nil, &IDJAGRefusal{Status: 403, Code: IDJAGErrAgentSuspended,
			Description: "The client's Agent is suspended or revoked.",
			Reason:      fmt.Sprintf("agent App %d is %s", app.ID, app.AgentStatus)}, nil
	}
	return app, nil, nil
}

// IDJAGTokenRequest is a validated ID-JAG presented by an authenticated
// client bound to Agent.
type IDJAGTokenRequest struct {
	Client *models.OAuthClient
	Agent  *models.App
	// Assertion is the validated ID-JAG.
	Assertion *ta.IDJAGResult
	// Scope is the token request's scope parameter ("" for the ID-JAG's).
	Scope string
}

// IssueIDJAGToken issues an access token for a validated ID-JAG
// (rule R5): for the Agent App the client is bound to, with the ID-JAG's
// subject resolved to its Studio user (rule R12: a link, or a new user when
// the issuer provisions just in time) and its subject and actors stored on
// the token (rule R2). No refresh token is issued: the client presents a
// new ID-JAG. The token lives tokens' access lifetime, never past the
// ID-JAG's exp.
//
// Refusals: invalid_grant when the ID-JAG names another client or its
// subject has no active Studio user; invalid_scope when the scope parameter
// asks for more than the ID-JAG grants, or the ID-JAG for a scope Studio
// does not issue.
func (s *Service) IssueIDJAGToken(ctx context.Context, tokens *OAuthTokenService, req IDJAGTokenRequest) (*IssuedTokens, *IDJAGRefusal, error) {
	a := req.Assertion
	if a.ClientID != req.Client.ClientID {
		return nil, &IDJAGRefusal{Status: 400, Code: "invalid_grant",
			Description: "The assertion was issued to another client.",
			Reason:      "the ID-JAG's client_id is not the authenticated client"}, nil
	}
	if a.Identity == nil || !a.Identity.Subject.Verified() {
		return nil, &IDJAGRefusal{Status: 400, Code: "invalid_grant",
			Description: "The assertion names no subject.",
			Reason:      "the ID-JAG has no verified subject"}, nil
	}

	scope, refusal := idjagScope(a.Scope, req.Scope)
	if refusal != nil {
		return nil, refusal, nil
	}

	var issuer models.TokenIssuer
	if err := s.DB.First(&issuer, a.IssuerID).Error; err != nil {
		return nil, nil, fmt.Errorf("token issuer %d of a validated ID-JAG: %w", a.IssuerID, err)
	}
	resolved, err := s.ResolveTokenUser(ctx, TokenUserRequest{
		IssuerID: issuer.ID,
		Subject:  a.Identity.Subject.ID,
		Email:    claimText(a.Claims, firstNonEmpty(issuer.EmailClaim, models.DefaultTokenEmailClaim)),
		Name:     claimText(a.Claims, firstNonEmpty(issuer.NameClaim, models.DefaultTokenNameClaim)),
		Groups:   claimTexts(a.Claims, issuer.GroupsClaim),
	})
	if err != nil {
		return nil, nil, err
	}
	if resolved.Status != TokenUserResolved {
		return nil, &IDJAGRefusal{Status: 400, Code: "invalid_grant",
			Description: "The assertion's subject has no active Studio user.",
			Reason:      resolved.Reason}, nil
	}

	identity, err := json.Marshal(models.AccessTokenIdentity{
		Subject:     a.Identity.Subject,
		Actor:       a.Identity.Actor,
		PriorActors: a.Identity.PriorActors,
	})
	if err != nil {
		return nil, nil, err
	}

	lifetime := tokens.accessTTL
	if until := time.Until(a.ExpiresAt); until < lifetime {
		lifetime = until
	}
	if lifetime <= 0 {
		return nil, &IDJAGRefusal{Status: 400, Code: "invalid_grant",
			Description: "The assertion has expired.",
			Reason:      "the ID-JAG expired before a token could be issued"}, nil
	}
	appID := req.Agent.ID
	_, value, err := NewAccessTokenService(s.DB).CreateAccessToken(CreateAccessTokenArgs{
		ClientID:  req.Client.ClientID,
		UserID:    resolved.User.ID,
		Scope:     scope,
		ExpiresIn: lifetime,
		AppID:     &appID,
		Grant:     models.AccessTokenGrantIDJAG,
		Identity:  string(identity),
	})
	if err != nil {
		return nil, nil, err
	}
	return &IssuedTokens{AccessToken: value, ExpiresIn: lifetime, Scope: scope}, nil, nil
}

// idjagScope is the scope of an ID-JAG token: the ID-JAG's scope (mcp
// when it names none), narrowed to the request's scope parameter when one
// is given. An ID-JAG token is never a sign-in client's, so it is refused
// llm (CheckLLMScope) before anything is written.
func idjagScope(granted, requested string) (string, *IDJAGRefusal) {
	scope, refusal := idjagNarrowScope(granted, requested)
	if refusal != nil {
		return "", refusal
	}
	if err := CheckLLMScope(scope, models.SignInBinding{}); err != nil {
		return "", &IDJAGRefusal{Status: 400, Code: "invalid_scope",
			Description: "Scope llm is issued only to the sign-in clients of coding agents.",
			Reason:      "the llm scope was asked of the jwt-bearer grant"}
	}
	return scope, nil
}

// idjagNarrowScope is idjagScope without the llm rule.
func idjagNarrowScope(granted, requested string) (string, *IDJAGRefusal) {
	if strings.TrimSpace(granted) == "" {
		granted = oauthscope.Default
	}
	if bad := oauthscope.Unsupported(granted); len(bad) > 0 {
		return "", &IDJAGRefusal{Status: 400, Code: "invalid_scope",
			Description: "The assertion grants unsupported scope(s): " + strings.Join(bad, " "),
			Reason:      "the ID-JAG's scope is not one Studio issues"}
	}
	if strings.TrimSpace(requested) == "" {
		return strings.Join(strings.Fields(granted), " "), nil
	}
	allowed := strings.Fields(granted)
	for _, s := range strings.Fields(requested) {
		if !slices.Contains(allowed, s) {
			return "", &IDJAGRefusal{Status: 400, Code: "invalid_scope",
				Description: "The requested scope exceeds the assertion's.",
				Reason:      fmt.Sprintf("scope %q is not granted by the ID-JAG", s)}
		}
	}
	return strings.Join(strings.Fields(requested), " "), nil
}

// claimAt returns the value at a dot path of claims, or nil.
func claimAt(claims map[string]any, path string) any {
	if path == "" {
		return nil
	}
	if v, ok := claims[path]; ok {
		return v
	}
	var cur any = claims
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[part]; !ok {
			return nil
		}
	}
	return cur
}

// claimText is the string at a dot path of claims, or "".
func claimText(claims map[string]any, path string) string {
	s, _ := claimAt(claims, path).(string)
	return s
}

// claimTexts is the list of strings at a dot path of claims (a string is a
// list of one), or nil.
func claimTexts(claims map[string]any, path string) []string {
	switch v := claimAt(claims, path).(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
