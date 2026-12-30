package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A request that is cancelled (the browser left the page) stops the query it
// is running. Every analytics table here is a view that takes minutes to read,
// so a handler returns soon after the cancel only if its query was interrupted.
func TestAnalyticsHandlers_CancelQuery(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, analytics.Migrate(db))

	now, one := time.Now().UTC(), uint(1)
	user := &models.User{Email: "admin@example.com", Name: "admin", IsAdmin: true}
	require.NoError(t, db.Create(user).Error)
	app := &models.App{Name: "app", UserID: user.ID}
	require.NoError(t, db.Create(app).Error)
	require.Equal(t, uint(1), app.ID, "the paths below name it")
	require.NoError(t, db.Create(&models.LLM{Name: "llm"}).Error)
	for _, row := range []any{
		&models.LLMChatRecord{AppID: 1, LLMID: 1, UserID: user.ID, ChatID: "1", Vendor: "openai", Name: "m", TimeStamp: now},
		&models.LLMChatRecord{AppID: 1, LLMID: 1, Vendor: "openai", Name: "m", TimeStamp: now, RequestKind: models.DecisionRequest},
		&models.ToolCallRecord{ToolID: 1, Name: "op", TimeStamp: now},
		&models.ProxyLog{AppID: 1, LLMID: 1, ResponseCode: 200, TimeStamp: now},
		&models.MCPCallRecord{MCPServerID: &one, AppID: &one, Timestamp: now},
		&models.WorkUnit{Type: models.WorkUnitSession, ExternalKey: "s", AppID: 1, StartedAt: now, EndedAt: &now},
	} {
		require.NoError(t, db.Create(row).Error)
	}
	for _, table := range []string{"llm_chat_records", "tool_call_records", "proxy_logs", "mcp_call_records", "work_units"} {
		require.NoError(t, db.Exec("ALTER TABLE "+table+" RENAME TO "+table+"_rows").Error)
		require.NoError(t, db.Exec("CREATE VIEW "+table+` AS
			WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n LIMIT 1000000000)
			SELECT r.* FROM n CROSS JOIN `+table+"_rows r").Error)
	}

	started := make(chan struct{}, 100)
	signal := func(*gorm.DB) {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:started", signal))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:started", signal))

	gin.SetMode(gin.TestMode)
	a := &API{service: services.NewService(db)}
	day := now.Format(time.DateOnly)
	for _, c := range []struct {
		route, query string
		handler      gin.HandlerFunc
	}{
		{"/chat-records-per-day", "", a.getChatRecordsPerDay},
		{"/tool-calls-per-day", "", a.getToolCallsPerDay},
		{"/chat-records-per-user", "", a.getChatRecordsPerUser},
		{"/cost-analysis", "", a.getCostAnalysis},
		{"/most-used-llm-models", "", a.getMostUsedLLMModels},
		{"/tool-usage-statistics", "", a.getToolUsageStatistics},
		{"/tool-operations-usage-over-time", "tool_id=1", a.getToolOperationsUsageOverTime},
		{"/unique-users-per-day", "", a.getUniqueUsersPerDay},
		{"/token-usage-per-user", "", a.getTokenUsagePerUser},
		{"/token-usage-per-app", "", a.getTokenUsagePerApp},
		{"/token-usage-for-app", "app_id=1", a.getTokenUsageForApp},
		{"/chat-interactions-for-chat", "chat_id=1", a.getChatInteractionsForChat},
		{"/model-usage", "model_name=m", a.getModelUsage},
		{"/vendor-usage", "vendor=openai", a.getVendorUsage},
		{"/usage", "", a.getUsage},
		{"/token-usage-and-cost-for-app", "app_id=1", a.getTokenUsageAndCostForApp},
		{"/total-cost-per-vendor-and-model", "", a.getTotalCostPerVendorAndModel},
		{"/apps-for-model", "llm_id=1&model_name=m", a.getAppsForModel},
		{"/budget-usage", "", a.getBudgetUsage},
		{"/app-interactions-over-time", "app_id=1", a.getAppInteractionsOverTime},
		{"/proxy-logs-for-llm", "llm_id=1", a.getProxyLogsForLLM},
		{"/proxy-logs-for-app", "app_id=1", a.getProxyLogsForApp},
		{"/app-activity", "app_ids=1", a.getAppActivity},
		{"/decisions", "", a.getDecisionUsage},
		{"/service-tier-usage", "", a.getServiceTierUsage},
		{"/identity-usage", "group_by=agent_id", a.getIdentityUsage},
		{"/coding-sessions", "", a.listCodingSessions},
		{"/coding-sessions/:id", "", a.getCodingSession},
		{"/coding-sessions/:id/calls", "", a.listCodingSessionCalls},
		{"/mcp/overview", "", a.getMCPAnalyticsOverview},
		{"/mcp/servers/:id/summary", "", a.getMCPServerSummary},
		{"/mcp/servers/:id/timeseries", "interval=day", a.getMCPServerTimeseries},
		{"/mcp/servers/:id/tools", "", a.getMCPServerTools},
		{"/mcp/servers/:id/apps", "", a.getMCPServerApps},
		{"/mcp/apps/:id", "", a.getMCPAppUsage},
		{"/portal/:id/usage", "", a.getUserAppUsage},
		{"/portal/:id/interactions", "", a.getUserAppInteractions},
	} {
		t.Run(c.route, func(t *testing.T) {
			for len(started) > 0 {
				<-started
			}
			router := gin.New()
			router.GET(c.route, func(g *gin.Context) { g.Set("user", user) }, c.handler)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			url := strings.Replace(c.route, ":id", "1", 1) + "?start_date=" + day + "&end_date=" + day + "&" + c.query
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil).WithContext(ctx))
			}()

			select {
			case <-started:
			case <-done:
				t.Fatalf("the handler ran no query: %d %s", w.Code, w.Body)
			case <-time.After(10 * time.Second):
				t.Fatal("no query started")
			}
			select {
			case <-done:
				t.Fatalf("the handler returned before the cancel: %d %s", w.Code, w.Body)
			case <-time.After(100 * time.Millisecond):
			}
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the query still runs 10 s after the request was cancelled")
			}
		})
	}
}
