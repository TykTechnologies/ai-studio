//go:build enterprise
// +build enterprise

package projectse2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	hubledger "github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// A coding agent's calls through a Microgateway are in the hub's context
// ledger, next to their chat records and with the tokens of those: the edge
// gets the ledger's key in its configuration, records, and sends the rows with
// its last pulse when it stops. With the ledger off none are.
func TestE2E_ContextLedgerReachesTheHub(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "ledger-e2e-key")
	s := startStudio(t, studioDB(t))
	require.NoError(t, models.EnsureStarterTaxonomy(s.db))
	settings := &models.LedgerSettings{ID: 1, RetentionDays: 7}
	require.NoError(t, s.db.Create(settings).Error)

	const toolUse = `{"type":"tool_use","id":"toolu_1","name":"Read","input":{"path":"a"}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		usage, content := `{"input_tokens":20,"output_tokens":5}`, toolUse
		if strings.Contains(string(body), "and now?") {
			usage, content = `{"input_tokens":12,"cache_read_input_tokens":20,"output_tokens":7}`, `{"type":"text","text":"done"}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"`+model+`",`+
			`"content":[`+content+`],"stop_reason":"end_turn","usage":`+usage+`}`)
	}))
	t.Cleanup(up.Close)
	llm := &models.LLM{Name: "Ledger", Vendor: models.ANTHROPIC, Active: true, APIEndpoint: up.URL, APIKey: "upstream-key", DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	const key = "ledger-e2e-app-key"
	cred := &models.Credential{KeyID: "ledger-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	// The model that is asked about what the rules can't place.
	var asked atomic.Int32
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		body, _ := io.ReadAll(r.Body)
		assert.Contains(t, string(body), "result of a call before the summary")
		_, _ = io.WriteString(w, `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"category","choice":"tool_result.search","confidence":0.75}],"usage":{"input_tokens":300,"output_tokens":1}}`)
	}))
	t.Cleanup(vendor.Close)
	classifierLLM := &models.LLM{Name: "Classifier", Vendor: models.OPENAI, Active: true, APIEndpoint: vendor.URL, APIKey: "classifier-key", DefaultModel: "gpt-6-luna", AllowInternalHost: true}
	require.NoError(t, s.db.Create(classifierLLM).Error)
	app := &models.App{Name: "ledger", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)

	e := startHubEdge(t, "edge-ledger", s.addr)
	pulses := &heldPulses{edge: e.client}
	pm := e.sc.PluginManager
	pm.SetEdgeClient(pulses)
	require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))
	// As cmd/microgateway does it.
	var recorded atomic.Int32
	classifier := classify.New(pm, services.LedgerAsker(e.srv.GatewayServices().(*services.GatewayServiceAdapter)))
	ledger := capture.New(func(en *capture.Entry) bool { defer recorded.Add(1); return classifier.Take(en) }, capture.Options{})
	require.True(t, pm.EnableContextLedger(ledger.On))
	services.StartContextLedger(ledger, classifier)
	t.Cleanup(func() { services.StartContextLedger(nil, nil) })

	const (
		off   = `{"role":"user","content":"before it is on"}`
		first = `{"role":"user","content":[{"type":"text","text":"hi"},{"type":"tool_result","tool_use_id":"toolu_0","content":"result of a call before the summary"}]}`
		then  = first + `,{"role":"assistant","content":[` + toolUse + `]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"and now?"}]}`
	)
	post := func(messages string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, e.baseURL+"/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/messages",
			strings.NewReader(`{"model":"`+model+`","max_tokens":100,"system":"You are an agent.","messages":[`+messages+`]}`))
		require.NoError(t, err)
		for k, v := range map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key,
			"User-Agent": "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id": "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"} {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(b))
	}
	s.push(t, e.id)
	require.False(t, ledger.On())
	post(off)
	require.Eventually(t, func() bool { return pulses.count() == 1 }, 10*time.Second, 20*time.Millisecond)
	require.NoError(t, s.db.Model(settings).Updates(map[string]any{"enabled": true, "classifier_llm_id": classifierLLM.ID, "classifier_sample": 1}).Error)
	s.push(t, e.id)
	require.True(t, ledger.On())
	post(first)
	require.Eventually(t, func() bool { return recorded.Load() == 1 }, 10*time.Second, 20*time.Millisecond)
	post(then)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, e.srv.Shutdown(ctx))

	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(t.Context(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	pulses.release(t) // sent again: nothing is stored twice

	hubRecords(t, s, app.ID, 3) // the model's own usage is not the App's
	var calls []models.LedgerCall
	require.NoError(t, s.db.Order("called_at").Find(&calls).Error)
	require.Len(t, calls, 2)
	assert.Equal(t, contextledger.DeltaFirst, calls[0].Delta)
	assert.Equal(t, contextledger.DeltaAppend, calls[1].Delta)
	assert.Equal(t, calls[0].CallID, calls[1].ParentCallID)
	for _, c := range calls {
		var rec models.LLMChatRecord
		require.NoError(t, s.db.First(&rec, "request_id = ? AND llm_id = ?", c.RequestID, c.LLMID).Error)
		assert.Equal(t, rec.SessionID, c.SessionID)
		assert.Equal(t, app.ID, c.AppID)
		assert.Equal(t, e.id, c.EdgeID)
		assert.EqualValues(t, rec.PromptTokens, c.UncachedTokens)
		assert.EqualValues(t, rec.CacheReadPromptTokens, c.CacheReadTokens)
		assert.EqualValues(t, rec.ResponseTokens, c.OutputTokens)
	}
	var blocks []models.LedgerBlock
	require.NoError(t, s.db.Order("called_at, part, ordinal").Find(&blocks).Error)
	var input, output int
	for _, b := range blocks {
		if b.Part == contextledger.PartOutput {
			output += b.Tokens
		} else {
			input += b.Tokens
		}
	}
	assert.Equal(t, 32, input, "the last call's input: its new blocks and those it kept")
	assert.Equal(t, 12, output)
	require.Len(t, blocks, 7, "system, hi, unknown result, tool call; tool call, its result, done")
	for _, b := range blocks[3:6] {
		assert.Len(t, b.ToolRef, contextledger.ToolRefSize, "%s %s", b.Kind, b.Name)
		assert.Equal(t, blocks[3].ToolRef, b.ToolRef)
	}
	assert.Equal(t, []any{contextledger.CategorySearch, contextledger.SourceModel}, []any{blocks[2].CategoryID, blocks[2].Source})
	require.NotNil(t, blocks[2].ClassifierLLMID)
	assert.Equal(t, classifierLLM.ID, *blocks[2].ClassifierLLMID)
	assert.EqualValues(t, 1, asked.Load())
	var own models.LLMChatRecord
	require.NoError(t, s.db.First(&own, "llm_id = ?", classifierLLM.ID).Error)
	assert.Equal(t, []any{models.ContextClassifierInteraction, 300, uint(0), uint(0), ""}, []any{own.InteractionType, own.PromptTokens, own.AppID, own.UserID, own.SessionID})
}

type leading struct{}

func (leading) IsLeader() bool          { return true }
func (leading) OnLeading(func()) func() { return func() {} }

// What a decision model told one Microgateway about a tool definition that many
// sessions share, the next one gets with its configuration, and does not ask.
func TestE2E_ContextLedgerAnswersAreShared(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "ledger-e2e-key")
	s := startStudio(t, studioDB(t))
	require.NoError(t, models.EnsureStarterTaxonomy(s.db))
	var starter models.Taxonomy
	require.NoError(t, s.db.Where("slug = ?", contextledger.StarterTaxonomy).First(&starter).Error)
	const own = contextledger.CategoryID(1000)
	below := contextledger.CategoryToolDefs
	require.NoError(t, s.db.Create(&models.LedgerCategory{ID: own, Key: "tool_defs.files"}).Error)
	require.NoError(t, s.db.Create(&models.TaxonomyCategory{TaxonomyVersionID: *starter.CurrentVersionID, CategoryID: own, ParentID: &below, Name: "File tools", Position: 1000}).Error)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"`+model+`",`+
			`"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"output_tokens":5}}`)
	}))
	t.Cleanup(up.Close)
	var asked atomic.Int32
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		_, _ = io.WriteString(w, `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"category","choice":"tool_defs.files","confidence":0.75}],"usage":{"input_tokens":300,"output_tokens":1}}`)
	}))
	t.Cleanup(vendor.Close)
	llm := &models.LLM{Name: "Ledger", Vendor: models.ANTHROPIC, Active: true, APIEndpoint: up.URL, APIKey: "upstream-key", DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	classifierLLM := &models.LLM{Name: "Classifier", Vendor: models.OPENAI, Active: true, APIEndpoint: vendor.URL, APIKey: "classifier-key", DefaultModel: "gpt-6-luna", AllowInternalHost: true}
	require.NoError(t, s.db.Create(classifierLLM).Error)
	require.NoError(t, s.db.Create(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 7, ClassifierLLMID: &classifierLLM.ID, ClassifierSample: 1}).Error)
	const key = "ledger-e2e-app-key"
	cred := &models.Credential{KeyID: "ledger-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	require.NoError(t, s.db.Create(&models.App{Name: "ledger", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}).Error)
	require.NoError(t, analytics.Migrate(s.db))
	t.Cleanup(analytics.ResetHandler)

	// through sends the first call of these sessions through a new edge, and
	// returns the stored rows of the tool's definition.
	through := func(id string, sessions int) (rows []models.LedgerBlock) {
		t.Helper()
		e := startHubEdge(t, id, s.addr)
		pulses := &heldPulses{edge: e.client}
		pm := e.sc.PluginManager
		pm.SetEdgeClient(pulses)
		require.NoError(t, pm.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
			Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
			Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
		}}))
		classifier := classify.New(pm, services.LedgerAsker(e.srv.GatewayServices().(*services.GatewayServiceAdapter)))
		ledger := capture.New(classifier.Take, capture.Options{})
		require.True(t, pm.EnableContextLedger(ledger.On))
		services.StartContextLedger(ledger, classifier)
		defer services.StartContextLedger(nil, nil)
		s.push(t, e.id)
		require.True(t, ledger.On())
		for i := range sessions {
			req, err := http.NewRequest(http.MethodPost, e.baseURL+"/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/messages",
				strings.NewReader(`{"model":"`+model+`","max_tokens":100,"tools":[{"name":"Read","description":"Reads a file.","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hi"}]}`))
			require.NoError(t, err)
			for k, v := range map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key,
				"User-Agent": "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id": fmt.Sprintf("c8f8137c-8377-4e3d-81ad-%012d", i)} {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require.NoError(t, e.srv.Shutdown(ctx))
		analytics.ResetHandler() // the edge's
		analytics.InitDefault(t.Context(), s.db)
		pulses.release(t)
		require.NoError(t, s.db.Raw(`SELECT b.* FROM ledger_blocks b JOIN ledger_calls c ON c.call_id = b.call_id
			WHERE c.edge_id = ? AND b.kind = ?`, id, contextledger.KindToolDef).Scan(&rows).Error)
		require.Len(t, rows, sessions)
		return rows
	}

	bySource := map[contextledger.Source]int{}
	for _, b := range through("edge-1", 5) {
		assert.Equal(t, own, b.CategoryID)
		bySource[b.Source]++
	}
	assert.Equal(t, map[contextledger.Source]int{contextledger.SourceModel: 1, contextledger.SourceCache: 4}, bySource)
	require.EqualValues(t, 1, asked.Load())

	stop := hubledger.StartDictionary(s.db, leading{})
	defer stop()
	require.Eventually(t, func() bool {
		var n int64
		return s.db.Model(&models.LedgerFingerprintCategory{}).Count(&n).Error == nil && n == 1
	}, 10*time.Second, 20*time.Millisecond)

	b := through("edge-2", 1)[0]
	assert.Equal(t, []any{own, contextledger.SourceCache}, []any{b.CategoryID, b.Source})
	assert.EqualValues(t, 1, asked.Load(), "no other call")
}
