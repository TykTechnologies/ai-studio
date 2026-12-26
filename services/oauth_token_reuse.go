package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// What a TokenReuse is about.
const (
	ReusedRefreshToken = "refresh token"
	ReusedAuthCode     = "authorization code"
)

// TokenReuse is a used refresh token or authorization code that was
// presented again. Its token family was revoked, or, with Refused, stays.
type TokenReuse struct {
	What string // ReusedRefreshToken or ReusedAuthCode
	// Refused says that the token was only refused (ErrRefreshTokenRefused).
	Refused bool
	// Token is a token of the family: whose sign-in it is.
	Token *models.RefreshToken
	// PresentedBy is the client that presented it.
	PresentedBy string
	TokenRequest
}

// TokenRequest is where a request to the token endpoint came from. Path and
// Route are the endpoint's, without a query: a client may have put the
// credential there.
type TokenRequest struct {
	IP        string
	UserAgent string
	Path      string
	Route     string
}

// AuditTokenReuse records r in the audit trail (a no-op in Community
// Edition), under the user whose sign-in it is. It holds neither the
// credential nor its hash.
func (s *Service) AuditTokenReuse(ctx context.Context, r TokenReuse) {
	rec := &models.AuditRecord{
		RequestID: fmt.Sprintf("oauth-reuse-%d-%d", r.Token.ID, time.Now().UnixNano()),
		Action:    "OAuth Token Reuse",
		Status:    http.StatusBadRequest,
		Error:     "a used " + r.What + " was presented again; the sign-in was revoked",
	}
	if r.Refused {
		rec.Action = "OAuth Token Refused"
		rec.Error = "a used " + r.What + " was refused; the sign-in stays. This is normal when several sessions share a sign-in. If the user signs in again with this client within an hour, this sign-in is revoked"
	}
	s.auditSignIn(ctx, rec, r.Token, r.TokenRequest, map[string]any{"reused": r.What, "presented_by": r.PresentedBy})
}

// AuditEndedSignIn records in the audit trail that the sign-in made with
// request at revoked e.
func (s *Service) AuditEndedSignIn(ctx context.Context, e EndedSignIn, at TokenRequest) {
	details := map[string]any{}
	if t := e.Token.ReuseRefusedAt; t != nil {
		details["refused_at"] = t.UTC().Format(time.RFC3339)
	}
	s.auditSignIn(ctx, &models.AuditRecord{
		RequestID: fmt.Sprintf("oauth-sign-in-revoked-%d-%d", e.Token.ID, time.Now().UnixNano()),
		Action:    "OAuth Sign-In Revoked",
		Status:    http.StatusOK,
		Error:     "a used refresh token of this sign-in was refused, and the user signed in again with this client within an hour",
	}, &e.Token, at, details)
}

// auditSignIn completes and stores rec, which is about the sign-in of token.
func (s *Service) auditSignIn(ctx context.Context, rec *models.AuditRecord, token *models.RefreshToken, at TokenRequest, details map[string]any) {
	a := s.Audit()
	if a == nil {
		return
	}
	// The record outlives the request, which the client may have left.
	ctx = context.WithoutCancel(ctx)
	userAgent := strings.ToValidUTF8(at.UserAgent, "")
	if len(userAgent) > 512 { // the column's size
		userAgent = strings.ToValidUTF8(userAgent[:512], "")
	}
	rec.Timestamp = time.Now().UTC()
	rec.IP, rec.UserAgent, rec.URL, rec.Route = at.IP, userAgent, at.Path, at.Route
	rec.Method = http.MethodPost
	rec.UserID = token.UserID
	rec.ResourceType, rec.ResourceID = "oauth_client", token.ClientID
	if u, err := s.GetUserByID(token.UserID); err == nil {
		rec.UserEmail, rec.UserName = u.Email, u.Name
	}
	// sign_in is the token family: the same in every record of a sign-in.
	details["sign_in"] = token.FamilyID
	details["user_id"], details["client_id"], details["agent_type"] = token.UserID, token.ClientID, token.AgentType
	details["address"], details["signed_in_app_id"] = at.IP, token.AppID
	if b, err := json.Marshal(details); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Audit record %q of user %d lost: %v", rec.Action, token.UserID, err)
	}
}
