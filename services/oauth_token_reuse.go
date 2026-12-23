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
// presented again, for which its token family was revoked.
type TokenReuse struct {
	What string // ReusedRefreshToken or ReusedAuthCode
	// PresentedBy is the client that presented it, IP and UserAgent where
	// the request came from.
	PresentedBy string
	IP          string
	UserAgent   string
	// Path and Route are the token endpoint it was presented at, without a
	// query: a client may have put the credential there.
	Path  string
	Route string
	// Token is a token of the revoked family: whose sign-in it was.
	Token *models.RefreshToken
}

// AuditTokenReuse records r in the audit trail (a no-op in Community
// Edition), under the user whose sign-in was revoked. It holds neither the
// credential nor its hash.
func (s *Service) AuditTokenReuse(ctx context.Context, r TokenReuse) {
	a := s.Audit()
	if a == nil {
		return
	}
	// The record outlives the request, which the client may have left.
	ctx = context.WithoutCancel(ctx)
	userAgent := strings.ToValidUTF8(r.UserAgent, "")
	if len(userAgent) > 512 { // the column's size
		userAgent = strings.ToValidUTF8(userAgent[:512], "")
	}
	rec := &models.AuditRecord{
		RequestID:    fmt.Sprintf("oauth-reuse-%d-%d", r.Token.ID, time.Now().UnixNano()),
		Timestamp:    time.Now().UTC(),
		IP:           r.IP,
		UserID:       r.Token.UserID,
		UserAgent:    userAgent,
		Action:       "OAuth Token Reuse",
		Method:       http.MethodPost,
		URL:          r.Path,
		Route:        r.Route,
		Status:       http.StatusBadRequest,
		ResourceType: "oauth_client",
		ResourceID:   r.Token.ClientID,
		Error:        "a used " + r.What + " was presented again; the sign-in was revoked",
	}
	if u, err := s.GetUserByID(r.Token.UserID); err == nil {
		rec.UserEmail, rec.UserName = u.Email, u.Name
	}
	if b, err := json.Marshal(map[string]any{
		"reused": r.What, "user_id": r.Token.UserID, "client_id": r.Token.ClientID, "agent_type": r.Token.AgentType,
		"presented_by": r.PresentedBy, "address": r.IP, "signed_in_app_id": r.Token.AppID,
	}); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := a.Record(ctx, rec); err != nil {
		logger.Warnf("Audit record of a reused %s of user %d lost: %v", r.What, r.Token.UserID, err)
	}
}
