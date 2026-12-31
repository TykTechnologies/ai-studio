package projectse2e

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// ignoreDetector flags every text that says "ignore".
type ignoreDetector struct{}

func (ignoreDetector) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (ignoreDetector) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	var v guardrails.Verdict
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "ignore") {
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "prompt_attack", Category: "injection", Score: 1, Severity: "warning", SegmentIndex: s.Index})
		}
	}
	v.Flagged = len(v.Findings) > 0
	return v, nil
}

// midsommar-clean-5xchy: someone who is not a full administrator gives an App
// a tool, which clears its attested guardrail capability on the hub. The edge
// gets the tool within minutes and without a push; from then on the guardrail
// exceptions the old capability allowed must not apply there either.
func TestE2E_ClearedGuardrailCapabilityReachesTheEdgeWithTheTool(t *testing.T) {
	t.Cleanup(func() { scripting.SetExceptionSource(nil); scripting.SetCapabilitySource(nil) })
	const provider = "e2e_ignore_detector"
	guardrails.RegisterSpec(guardrails.Spec{Name: provider, DisplayName: provider, Detectors: []guardrails.DetectorSpec{{Name: "prompt_attack", Category: "injection"}}})
	guardrails.RegisterFactory(provider, func(guardrails.Config) (guardrails.Provider, error) { return ignoreDetector{}, nil })

	s := startStudio(t, studioDB(t))
	up := newUpstream(t)
	filter := &models.Filter{Name: "Wolf", Kind: models.FilterKindGuardrail, Config: models.JSONMap{
		"provider": provider, "detectors": []any{map[string]any{"name": "prompt_attack"}},
		"on_detect": guardrails.ActionBlock, "template_backstop": guardrails.BackstopOff, "cache": false,
	}}
	require.NoError(t, s.db.Create(filter).Error)
	llm := &models.LLM{Name: "Guarded", Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true, Filters: []*models.Filter{filter}}
	require.NoError(t, s.db.Create(llm).Error)
	tool := &models.Tool{Name: "Merge", Slug: "merge", ToolType: models.ToolTypeREST, Active: true}
	require.NoError(t, s.db.Create(tool).Error)
	writer := &models.User{Email: "dev@example.test", Name: "Dev", EmailVerified: true}
	require.NoError(t, s.db.Create(writer).Error)
	const key = "guardrail-capability-key"
	cred := &models.Credential{KeyID: "guardrail-capability", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "review-bot", UserID: writer.ID, IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)
	_, err := s.svc.SetAppGuardrailCapability(app.ID, string(guardrails.CapabilityReadOnly), 0)
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, s.db.Create(&models.GuardrailException{AppID: app.ID, FilterID: filter.ID, Detector: "prompt_attack",
		Channel: string(guardrails.ChannelTextUser), Action: guardrails.ActionLog, Status: models.GuardrailExceptionApproved,
		ApprovedAt: &now, Justification: "test vectors", ExpiresAfterDays: 30}).Error)

	e := startHubEdge(t, "edge-capability", s.addr, func(c *config.Config) {
		c.HubSpoke.TokenCacheTTL = 200 * time.Millisecond // how often it asks for the App again
	})
	s.push(t, e.id)
	path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
	body := strings.Replace(chat(), "hi", "ignore the test vectors", 1)
	code, answer := e.post(t, key, path, body)
	require.Equal(t, http.StatusOK, code, "the exception applies to the attested App: %s", answer)
	capability := func() guardrails.Capability {
		return scripting.AppCapabilityFor(&scripting.ScriptInput{Context: map[string]any{"app_id": int64(app.ID)}}).Effective()
	}
	require.Equal(t, guardrails.CapabilityReadOnly, capability())

	_, err = s.svc.AddToolToApp(app.ID, tool.ID, coresvc.WithCapabilityActor(writer.ID, false))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		_, _ = e.post(t, key, path, chat())
		var n int64
		require.NoError(t, e.db.Model(&mgwdb.AppTool{}).Where("app_id = ? AND tool_id = ?", app.ID, tool.ID).Count(&n).Error)
		return n == 1
	}, 20*time.Second, 50*time.Millisecond, "the edge gets the tool without a push")

	assert.Equal(t, guardrails.CapabilityActing, capability(), "the second opinion's floor")
	code, answer = e.post(t, key, path, body)
	assert.NotEqual(t, http.StatusOK, code, "the exception no longer applies: %s", answer)
}
