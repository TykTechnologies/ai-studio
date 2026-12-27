package projectse2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// agentOnLLM creates an agent App of agentType on a new priced LLM at
// upstream, and returns both and the App's key.
func agentOnLLM(t *testing.T, s *studio, name string, vendor models.Vendor, upstream, modelName, agentType string) (*models.LLM, *models.App, string) {
	t.Helper()
	owner := &models.User{Email: name + "@example.test", Name: "Ada", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)
	llm := &models.LLM{Name: name, Vendor: vendor, Active: true, APIEndpoint: upstream, APIKey: "upstream-key",
		DefaultModel: modelName, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	require.NoError(t, s.db.Where(models.ModelPrice{ModelName: modelName, Vendor: string(vendor)}).
		Assign(models.ModelPrice{CPT: 0.01, CPIT: 0.01, Currency: "USD"}).FirstOrCreate(&models.ModelPrice{}).Error)
	app, err := s.svc.CreateApp("Agent "+name, "", owner.ID, nil, []uint{llm.ID}, nil, nil, nil, nil,
		coresvc.WithAgent(coresvc.AgentSpec{AgentType: &agentType}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(s.svc, app.ID))
	app, err = s.svc.GetAppByID(app.ID)
	require.NoError(t, err)
	return llm, app, app.Credential.Secret
}

// Usage of a batch or a background response that settles on a Microgateway
// reaches the hub with the creating request's verified user and agent type,
// so the hub's user and agent type budgets count it.
func TestE2E_AsyncUsageReachesTheHubWithTheCreatingIdentity(t *testing.T) {
	const claude = "claude-luna"
	// Recent, so the results have not expired.
	created, day := strconv.FormatInt(time.Now().Unix(), 10), time.Now().UTC().Format(time.RFC3339)
	var ended atomic.Bool // what the vendor says of both
	status := func(done, open string) string {
		if ended.Load() {
			return done
		}
		return open
	}
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		batch := func(status string) string {
			return `{"id":"msgbatch_E2E","type":"message_batch","processing_status":"` + status + `","created_at":"` + day + `",` +
				`"ended_at":"` + day + `","results_url":"https://api.anthropic.com/v1/messages/batches/msgbatch_E2E/results"}`
		}
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/batches") && r.Method == http.MethodPost:
			_, _ = io.WriteString(w, batch("in_progress"))
		case strings.HasSuffix(p, "/msgbatch_E2E"):
			_, _ = io.WriteString(w, batch(status("ended", "in_progress")))
		case strings.HasSuffix(p, "/msgbatch_E2E/results"):
			_, _ = io.WriteString(w, `{"custom_id":"a","result":{"type":"succeeded","message":{"id":"m1","type":"message","role":"assistant",`+
				`"model":"`+claude+`","content":[],"usage":{"input_tokens":10,"output_tokens":5,"service_tier":"batch"}}}}`+"\n")
		case strings.HasSuffix(p, "/responses") && r.Method == http.MethodPost:
			_, _ = io.WriteString(w, `{"id":"resp_E2E","object":"response","created_at":`+created+`,"model":"`+model+`","status":"queued","background":true,"output":[]}`)
		case strings.HasSuffix(p, "/responses/resp_E2E"):
			_, _ = io.WriteString(w, `{"id":"resp_E2E","object":"response","created_at":`+created+`,"model":"`+model+`","status":"`+status("completed", "in_progress")+`","background":true,`+
				`"output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(vendor.Close)

	s := startStudio(t, studioDB(t))
	require.NoError(t, analytics.Migrate(s.db))
	anthropic, batchApp, batchKey := agentOnLLM(t, s, "async-claude", models.ANTHROPIC, vendor.URL, claude, "support")
	openai, respApp, respKey := agentOnLLM(t, s, "async-openai", models.OPENAI, vendor.URL+"/v1", model, "support")

	e := startHubEdge(t, "edge-async", s.addr)
	s.push(t, e.id)
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))
	call := func(key, method, path, body string) string {
		t.Helper()
		req, err := http.NewRequest(method, e.baseURL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("anthropic-version", "2023-06-01")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s %s: %s", method, path, b)
		return string(b)
	}
	id := func(body string) string {
		_, rest, ok := strings.Cut(body, `"id":"`)
		require.True(t, ok, body)
		v, _, _ := strings.Cut(rest, `"`)
		return v
	}

	batches := "/llm/rest/" + models.LLMRouteSlug(anthropic.Name) + "/v1/messages/batches"
	batchID := id(call(batchKey, http.MethodPost, batches,
		`{"requests":[{"custom_id":"a","params":{"model":"`+claude+`","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}}]}`))
	responses := "/llm/rest/" + models.LLMRouteSlug(openai.Name) + "/v1/responses"
	call(respKey, http.MethodPost, responses, `{"model":"`+model+`","input":"hi","background":true}`)

	// The Apps' keys name an agent and no user. As if a verified user's token
	// had made the requests:
	const user = uint(501)
	var rows []models.NativeResource
	require.NoError(t, e.writer.Find(&rows).Error)
	require.Len(t, rows, 2)
	for i := range rows {
		require.NotNil(t, rows[i].Identity)
		require.Equal(t, "support", rows[i].Identity.AgentTypeID)
		uid := user
		rows[i].OnBehalfOf, rows[i].Identity.OnBehalfOfIssuer = "alice", "https://idp.example"
		rows[i].Identity.SubjectVerification, rows[i].Identity.IdentityUserID = string(authidentity.VerificationVerified), &uid
		rows[i].Identity.DelegationMode = string(authidentity.DelegationOnBehalfOf)
		require.NoError(t, e.writer.Model(&rows[i]).Select("OnBehalfOf", "Identity").Updates(&rows[i]).Error)
	}
	ended.Store(true)

	// The batch settles when its results are read, the response when the
	// edge polls it.
	call(batchKey, http.MethodGet, batches+"/"+batchID+"/results", "")
	require.Eventually(t, func() bool {
		pulses.mu.Lock()
		defer pulses.mu.Unlock()
		priced := 0
		for _, p := range pulses.held {
			for _, ev := range p.AnalyticsEvents {
				if ev.Cost > 0 {
					priced++
				}
			}
		}
		return priced == 2
	}, 15*time.Second, 50*time.Millisecond, "the settled usage is sent")
	require.NoError(t, e.srv.Shutdown(context.Background()))

	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	for _, app := range []*models.App{batchApp, respApp} {
		var recs []models.LLMChatRecord
		require.Eventually(t, func() bool {
			recs = nil
			return s.db.Where("app_id = ? AND cost > 0", app.ID).Find(&recs).Error == nil && len(recs) == 1
		}, 15*time.Second, 50*time.Millisecond, app.Name)
		gotUser, gotType := recs[0].BudgetIdentity()
		assert.Equal(t, user, gotUser, app.Name)
		assert.Equal(t, "support", gotType, app.Name)
		assert.Equal(t, "alice", recs[0].OnBehalfOf, app.Name)
		assert.Equal(t, "https://idp.example", recs[0].OnBehalfOfIssuer, app.Name)
		require.NotNil(t, recs[0].AgentID, app.Name)
		assert.Equal(t, app.ID, *recs[0].AgentID, app.Name)
	}
}
