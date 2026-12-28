package ratelimite2e

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A rule on the agent type reaches a connected Microgateway by push and
// limits verified agent types only: an agent App has its type from the
// registry, and a client that only looks like the same agent, by its headers
// or by declaring the type, is recorded as that agent and never limited
// (identity contract: declared and detected types are never policy inputs).
func TestHub_AgentTypeRuleLimitsVerifiedAgentsOnly(t *testing.T) {
	for name, rule := range map[string]models.LLMRateLimitRule{
		"dimension": {Dimensions: []string{ratelimit.DimAgentType}},
		"match":     {Match: map[string]string{ratelimit.DimAgentType: models.AgentTypeCodex}},
	} {
		t.Run(name, func(t *testing.T) {
			forEachStudioDB(t, func(t *testing.T, db *gorm.DB) {
				s := startStudio(t, db)
				up := newUpstream(t)
				plainKey := hubKey(1)
				llm, plainApp := hubLLM(t, s, up, "Limited", plainKey)
				owner := &models.User{Email: "agent-owner@example.test", Name: "Ada", EmailVerified: true}
				require.NoError(t, s.db.Create(owner).Error)
				agentApp := func(agentType string) string {
					t.Helper()
					app, err := s.svc.CreateApp("Agent "+agentType, "", owner.ID, nil, []uint{llm.ID}, nil, nil, nil, nil,
						coresvc.WithAgent(coresvc.AgentSpec{AgentType: &agentType}))
					require.NoError(t, err)
					require.NoError(t, agentkey.Approve(s.svc, app.ID))
					app, err = s.svc.GetAppByID(app.ID)
					require.NoError(t, err)
					return app.Credential.Secret
				}
				codexKey := agentApp(models.AgentTypeCodex)
				otherKey := agentApp("support")

				rule := rule
				rule.Name, rule.Enabled, rule.Action = "per-agent-type", true, "enforce"
				rule.LimitType, rule.LimitValue, rule.WindowSeconds = "requests", 1, 60
				s.setRules(t, llm.ID, rule)
				e := startHubEdge(t, "edge-agent-type", filepath.Join(t.TempDir(), "edge.db"), s.addr, hubEdgeOptions{})
				s.push(t, e.id)

				path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
				post := func(key string, headers ...string) (int, string) {
					t.Helper()
					req, err := http.NewRequest(http.MethodPost, e.baseURL+path, strings.NewReader(chat(path, "hi", false)))
					require.NoError(t, err)
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer "+key)
					for i := 0; i < len(headers); i += 2 {
						req.Header.Set(headers[i], headers[i+1])
					}
					resp, err := http.DefaultClient.Do(req)
					require.NoError(t, err)
					defer resp.Body.Close()
					return resp.StatusCode, resp.Header.Get("X-RateLimit-Limit")
				}
				detected := []string{"User-Agent", "codex_exec/0.179.0"}

				clearOfBucketEdge(60, 10*time.Second)
				code, limit := post(codexKey)
				require.Equal(t, http.StatusOK, code)
				assert.Equal(t, "1", limit, "the rule applies to the verified agent")
				code, _ = post(codexKey)
				require.Equal(t, http.StatusTooManyRequests, code, "the verified agent is over its limit")

				for i := 0; i < 3; i++ {
					code, limit = post(plainKey, detected...)
					require.Equal(t, http.StatusOK, code, "an agent known only from its headers is not limited")
					assert.Empty(t, limit)
					code, _ = post(plainKey, authidentity.HeaderAgentType, models.AgentTypeCodex)
					require.Equal(t, http.StatusOK, code, "nor is one that declares the type")
					code, _ = post(plainKey)
					require.Equal(t, http.StatusOK, code, "nor a request without an agent type")
				}
				code, _ = post(codexKey)
				require.Equal(t, http.StatusTooManyRequests, code, "they left the verified agent's count alone")

				// Another verified type has its own count under the dimension, and
				// is not covered by the match at all.
				code, limit = post(otherKey, detected...)
				require.Equal(t, http.StatusOK, code)
				if len(rule.Match) == 0 {
					assert.Equal(t, "1", limit)
				} else {
					assert.Empty(t, limit)
				}

				// The unlimited requests were recognised: they are recorded as codex.
				require.Eventually(t, func() bool {
					var n int64
					err := e.db.Model(&mgwdb.AnalyticsEvent{}).Where("app_id = ? AND agent_type_id = ? AND agent_type_source = ?",
						plainApp.ID, models.AgentTypeCodex, string(authidentity.AgentTypeDetected)).Count(&n).Error
					return err == nil && n > 0
				}, 10*time.Second, 50*time.Millisecond, "a detected codex request on the edge's records")
			})
		})
	}
}
