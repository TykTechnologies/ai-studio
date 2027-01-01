package retention

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	purgedTables = regexp.MustCompile(`\b(llm_chat_records|proxy_logs|compliance_events)\b`)
	purgedModels = []string{"LLMChatRecord", "ProxyLog", "ComplianceEvent"}
)

// queriesIn returns the functions of a Go file that query a table which
// retention deletes from, and those that call models.ReadUsage. It finds the
// name of a table in a string, and a model as gorm is given one: an empty
// value, a slice (also as a result) or a variable. A query outside of a function is "var".
func queriesIn(src []byte) (raw, summary []string, err error) {
	file, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	isModel := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.StarExpr:
				e = x.X
				continue
			case *ast.SelectorExpr:
				return slices.Contains(purgedModels, x.Sel.Name)
			case *ast.Ident:
				return slices.Contains(purgedModels, x.Name)
			}
			return false
		}
	}
	for _, decl := range file.Decls {
		name := "var"
		var root ast.Node = decl
		if f, ok := decl.(*ast.FuncDecl); ok {
			if name = f.Name.Name; f.Body == nil {
				continue
			}
			root = f.Body
		}
		queries, reads := false, false
		if f, ok := decl.(*ast.FuncDecl); ok && f.Type.Results != nil {
			for _, r := range f.Type.Results.List {
				list, isList := r.Type.(*ast.ArrayType)
				queries = queries || isList && isModel(list.Elt)
			}
		}
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ImportSpec, *ast.FuncType:
				return false
			case *ast.Field: // a struct's: its tag is a string
				return false
			case *ast.BasicLit:
				queries = queries || n.Kind == token.STRING && purgedTables.MatchString(n.Value)
			case *ast.CompositeLit:
				queries = queries || len(n.Elts) == 0 && n.Type != nil && isModel(n.Type)
			case *ast.ArrayType:
				queries = queries || isModel(n.Elt)
			case *ast.ValueSpec:
				queries = queries || n.Type != nil && isModel(n.Type)
			case *ast.CallExpr:
				switch f := n.Fun.(type) {
				case *ast.Ident:
					reads = reads || f.Name == "ReadUsage" || f.Name == "readUsage"
					queries = queries || f.Name == "new" && len(n.Args) == 1 && isModel(n.Args[0])
				case *ast.SelectorExpr:
					reads = reads || f.Sel.Name == "ReadUsage"
				}
			}
			return true
		})
		if queries {
			raw = append(raw, name)
		}
		if reads {
			summary = append(summary, name)
		}
	}
	return raw, summary, nil
}

// notScanned are directories without code of Studio. Nested modules (the
// Microgateway, which has a database of its own, and the enterprise module) are
// left out too: a new query in the enterprise module isn't caught here.
var notScanned = []string{"third_party", "node_modules", "docs", "examples", "community", "enterprise", "tyk-internal", "testdata", "proto"}

// queriesOfStudio is queriesIn of every file, by its path.
func queriesOfStudio(t *testing.T) (raw, summary map[string][]string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	require.NoError(t, err)
	raw, summary = map[string][]string{}, map[string][]string{}
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			_, notAModule := os.Stat(filepath.Join(path, "go.mod"))
			if notAModule == nil || strings.HasPrefix(d.Name(), ".") || slices.Contains(notScanned, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if os.IsNotExist(err) { // a link into a submodule that isn't there
			return nil
		}
		if err != nil {
			return err
		}
		r, s, err := queriesIn(src)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if len(r) > 0 {
			raw[filepath.ToSlash(name)] = r
		}
		if len(s) > 0 {
			summary[filepath.ToSlash(name)] = s
		}
		return nil
	}))
	return raw, summary
}

// How a function reads the tables.
const (
	// sealedDays: sums through models.ReadUsage, so its figures stay the same
	// when the records are deleted. It has a case in readers().
	sealedDays = "sealed days"
	// recordsOnly: finds nothing for deleted records. Say why that is right.
	recordsOnly = "records only"
	// noReport: writes, maintains, defines or names the tables.
	noReport = "no report"
)

// queries classifies every function of Studio that queries llm_chat_records,
// proxy_logs or compliance_events. A new one that adds up usage for a report
// belongs under sealedDays: read with models.ReadUsage, and add it to readers().
var queries = []struct{ file, class, functions, why string }{
	{"analytics/app_activity.go", sealedDays, "GetAppActivity", ""},
	{"analytics/project_export.go", sealedDays, "WriteChargeback", ""},
	{"analytics/stats.go", sealedDays, "GetTotalCostPerVendorAndModel GetAppsForModel GetBudgetUsage", ""},
	{"models/token_totals.go", sealedDays, "Read", ""},
	{"services/developercosts/roller.go", sealedDays, "count", ""},

	{"analytics/app_activity.go", recordsOnly, "GetAppSpending", "the current budget period, which the guard keeps (Budgets)"},
	{"analytics/app_activity.go", recordsOnly, "GetAppsLastSeen", "proxy logs; the guard warns (AgentLastSeen)"},
	{"analytics/coding_sessions.go", recordsOnly, "filterProxyLogs", "a list of proxy logs"},
	{"analytics/project_export.go", recordsOnly, "projectRecords", "a list of records; the guard warns (ProjectExport)"},
	{"analytics/stats.go", recordsOnly, "GetChatInteractionsForChat", "one chat: summaries don't have the chat"},
	{"analytics/stats.go", recordsOnly, "periodUsage", "the current budget period, which the guard keeps (Budgets)"},
	{"analytics/stats.go", recordsOnly, "proxyLogSearch GetProxyLogsForAppID GetProxyLogsWithLatencyForApp proxyLogsForLLM GetProxyLogsForLLM proxyLogChatRecords proxyLogsNewestPage proxyLogsSlowestPage var", "lists of proxy logs; the guard warns (LogExport)"},
	{"api/guardrail_block_report_handlers.go", recordsOnly, "reportGuardrailBlock", "one event; the guard warns (GuardrailReports)"},
	{"api/guardrail_blocks_handlers.go", recordsOnly, "getUserAppGuardrailBlocks", "a list of events; the guard warns (GuardrailReports)"},
	{"grpc/budget_usage_tracker.go", recordsOnly, "usageOf sumSpend", "budget enforcement (Budgets)"},
	{"grpc/control_server.go", recordsOnly, "buildSnapshot", "budget enforcement (Budgets)"},
	{"models/call_trace.go", recordsOnly, "callSpansSQL untracedCallsSQL GetSessionTraceFacts TraceCodingSessions SpanCalls", "links between the calls of coding sessions and their traces; the guard warns (CodingSessions)"},
	{"models/ledger_roll.go", recordsOnly, "Records", "the context ledger's roller (ContextLedger)"},
	{"models/repository_usage.go", recordsOnly, "var RepositoryUsages", "the days that aren't sealed; the others come from repository_usage_daily (TestSeal_Repositories_Postgres)"},
	{"models/repository_usage.go", recordsOnly, "read", "the calls of a revision; UsageOfRevision says when some may be deleted"},
	{"models/session_governance.go", recordsOnly, "SessionAutonomy", "how one coding session runs, for the cap its page shows; the guard warns (CodingSessions)"},
	{"models/session_usage.go", recordsOnly, "var SessionTurns", "the calls of coding sessions; the guard warns (CodingSessions)"},
	{"models/trace_tool_decision.go", recordsOnly, "TraceCallOwners TraceTurns", "which session made the calls of a trace: without it the trace places a decision in the session only, or doesn't have it. Tool decisions still lists it; the guard warns (CodingSessions)"},
	{"services/compliance/event_record.go", recordsOnly, "EventRecord EventsByRequest", "single events; the guard warns (ComplianceOverview)"},
	{"services/developercosts/roller.go", recordsOnly, "countNew lastRecord", "finds the days with new calls, which count then reads"},
	{"services/guardrail_exceptions.go", recordsOnly, "checkExceptionSourceEvent", "one event; the guard warns (GuardrailReports)"},
	{"services/identity_budgets.go", recordsOnly, "identityBudgetSpend", "budget enforcement (Budgets)"},
	{"services/ledger/classifier.go", recordsOnly, "ReportClassifier", "the context ledger (ContextLedger)"},
	{"services/ledger/hits.go", recordsOnly, "sessionEvents", "the context ledger (ContextLedger)"},
	{"services/ledger/rollup.go", recordsOnly, "agentCalls", "the context ledger (ContextLedger)"},
	{"services/ledger/store.go", recordsOnly, "loadRecords addLater", "the context ledger (ContextLedger)"},
	{"services/ledger/whatif_levers.go", recordsOnly, "recordedWrites", "what-if runs; the guard warns (WhatIf)"},
	{"services/ledger/whatif_rule.go", recordsOnly, "ledgerCalls records", "what-if runs; the guard warns (WhatIf)"},
	{"services/performance/recompute.go", recordsOnly, "var chatQuery logQuery routerQuery logPages forEachLogPage", "the performance roller (PerformanceRollups)"},
	{"services/performance/roller.go", recordsOnly, "rollNew maxIDs", "the performance roller (PerformanceRollups)"},
	{"services/prices.go", recordsOnly, "recalculateChatRecordCosts chatRecordsPricedBySQL BackfillUnpricedHistory CountUnpricedHistory", "prices records; sealed days keep their cost"},
	{"services/projects/unexpected_agent_types.go", recordsOnly, "unexpectedCalls", "the last 24 hours"},
	{"services/toolrules/decisions.go", recordsOnly, "ReportLimited ReportLost saveEvents", "a user's events of at most the last 7 days, so as not to repeat them"},
	{"services/bypassfindings/sources.go", recordsOnly, "flaggedCalls", "the last 7 whole days; budgets need the records for longer (Budgets)"},
	{"services/bypassfindings/unverifiable.go", recordsOnly, "unverifiableCalls", "the last 7 whole days; budgets need the records for longer (Budgets)"},
	{"services/spendanomaly/contributors.go", recordsOnly, "breakdown", "spend anomalies (SpendAnomalies)"},
	{"services/spendanomaly/roller.go", recordsOnly, "rollNew maxChatRecordID recomputeQuery", "spend anomalies (SpendAnomalies)"},

	{"analytics/analytics.go", noReport, "RecordProjectContentMessage", "writes"},
	{"analytics/database_handler.go", noReport, "start startWorker", "writes"},
	{"analytics/edge_batch.go", noReport, "storedRecords RecordEdgeBatch", "writes, and looks for what a repeated batch has written"},
	{"analytics/stats.go", noReport, "costBreakdownSQL joinPrices", "parts of the query of GetTotalCostPerVendorAndModel and SummariseUsage"},
	{"analytics/project_export.go", noReport, "var", "columns of WriteChargeback"},
	{"analytics/team_stamp.go", noReport, "stamp", "writes"},
	{"analytics/tee.go", noReport, "RecordChatRecordsBatch RecordProxyLogsBatch RecordComplianceEvents", "writes"},
	{"analytics/usage_daily.go", noReport, "SummariseUsage", "makes the summaries"},
	{"api/filter_handlers.go", noReport, "testFilter", "a field of a response"},
	{"cmd/spend-traffic/main.go", noReport, "run", "makes test traffic"},
	{"grpc/control_server.go", noReport, "SendAnalyticsPulse", "writes"},
	{"models/agent_trace_purge.go", noReport, "PurgeAgentTraceContent AgentTraceSpansWithContent", "removes content from proxy logs"},
	{"models/analytics_models.go", noReport, "AnalyticsModels", "schema"},
	{"models/concurrent_index.go", noReport, "var", "schema"},
	{"models/models.go", noReport, "InitModels", "schema"},
	{"models/repository_usage.go", noReport, "SummariseRepositories", "makes the summaries"},
	{"models/retention.go", noReport, "var", "the names of the data sets"},
	{"models/team_budget.go", noReport, "BackfillTeamAttribution", "writes"},
	{"models/usage_source.go", noReport, "var Requests ReadUsage checkBare", "the source of the readers of sealed days"},
	{"models/vcs_reference_store.go", noReport, "unreferenced", "asks only whether a call still names the repository"},
	{"models/vcs_reference_store.go", noReport, "deleteSessionVCSReports", "finds what an erasure deletes"},
	{"performance/framework/testutil.go", noReport, "NewBenchmarkDB", "a test database"},
	{"pkg/testinfra/pgtest/pgtest.go", noReport, "HoldIndexBuild WaitIndexBuildHeld", "a test database"},
	{"proxy/budget_log_only.go", noReport, "record recordSwitch", "writes"},
	{"scripting/compliance_recorder.go", noReport, "RecordComplianceEvents", "writes"},
	{"services/developercosts/roller.go", noReport, "var", "the condition that count and countNew share"},
	{"services/retention/clock.go", noReport, "newestRecord", "when the last record was stored"},
	{"services/retention/ids.go", noReport, "var readIDs", "how ids are given out"},
	{"services/retention/pass.go", noReport, "sealedDays leftBehind", "what is left to delete"},
	{"services/retention/preview.go", noReport, "search expiredChatRecords", "counts what a period would delete"},
	{"services/retention/purge.go", noReport, "deleteSealedBatch countDay checkDay", "deletes what has expired"},
	{"services/retention/seal.go", noReport, "writers firstRecord Seal whereLate addLateBatch", "makes the summaries"},
	{"services/spendanomaly/trafficgen/db.go", noReport, "RefuseRewrite ChatRecords", "makes test traffic"},
	{"tools/gendata/gendata.go", noReport, "main dropTables", "makes test data"},
}

// unclassified returns the functions of found ("file: function") that queries
// doesn't have, and stale those it has that aren't there.
func unclassified(found map[string][]string) (missing, stale []string) {
	known, there := map[string]bool{}, map[string]bool{}
	for _, q := range queries {
		for _, f := range strings.Fields(q.functions) {
			known[q.file+": "+f] = true
		}
	}
	for file, functions := range found {
		for _, f := range functions {
			name := file + ": " + f
			if there[name] = true; !known[name] {
				missing = append(missing, name)
			}
		}
	}
	for name := range known {
		if !there[name] {
			stale = append(stale, name)
		}
	}
	slices.Sort(missing)
	slices.Sort(stale)
	return slices.Compact(missing), stale
}

// Retention deletes chat records, proxy logs and compliance events. A report
// that adds them up and isn't read with models.ReadUsage would show less from
// then on, so each function that queries them has to be classified.
func TestQueries_Classified(t *testing.T) {
	raw, summary := queriesOfStudio(t)
	missing, stale := unclassified(raw)
	assert.Empty(t, missing, "query tables that retention deletes from: classify them in queries")
	assert.Empty(t, stale, "are in queries but don't query the tables (any more)")
	for _, q := range queries {
		assert.True(t, q.class == sealedDays || q.why != "", "%s: %s: say why", q.file, q.functions)
		if q.class != sealedDays {
			continue
		}
		for _, f := range strings.Fields(q.functions) {
			assert.Contains(t, summary[q.file], f, "%s doesn't use ReadUsage", q.file)
		}
	}
	// The project reports in services/projects share one reader, records.
	for file, functions := range summary {
		for _, f := range functions {
			if file == "models/token_totals.go" {
				f = "TokenTotals"
			}
			assert.True(t, !ast.IsExported(f) || slices.ContainsFunc(readers(), func(r reader) bool { return strings.HasPrefix(r.name, f) }),
				"%s: %s has no case in readers()", file, f)
		}
	}
}

// A new query is found however it names the table.
func TestQueries_NewOneFails(t *testing.T) {
	for name, body := range map[string]string{
		"model":           "func New(db *gorm.DB) { db.Model(&models.LLMChatRecord{}).Count(&n) }",
		"new":             "func New(db *gorm.DB) { db.Model(new(models.ProxyLog)).Count(&n) }",
		"slice":           "func New(db *gorm.DB) { var all []models.ComplianceEvent; db.Find(&all) }",
		"slice of points": "func New(db *gorm.DB) { all := []*models.LLMChatRecord{}; db.Find(&all) }",
		"variable":        "func New(db *gorm.DB) { var last models.ProxyLog; db.Last(&last) }",
		"result":          "func New(db *gorm.DB) (all []models.ProxyLog, err error) { err = db.Find(&all).Error; return }",
		"table":           `func New(db *gorm.DB) { db.Table("llm_chat_records AS r").Count(&n) }`,
		"SQL":             "func New(db *gorm.DB) { db.Raw(`SELECT 1 FROM proxy_logs`) }",
		"method":          "func (s *Service) New() { s.db.Model(&LLMChatRecord{}).Count(&n) }",
	} {
		raw, _, err := queriesIn([]byte("package analytics\n" + body))
		require.NoError(t, err, name)
		missing, _ := unclassified(map[string][]string{"analytics/stats.go": raw})
		assert.Equal(t, []string{"analytics/stats.go: New"}, missing, name)
	}
	raw, _, err := queriesIn([]byte("package analytics\n// New reads no llm_chat_records.\n" +
		"func New(r *models.LLMChatRecord, all []*models.LLMChatRecord) *models.LLMChatRecord { return &models.LLMChatRecord{Name: r.Name} }"))
	require.NoError(t, err)
	assert.Empty(t, raw, "takes and makes records")
}
