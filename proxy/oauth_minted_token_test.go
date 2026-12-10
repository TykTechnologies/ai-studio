package proxy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// A token the MCP OAuth token endpoint issues (C-H1) reaches its App's
// tools, and nothing else: LLM, datasource and /ai/ routes refuse it. It
// stops working when it expires or its family is revoked.
func TestMintedOAuthToken_ToolRoutesOnly(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	// The client exists, as the token endpoint requires.
	f.mintOAuthToken(t, "unused-client-seed", f.userA.ID, &f.appA.ID, oauthscope.MCP)

	tokens := services.NewOAuthTokenService(db, time.Hour, time.Hour)
	mint := func(t *testing.T) (*services.IssuedTokens, *models.RefreshToken) {
		t.Helper()
		row, code, err := services.NewAuthCodeService(db).CreateAuthCode(services.CreateAuthCodeArgs{
			ClientID: "acl-test-client", UserID: f.userA.ID, RedirectURI: "http://localhost/callback",
			Scope: oauthscope.MCP, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256", AppID: &f.appA.ID,
		})
		require.NoError(t, err)
		issued, err := tokens.RedeemAuthCode(code, row)
		require.NoError(t, err)
		rt, err := tokens.FindRefreshToken(issued.RefreshToken)
		require.NoError(t, err)
		return issued, rt
	}
	serve := func(req *http.Request) int {
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, req)
		return rr.Code
	}
	post := func(path, bearer string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{"model":"gpt-4","query":"q"}`)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		return req
	}

	issued, rt := mint(t)

	t.Run("its App's tool", func(t *testing.T) {
		code, body := mcpListTools(t, f.handler, f.toolA.Slug, issued.AccessToken)
		require.Equal(t, http.StatusOK, code, body)
		// The REST tool route takes no MCP OAuth token (vhgj.185).
		require.Equal(t, http.StatusUnauthorized, serve(restToolRequest(t, f.toolA.Slug, issued.AccessToken)))
	})

	t.Run("another App's tool", func(t *testing.T) {
		require.Equal(t, http.StatusUnauthorized, serve(mcpListRequest(t, f.toolB.Slug, issued.AccessToken)))
	})

	for _, path := range []string{
		"/llm/call/some-llm/v1/chat/completions",
		"/llm/rest/some-llm/v1/chat/completions",
		"/llm/stream/some-llm/v1/chat/completions",
		"/datasource/some-datasource",
		"/ai/some-route/v1/chat/completions",
	} {
		t.Run("refused on "+path, func(t *testing.T) {
			require.Equal(t, http.StatusUnauthorized, serve(post(path, issued.AccessToken)))
		})
	}

	t.Run("expired", func(t *testing.T) {
		expiring, _ := mint(t)
		require.NoError(t, db.Model(&models.AccessToken{}).Where("token = ?", models.HashOAuthSecret(expiring.AccessToken)).
			Update("expires_at", time.Now().Add(-time.Second)).Error)
		require.Equal(t, http.StatusUnauthorized, serve(mcpListRequest(t, f.toolA.Slug, expiring.AccessToken)))
	})

	t.Run("family revoked", func(t *testing.T) {
		_, err := tokens.RevokeFamily(rt.FamilyID)
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, serve(mcpListRequest(t, f.toolA.Slug, issued.AccessToken)))
	})
}
