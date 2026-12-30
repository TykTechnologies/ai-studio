package retention

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// reader is a report that reads sealed days (models.ReadUsage), called with a
// filter or without.
type reader struct {
	name string
	// filter is the SQL of what the report may count, "" for everything.
	filter string
	// allTime is set for a report without a range.
	allTime bool
	read    func(db *gorm.DB, from, to time.Time) (any, error)
}

// app1 to app3 are the Apps of readersFixture: one that exists, one deleted
// softly and one without a row. The LLMs, users and projects have the same ids
// (projects from 1 on, as they are created in that order).
const app1, app2, app3 = uint(1), uint(2), uint(3)

// chargeback is WriteChargeback's CSV.
func chargeback(ids []uint, period string, byMember bool) func(*gorm.DB, time.Time, time.Time) (any, error) {
	return func(db *gorm.DB, from, to time.Time) (any, error) {
		var out bytes.Buffer
		err := analytics.WriteChargeback(context.Background(), db, analytics.ProjectExportFilter{ProjectIDs: ids, Start: from, End: to}, period, byMember, &out)
		return out.String(), err
	}
}

// projectUsage is all that a project page shows.
func projectUsage(u *projects.ProjectUsage, err error, r projects.Range) (any, error) {
	if err != nil {
		return nil, err
	}
	labels := map[uint]string{app1: "one", app2: "two"}
	return map[string]any{"total": u.Total, "daily": u.Daily, "apps": u.ByApp, "models": u.ByModel,
		"model stacks": u.ModelStacks(r), "app stacks": u.AppStacks(r, labels, labels)}, nil
}

// readers are all of them, with every filter they have.
func readers() []reader {
	proxy, one := ptr(models.ProxyInteraction), ptr(app1)
	const isProxy = "interaction_type = 'proxy'"
	in := func(from, to time.Time, ids ...uint) projects.Range {
		return projects.Range{Start: from, End: to, AllProjects: ids == nil, ProjectIDs: ids}
	}
	type rows = func(db *gorm.DB, from, to time.Time) (any, error)
	costs := func(typ *models.InteractionType, llm *uint) rows {
		return func(db *gorm.DB, from, to time.Time) (any, error) {
			out, err := analytics.GetTotalCostPerVendorAndModel(db, from, to, typ, llm)
			slices.SortFunc(out, func(a, b analytics.VendorModelCost) int { return cmp.Compare(a.Model, b.Model) }) // equal costs come in any order
			return out, err
		}
	}
	budgets := func(llm *uint, only string) rows {
		return func(db *gorm.DB, from, to time.Time) (any, error) {
			last := to.AddDate(0, 0, -1) // it is inclusive
			out, err := analytics.GetBudgetUsage(db, &from, &last, llm)
			out = slices.DeleteFunc(out, func(u models.BudgetUsage) bool { return only != "" && u.EntityType != only })
			slices.SortFunc(out, func(a, b models.BudgetUsage) int {
				return cmp.Or(cmp.Compare(a.EntityType, b.EntityType), cmp.Compare(a.EntityID, b.EntityID), cmp.Compare(a.Name, b.Name))
			})
			return out, err
		}
	}
	identity := func(group string, f analytics.IdentityUsageFilter) rows {
		return func(db *gorm.DB, from, to time.Time) (any, error) {
			out, err := analytics.GetIdentityUsage(db, from, to, group, f)
			if err == nil {
				slices.SortFunc(out.Rows, func(a, b analytics.IdentityUsageRow) int {
					return cmp.Compare(fmt.Sprint(a.Key != nil && *a.Key != "", a.Currency, a.Cost), fmt.Sprint(b.Key != nil && *b.Key != "", b.Currency, b.Cost))
				})
			}
			return out, err
		}
	}
	return []reader{
		{name: "GetChatRecordsPerDay", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetChatRecordsPerDay(db, &from, &to)
		}},
		{name: "GetChatRecordsPerUser", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetChatRecordsPerUser(db, from, to)
		}},
		{name: "GetCostAnalysis", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetCostAnalysis(db, from, to, nil)
		}},
		{name: "GetCostAnalysis", filter: isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetCostAnalysis(db, from, to, proxy)
		}},
		{name: "GetMostUsedLLMModels", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetMostUsedLLMModels(db, from, to, nil)
		}},
		{name: "GetMostUsedLLMModels", filter: isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetMostUsedLLMModels(db, from, to, proxy)
		}},
		{name: "GetUniqueUsersPerDay", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUniqueUsersPerDay(db, from, to)
		}},
		{name: "GetTokenUsagePerUser", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsagePerUser(db, from, to, nil)
		}},
		{name: "GetTokenUsagePerUser", filter: isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsagePerUser(db, from, to, proxy)
		}},
		{name: "GetTokenUsagePerApp", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsagePerApp(db, from, to, nil)
		}},
		{name: "GetTokenUsagePerApp", filter: isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsagePerApp(db, from, to, proxy)
		}},
		{name: "GetTokenUsageForApp", filter: "app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsageForApp(db, from, to, app1)
		}},
		{name: "GetTokenUsageAndCostForApp", filter: "app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetTokenUsageAndCostForApp(db, from, to, app1)
		}},
		{name: "GetAppInteractionsOverTime", filter: "app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetAppInteractionsOverTime(db, from, to, app1)
		}},
		{name: "GetModelUsage", filter: "name = 'gpt-4o'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetModelUsage(db, from, to, "gpt-4o")
		}},
		{name: "GetVendorUsage", filter: "vendor = 'openai'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetVendorUsage(db, from, to, "openai", nil)
		}},
		{name: "GetVendorUsage of an LLM", filter: "vendor = 'openai' AND llm_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetVendorUsage(db, from, to, "openai", one)
		}},
		{name: "GetUsage", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "", nil, nil, nil, "")
		}},
		{name: "GetUsage of a vendor", filter: "vendor = 'openai'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "openai", nil, nil, nil, "")
		}},
		{name: "GetUsage of an LLM", filter: "llm_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "", one, nil, nil, "")
		}},
		{name: "GetUsage of an App", filter: "app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "", nil, one, nil, "")
		}},
		{name: "GetUsage", filter: isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "", nil, nil, proxy, "")
		}},
		{name: "GetUsage without a model", filter: "(name IS NULL OR name = '')", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetUsage(db, from, to, "", nil, nil, nil, "Unknown")
		}},
		{name: "GetTotalCostPerVendorAndModel", filter: "name IS NOT NULL", read: costs(nil, nil)},
		{name: "GetTotalCostPerVendorAndModel", filter: "name IS NOT NULL AND " + isProxy, read: costs(proxy, nil)},
		{name: "GetTotalCostPerVendorAndModel of an LLM", filter: "name IS NOT NULL AND llm_id = 1", read: costs(nil, one)},
		{name: "GetAppsForModel", filter: "llm_id = 3 AND name = 'gpt-4o'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetAppsForModel(db, from, to, 3, "gpt-4o", nil)
		}},
		{name: "GetAppsForModel", filter: "llm_id = 3 AND name = 'gpt-4o' AND " + isProxy, read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetAppsForModel(db, from, to, 3, "gpt-4o", proxy)
		}},
		{name: "GetBudgetUsage", read: budgets(nil, "")},
		{name: "GetBudgetUsage of an LLM", filter: "llm_id = 1", read: budgets(one, "LLM")},
		{name: "GetAppActivity", filter: "app_id IN (1, 2)", allTime: true, read: func(db *gorm.DB, from, _ time.Time) (any, error) {
			return analytics.GetAppActivity(db, []uint{app1, app2}, from)
		}},
		{name: "GetDecisionUsage", filter: "request_kind = 'decision'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetDecisionUsage(db, from, to, nil, nil)
		}},
		{name: "GetDecisionUsage of an LLM", filter: "request_kind = 'decision' AND llm_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetDecisionUsage(db, from, to, one, nil)
		}},
		{name: "GetDecisionUsage of an App", filter: "request_kind = 'decision' AND app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetDecisionUsage(db, from, to, nil, one)
		}},
		{name: "GetServiceTierUsage", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetServiceTierUsage(db, from, to, nil, nil, nil)
		}},
		{name: "GetServiceTierUsage of an LLM", filter: "llm_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetServiceTierUsage(db, from, to, one, nil, nil)
		}},
		{name: "GetServiceTierUsage of an App", filter: "app_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetServiceTierUsage(db, from, to, nil, one, nil)
		}},
		{name: "GetServiceTierUsage of a tier", filter: "service_tier = 'batch'", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetServiceTierUsage(db, from, to, nil, nil, ptr("batch"))
		}},
		{name: "GetServiceTierUsage without a tier", filter: "(service_tier IS NULL OR service_tier IN ('', 'default', 'auto'))", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return analytics.GetServiceTierUsage(db, from, to, nil, nil, ptr(analytics.ServiceTierNone))
		}},
		{name: "GetIdentityUsage by agent", filter: models.NotOwnCallSQL(""), read: identity(analytics.IdentityGroupAgent, analytics.IdentityUsageFilter{})},
		{name: "GetIdentityUsage by catalog type", filter: models.NotOwnCallSQL(""), read: identity(analytics.IdentityGroupCatalogType, analytics.IdentityUsageFilter{})},
		{name: "GetIdentityUsage of an agent", filter: "agent_id = 1", read: identity(analytics.IdentityGroupUser, analytics.IdentityUsageFilter{AgentID: one})},
		{name: "GetIdentityUsage of a user", filter: "identity_user_id = 1", read: identity(analytics.IdentityGroupAgentType, analytics.IdentityUsageFilter{UserID: one})},
		{name: "GetIdentityUsage of a type", filter: "agent_type_id IN ('acme_bot', 'acme-bot')", read: identity(analytics.IdentityGroupAgentType, analytics.IdentityUsageFilter{AgentTypeID: ptr("acme_bot")})},
		{name: "GetIdentityUsage of a source", filter: "agent_type_source = 'registry'", read: identity(analytics.IdentityGroupAgentType, analytics.IdentityUsageFilter{AgentTypeSource: ptr(string(authidentity.AgentTypeRegistry))})},
		{name: "GetIdentityUsage of an App", filter: "app_id = 1", read: identity(analytics.IdentityGroupUser, analytics.IdentityUsageFilter{AppID: one})},
		{name: "WriteChargeback of all projects", filter: "project_id IS NOT NULL", read: chargeback(nil, analytics.PeriodDay, true)},
		{name: "WriteChargeback of a project", filter: "project_id = 1", read: chargeback([]uint{1}, analytics.PeriodMonth, false)},
		{name: "RangeUsageByProject, all", filter: "project_id IS NOT NULL", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return projects.RangeUsageByProject(db, in(from, to))
		}},
		{name: "RangeUsageByProject", filter: "project_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return projects.RangeUsageByProject(db, in(from, to, 1))
		}},
		{name: "DailyByProject", filter: "project_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return projects.DailyByProject(db, in(from, to, 1))
		}},
		{name: "UnattributedUsage", filter: "project_id IS NULL", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return projects.UnattributedUsage(db, in(from, to))
		}},
		{name: "ReadProjectUsage", filter: "project_id = 1", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			u, err := projects.ReadProjectUsage(db, 1, in(from, to))
			return projectUsage(u, err, in(from, to))
		}},
		{name: "ReadAppUsage", filter: "project_id = 1 AND app_id = 2", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			u, err := projects.ReadAppUsage(db, 1, app2, in(from, to))
			return projectUsage(u, err, in(from, to))
		}},
		{name: "OutsideUsage", filter: "project_id IS NULL AND user_id = 5", read: func(db *gorm.DB, from, to time.Time) (any, error) {
			return projects.OutsideUsage(db, 5, in(from, to))
		}},
		{name: "TokenTotals", allTime: true, read: func(db *gorm.DB, _, _ time.Time) (any, error) {
			all, byType, err := models.NewTokenTotals().Read(db)
			return []any{all, byType}, err
		}},
		{name: "GetTotalTokens", allTime: true, read: func(db *gorm.DB, _, _ time.Time) (any, error) {
			return models.GetTotalTokens(db)
		}},
		{name: "GetTotalTokensByInteractionType", filter: isProxy, allTime: true, read: func(db *gorm.DB, _, _ time.Time) (any, error) {
			return models.GetTotalTokensByInteractionType(db, models.ProxyInteraction)
		}},
	}
}

// readersFixture is fixture on two days, and on five from the day before
// sealDay the calls of three Apps, LLMs, users and projects, written in several
// time zones.
func readersFixture(t *testing.T, db *gorm.DB) {
	t.Helper()
	fixture(t, db)
	for id := uint(1); id <= 3; id++ {
		name := fmt.Sprint("n", id)
		require.NoError(t, db.Create(&models.User{ID: id, Name: name, Email: name + "@example.test"}).Error)
		require.NoError(t, db.Create(&models.LLM{ID: id, Name: name, Vendor: models.OPENAI}).Error)
		require.NoError(t, db.Create(&models.Project{Name: name, BudgetCode: name}).Error)
		if id != app3 {
			credential := models.Credential{KeyID: name, Secret: name}
			require.NoError(t, db.Create(&credential).Error)
			require.NoError(t, db.Create(&models.App{ID: id, Name: name, UserID: id, CredentialID: credential.ID}).Error)
		}
	}
	require.NoError(t, db.Delete(&models.App{}, app2).Error)

	zones := []*time.Location{time.UTC, time.FixedZone("", 13*3600), time.FixedZone("", -10*3600)}
	var records []models.LLMChatRecord
	for day := -1; day <= 3; day++ {
		for i := range 18 {
			id := uint(i%3 + 1)
			at := sealDay.AddDate(0, 0, day).Add(time.Duration(i)*80*time.Minute + 7*time.Millisecond)
			r := record(at.In(zones[i/3%3]))
			n := (day + 2) * (i + 1)
			r.AppID, r.LLMID, r.UserID, r.ProjectID, r.BudgetCode = id, uint(i/2%3+1), id, ptr(uint(i/4%3+1)), "code"
			r.PromptTokens, r.TotalTokens, r.Cost = 100+n, 150+n, 30.7*float64(n)
			r.AgentID, r.IdentityUserID = ptr(id), ptr(uint(i/6+1))
			switch i % 4 {
			case 0:
				r.AgentTypeID, r.AgentTypeSource = "claude_code", string(authidentity.AgentTypeRegistry)
			case 1:
				r.AgentTypeID, r.AgentTypeSource = "acme-bot", string(authidentity.AgentTypeDeclared)
				r.InteractionType = models.ChatInteraction
			case 2:
				r.AgentTypeID, r.AgentTypeSource = "acme_bot", string(authidentity.AgentTypeDeclared)
				r.ServiceTier, r.Vendor, r.Name = "batch", "anthropic", "claude"
			}
			if i%5 == 0 {
				r.RequestKind, r.DecisionQuestions, r.Choices = models.DecisionRequest, 3, i%2*2
			}
			records = append(records, r, r) // a summary of one would hide a count of summaries
		}
	}
	store(t, db, records...)
}

// comparable is v as it is compared: what a client sees, with times in UTC.
func comparable(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case string:
			if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
				return at.UTC().Format(time.RFC3339Nano)
			}
		}
		return v
	}
	return walk(out)
}

// difference is where a and b differ, "" when they don't. Numbers can by 1e-9
// of their size: a sum of floats depends on the order.
func difference(path string, a, b any) string {
	switch a := a.(type) {
	case float64:
		if b, ok := b.(float64); ok && math.Abs(a-b) <= 1e-9*max(math.Abs(a), math.Abs(b)) {
			return ""
		}
	case map[string]any:
		b, ok := b.(map[string]any)
		if !ok || len(a) != len(b) {
			break
		}
		for k := range a {
			if d := difference(path+"."+k, a[k], b[k]); d != "" {
				return d
			}
		}
		return ""
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			break
		}
		for i := range a {
			if d := difference(fmt.Sprintf("%s[%d]", path, i), a[i], b[i]); d != "" {
				return d
			}
		}
		return ""
	default:
		if a == b {
			return ""
		}
	}
	return fmt.Sprintf("%s: %v and %v", path, a, b)
}

func readAll(t *testing.T, db *gorm.DB, from, to time.Time) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, r := range readers() {
		got, err := r.read(db, from, to)
		require.NoError(t, err, r.name)
		key := r.name + " | " + r.filter
		require.NotContains(t, out, key)
		out[key] = comparable(t, got)
	}
	return out
}

func assertSame(t *testing.T, want, got map[string]any, what string) {
	t.Helper()
	for name := range want {
		assert.Empty(t, difference("", want[name], got[name]), "%s: %s", name, what)
	}
}

// parity seals three days, the first of them before the range, and compares
// every reader before that, after it, and with the records deleted.
func parity(t *testing.T, from, to time.Time) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		readersFixture(t, db)
		before := readAll(t, db, from, to)
		seal(t, sealService(db), sealDay.AddDate(0, 0, -1), sealDay, sealDay.AddDate(0, 0, 1))
		assertSame(t, before, readAll(t, db, from, to), "sealed")
		deleteSealed(t, db)
		require.EqualValues(t, 72, count(t, db, &models.LLMChatRecord{}), "two days are left")
		assertSame(t, before, readAll(t, db, from, to), "deleted")

		require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
		require.NoError(t, db.Exec("DELETE FROM usage_daily").Error)
		for name, empty := range readAll(t, db, from, to) {
			assert.NotEmpty(t, difference("", before[name], empty), "%s has nothing to compare", name)
		}
	})
}

func TestSeal_Parity_Postgres(t *testing.T) { parity(t, sealDay, sealDay.AddDate(0, 0, 2)) }

func TestSeal_RangeAcrossWatermark_Postgres(t *testing.T) {
	parity(t, sealDay, sealDay.AddDate(0, 0, 3))
}

// With sealed days in the range, a report counts nothing outside its filter and
// its range: it stays the same without those rows, and doesn't without the
// others.
func TestReaders_KeepToTheirFilter_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		readersFixture(t, db)
		from, to := sealDay, sealDay.AddDate(0, 0, 3)
		seal(t, sealService(db), sealDay.AddDate(0, 0, -1), sealDay, sealDay.AddDate(0, 0, 1))
		deleteSealed(t, db)
		for _, r := range readers() {
			filter := cmp.Or(r.filter, "1 = 1")
			records, days := gorm.Expr("1 = 1"), gorm.Expr("1 = 1")
			if !r.allTime {
				records, days = models.TimeRange(db, "time_stamp", from, to), gorm.Expr("day >= ? AND day < ?", from, to)
			}
			got, err := r.read(db, from, to)
			require.NoError(t, err, r.name)
			without := func(what string) any {
				t.Helper()
				var out any
				tx := db.Begin()
				defer tx.Rollback()
				raw := tx.Exec("DELETE FROM llm_chat_records WHERE "+fmt.Sprintf(what, filter), records)
				require.NoError(t, raw.Error)
				sealed := tx.Exec("DELETE FROM usage_daily WHERE "+fmt.Sprintf(what, filter), days)
				require.NoError(t, sealed.Error)
				if r.filter != "" || !r.allTime {
					require.NotZero(t, sealed.RowsAffected, r.name)
				}
				out, err := r.read(tx, from, to)
				require.NoError(t, err, r.name)
				return comparable(t, out)
			}
			others := without("NOT COALESCE((%s) AND (?), FALSE)")
			assert.Empty(t, difference("", comparable(t, got), others), "%s | %s counts other rows", r.name, r.filter)
			own := without("(%s) AND (?)")
			assert.NotEmpty(t, difference("", comparable(t, got), own), "%s | %s counts nothing", r.name, r.filter)
		}
	})
}

// models.ReadUsage takes a zero end for an open side. For a report it is a date
// before every record.
func TestReaders_ZeroEnd(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	readersFixture(t, db)
	seal(t, sealService(db), sealDay.AddDate(0, 0, -1), sealDay)
	read := func() map[string]any {
		out := map[string]any{}
		for _, r := range readers() {
			if r.allTime || strings.HasPrefix(r.name, "GetBudgetUsage") { // which adds a day to its end
				continue
			}
			got, err := r.read(db, sealDay, time.Time{})
			require.NoError(t, err, r.name)
			out[r.name+" | "+r.filter] = comparable(t, got)
		}
		return out
	}
	got := read()
	require.NoError(t, db.Exec("DELETE FROM llm_chat_records").Error)
	require.NoError(t, db.Exec("DELETE FROM usage_daily").Error)
	assertSame(t, read(), got, "zero end")
}

// Rows written in +13 and -10, on both sides of the ends of the range: all
// charts and totals have the same ones, before sealing and after. Each row is
// one request of its own user, with one token and a cost of 1.
func TestReaders_SQLiteZones(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	from, to := sealDay, sealDay.AddDate(0, 0, 2)
	user, last := uint(0), time.Time{}
	// Different times in each zone, so that the first and last as text are not
	// the first and last in time.
	for _, z := range []struct {
		zone  *time.Location
		hours []int
	}{
		{time.FixedZone("", 13*3600), []int{-10, -2, 0, 1, 11}},
		{time.FixedZone("", -10*3600), []int{-9, -1, 1, 2, 12}},
	} {
		for _, end := range []time.Time{from, to} {
			for _, h := range z.hours {
				user++
				at := end.Add(time.Duration(h) * time.Hour)
				if at.Before(to) && at.After(last) {
					last = at
				}
				store(t, db, models.LLMChatRecord{AppID: 1, LLMID: 1, UserID: user, ProjectID: ptr(uint(1)), Vendor: "openai", Name: "m", Currency: "USD",
					InteractionType: models.ProxyInteraction, RequestKind: models.DecisionRequest, Choices: 1, TotalTokens: 1, Cost: 10000, TimeStamp: at.In(z.zone)})
			}
		}
	}
	const want = 10 // of 20: three after from and two before to, in both zones

	chart := func(c *analytics.ChartData, err error) (n float64) {
		t.Helper()
		require.NoError(t, err)
		for _, x := range c.Data {
			n += x
		}
		return n
	}
	check := func(what string) {
		t.Helper()
		totals := map[string]float64{
			"GetChatRecordsPerDay":  chart(analytics.GetChatRecordsPerDay(db, &from, &to)),
			"GetChatRecordsPerUser": chart(analytics.GetChatRecordsPerUser(db, from, to)),
			"GetMostUsedLLMModels":  chart(analytics.GetMostUsedLLMModels(db, from, to, nil)),
			"GetUniqueUsersPerDay":  chart(analytics.GetUniqueUsersPerDay(db, from, to)),
			"GetTokenUsagePerUser":  chart(analytics.GetTokenUsagePerUser(db, from, to, nil)),
			"GetTokenUsagePerApp":   chart(analytics.GetTokenUsagePerApp(db, from, to, nil)),
			"GetTokenUsageForApp":   chart(analytics.GetTokenUsageForApp(db, from, to, 1)),
			"GetAppInteractions":    chart(analytics.GetAppInteractionsOverTime(db, from, to, 1)),
			"GetModelUsage":         chart(analytics.GetModelUsage(db, from, to, "m")),
			"GetVendorUsage":        chart(analytics.GetVendorUsage(db, from, to, "openai", nil)),
		}
		costs, err := analytics.GetCostAnalysis(db, from, to, nil)
		require.NoError(t, err)
		totals["GetCostAnalysis"] = chart(costs["USD"], nil)
		usage, err := analytics.GetUsage(db, from, to, "", nil, nil, nil, "")
		require.NoError(t, err)
		totals["GetUsage"] = chart(&analytics.ChartData{Data: usage.Datasets[0].Data}, nil)
		usage, err = analytics.GetTokenUsageAndCostForApp(db, from, to, 1)
		require.NoError(t, err)
		totals["GetTokenUsageAndCostForApp"] = chart(&analytics.ChartData{Data: usage.Datasets[1].Data}, nil)

		perModel, err := analytics.GetTotalCostPerVendorAndModel(db, from, to, nil, nil)
		require.NoError(t, err)
		require.Len(t, perModel, 1)
		totals["GetTotalCostPerVendorAndModel"] = perModel[0].TotalCost
		assert.True(t, perModel[0].LastUsed.Equal(last), "%s: model last used %s", what, perModel[0].LastUsed)
		apps, err := analytics.GetAppsForModel(db, from, to, 1, "m", nil)
		require.NoError(t, err)
		require.Len(t, apps, 1)
		totals["GetAppsForModel"] = float64(apps[0].RequestCount)
		assert.True(t, apps[0].LastUsed.Equal(last), "%s: App last used %s", what, apps[0].LastUsed)
		assert.True(t, apps[0].FirstUsed.Equal(from), "%s: App first used %s", what, apps[0].FirstUsed)
		inclusive := to.AddDate(0, 0, -1)
		budgets, err := analytics.GetBudgetUsage(db, &from, &inclusive, nil)
		require.NoError(t, err)
		require.Len(t, budgets, 2)
		totals["GetBudgetUsage, LLM"], totals["GetBudgetUsage, App"] = budgets[0].TotalCost, float64(budgets[1].TotalTokens)
		decisions, err := analytics.GetDecisionUsage(db, from, to, nil, nil)
		require.NoError(t, err)
		totals["GetDecisionUsage"] = float64(decisions.Totals.Requests)
		tiers, err := analytics.GetServiceTierUsage(db, from, to, nil, nil, nil)
		require.NoError(t, err)
		totals["GetServiceTierUsage"] = float64(tiers.ByTier[0].Requests)
		identity, err := analytics.GetIdentityUsage(db, from, to, analytics.IdentityGroupAgent, analytics.IdentityUsageFilter{})
		require.NoError(t, err)
		totals["GetIdentityUsage"] = float64(identity.Rows[0].Requests)
		project, err := projects.ReadProjectUsage(db, 1, projects.Range{Start: from, End: to})
		require.NoError(t, err)
		totals["ReadProjectUsage"] = float64(project.Total.Requests)
		assert.True(t, project.Total.LastActive.Equal(last), "%s: project last active %s", what, project.Total.LastActive)
		csv, err := chargeback(nil, analytics.PeriodMonth, false)(db, from, to)
		require.NoError(t, err)
		assert.Contains(t, csv, ",USD,10,", what)
		for name, got := range totals {
			assert.InDelta(t, want, got, 1e-9, "%s: %s", what, name)
		}
		activity, err := analytics.GetAppActivity(db, []uint{1}, from)
		require.NoError(t, err)
		assert.EqualValues(t, 16, activity[1].Requests, "%s: all since from", what)
		assert.True(t, activity[1].LastAccessAt.Equal(to.Add(12*time.Hour)), "%s: last access %s", what, activity[1].LastAccessAt)
	}
	check("from the records")
	seal(t, sealService(db), from.AddDate(0, 0, -1), from, from.AddDate(0, 0, 1))
	check("sealed")
	deleteSealed(t, db)
	require.EqualValues(t, 6, count(t, db, &models.LLMChatRecord{}))
	check("deleted")
}

// Usage telemetry counts every token once, whether Studio restarts or not.
func TestTokenTotals_AfterPurgeAndRestart_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		readersFixture(t, db)
		running := models.NewTokenTotals()
		want, wantByType, err := running.Read(db)
		require.NoError(t, err)
		require.NotZero(t, want)
		check := func(what string) {
			t.Helper()
			for name, totals := range map[string]*models.TokenTotals{"running": running, "restarted": models.NewTokenTotals()} {
				for range 2 {
					all, byType, err := totals.Read(db)
					require.NoError(t, err)
					assert.Equal(t, want, all, "%s, %s", what, name)
					assert.Equal(t, wantByType, byType, "%s, %s", what, name)
				}
			}
		}
		add := func(r models.LLMChatRecord) {
			t.Helper()
			store(t, db, r)
			want += int64(r.TotalTokens)
			wantByType[r.InteractionType] += int64(r.TotalTokens)
		}
		s := sealService(db)
		seal(t, s, sealDay.AddDate(0, 0, -1), sealDay, sealDay.AddDate(0, 0, 1))
		check("sealed")
		deleteSealed(t, db)
		check("deleted")
		add(record(sealDay.AddDate(0, 0, 4)))
		check("a new one")
		add(record(sealDay))
		moved, err := s.addLateNow(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 1, moved)
		assert.Equal(t, want, func() int64 { all, _, err := models.NewTokenTotals().Read(db); require.NoError(t, err); return all }(), "a late one, restarted")
	})
}
