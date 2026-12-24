//go:build enterprise

package integration

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// The on-behalf-of hint through the assembled gateway (TAS-120, znqr.24),
// on the LLM route and through the /ai/ loopback: an agent that may assert
// it, one whose pattern it is outside of, an ordinary App, and a verified
// token subject; ignored and rejected.
func TestOnBehalfOfHint_EndToEnd(t *testing.T) {
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`
	created := timestamppb.New(time.Now().Add(-time.Hour))
	for _, mode := range []string{"ignore", "reject"} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			var denied []identityaudit.Denial
			takeDenied := func() []identityaudit.Denial {
				mu.Lock()
				defer mu.Unlock()
				out := denied
				denied = nil
				return out
			}
			idp := newTestIDP(t)
			edge := setupTokenAuthEdgeWith(t, idp, func(cfg *config.Config, c *services.ServiceContainer) {
				cfg.Gateway.OnBehalfOfHint = mode
				c.IdentityDenied = func(d identityaudit.Denial) {
					mu.Lock()
					defer mu.Unlock()
					denied = append(denied, d)
				}
			}, func(s *pb.ConfigurationSnapshot) {
				s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "agent", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
				s.AgentApps = []*pb.AgentAppConfig{{AppId: 9, Status: models.AgentStatusActive, MayAssertSubject: true, AssertSubjectPattern: "*@acme.com"}}
			})
			require.NoError(t, edge.db.Create(&mgwdb.APIToken{Token: agentAppKey, Name: "agent-key", AppID: 9, IsActive: true}).Error)
			require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4,
				IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""), Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}}}}))
			send := func(path, credential, hint string) (int, string) {
				t.Helper()
				req, err := http.NewRequest(http.MethodPost, edge.baseURL+path, strings.NewReader(chat))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+credential)
				req.Header.Set("X-Tyk-User-Id", hint)
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				b, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				return resp.StatusCode, string(b)
			}

			for i, path := range []string{"/llm/rest/tok-keys/v1/chat/completions", "/ai/tok-keys/v1/chat/completions"} {
				n := string(rune('a' + i))
				status, body := send(path, agentAppKey, n+"bob@ACME.com")
				require.Equal(t, http.StatusOK, status, "%s permitted: %s", path, body)
				ev := waitForIdentityEvent(t, edge.db, n+"bob@ACME.com")
				assert.Equal(t, "asserted", ev.SubjectVerification)
				assert.Equal(t, "key", ev.Assurance, "an asserted subject does not raise the assurance")
				assert.Nil(t, ev.IdentityUserID)
				assert.Empty(t, takeDenied())

				for name, tc := range map[string]struct{ credential, hint, subject string }{
					"outside the pattern": {agentAppKey, n + "bob@evil.example", n + "bob@evil.example"},
					"an ordinary App":     {tokenAuthAppKey, n + "eve@acme.com", n + "eve@acme.com"},
					"a verified subject":  {idp.token(t, map[string]any{"sub": n + "alice@example.test"}), n + "mallory@acme.com", n + "alice@example.test"},
				} {
					before := edge.backend.GetRequestCount()
					status, body := send(path, tc.credential, tc.hint)
					got := takeDenied()
					require.Len(t, got, 1, "%s %s: one report, the inner hop's included", path, name)
					assert.Equal(t, mode == "ignore", got[0].Ignored)
					assert.Equal(t, tc.subject, got[0].SubjectID)
					assert.Equal(t, "llm", got[0].ResourceType)
					if mode == "reject" {
						assert.Equal(t, http.StatusForbidden, status, name)
						assert.Contains(t, body, "on_behalf_of_not_permitted")
						assert.Equal(t, before, edge.backend.GetRequestCount(), "not sent upstream")
						continue
					}
					require.Equal(t, http.StatusOK, status, "%s %s: %s", path, name, body)
					ev := waitForIdentityEvent(t, edge.db, tc.subject)
					want := "declared"
					if tc.subject != tc.hint {
						want = "verified"
					}
					assert.Equal(t, want, ev.SubjectVerification, name)
				}
			}
		})
	}
}
