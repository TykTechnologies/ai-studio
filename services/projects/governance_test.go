package projects_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForecast(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0) // 31 days
	assert.Nil(t, projects.Forecast(10, start, end, start.Add(47*time.Hour)), "hidden before 48 h")
	f := projects.Forecast(10, start, end, start.Add(48*time.Hour))
	require.NotNil(t, f)
	assert.InDelta(t, 10/(48.0/(31*24)), *f, 1e-9, "spent / elapsed fraction")
	assert.Nil(t, projects.Forecast(10, start, end, end), "hidden once the period ended")
	assert.Nil(t, projects.Forecast(10, start, start, start.Add(72*time.Hour)), "empty period")
}

func TestShare(t *testing.T) {
	s := projects.Share(map[string]float64{"USD": 1}, map[string]float64{"USD": 4})
	require.NotNil(t, s)
	assert.InDelta(t, 25, *s, 1e-9)
	assert.Nil(t, projects.Share(map[string]float64{"USD": 1}, map[string]float64{"USD": 1, "EUR": 1}), "mixed whole")
	assert.Nil(t, projects.Share(map[string]float64{"EUR": 1}, map[string]float64{"USD": 4}), "other currency")
	assert.Nil(t, projects.Share(map[string]float64{}, map[string]float64{}), "nothing spent")
	z := projects.Share(map[string]float64{}, map[string]float64{"USD": 4})
	require.NotNil(t, z)
	assert.Zero(t, *z)
}

// govSeed is two projects with records in USD and EUR, API and chat, an
// unattributed record and records outside the range.
type govSeed struct {
	r                projects.Range
	p1, p2           uint
	app1, app2, app3 uint
	llm              uint
	userA, userB     uint
	day1, day2       time.Time
}

func seedGovernance(t *testing.T, db *gorm.DB) govSeed {
	t.Helper()
	llm := models.LLM{Name: "GPT"}
	require.NoError(t, db.Create(&llm).Error)
	p1 := models.Project{Name: "Apollo", BudgetCode: "APL-1"}
	require.NoError(t, db.Create(&p1).Error)
	p2 := models.Project{Name: "Gemini", BudgetCode: "GEM-1"}
	require.NoError(t, db.Create(&p2).Error)
	s := govSeed{p1: p1.ID, p2: p2.ID, llm: llm.ID, app1: 101, app2: 102, app3: 103, userA: 11, userB: 12}
	s.day1 = time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	s.day2 = time.Date(2026, 11, 4, 23, 30, 0, 0, time.UTC)
	s.r = projects.Range{Start: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)}
	pid := func(u uint) *uint { return &u }
	recs := []models.LLMChatRecord{
		// Apollo: two Apps, USD, API and chat, two models.
		{ProjectID: pid(p1.ID), AppID: s.app1, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 1_0000, Currency: "USD", InteractionType: models.ProxyInteraction, PromptTokens: 10, ResponseTokens: 5, CacheReadPromptTokens: 2, CacheWritePromptTokens: 1, TotalTokens: 15, TimeStamp: s.day1},
		{ProjectID: pid(p1.ID), AppID: s.app1, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 2_0000, Currency: "", InteractionType: models.ProxyInteraction, PromptTokens: 20, ResponseTokens: 10, TotalTokens: 30, TimeStamp: s.day2},
		{ProjectID: pid(p1.ID), AppID: s.app2, UserID: s.userB, LLMID: llm.ID, Name: "gpt-4o-mini", Cost: 5000, Currency: "usd", InteractionType: models.ChatInteraction, PromptTokens: 4, ResponseTokens: 4, TotalTokens: 8, TimeStamp: s.day2},
		// Gemini: EUR.
		{ProjectID: pid(p2.ID), AppID: s.app3, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 3_0000, Currency: "EUR", InteractionType: models.ProxyInteraction, TotalTokens: 7, TimeStamp: s.day1},
		// Unattributed, USD.
		{AppID: 200, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 4_0000, Currency: "USD", InteractionType: models.ProxyInteraction, TotalTokens: 3, TimeStamp: s.day1},
		// Outside the range.
		{ProjectID: pid(p1.ID), AppID: s.app1, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 100_0000, Currency: "USD", InteractionType: models.ProxyInteraction, TimeStamp: s.r.End},
		{ProjectID: pid(p1.ID), AppID: s.app1, UserID: s.userA, LLMID: llm.ID, Name: "gpt-4o", Cost: 100_0000, Currency: "USD", InteractionType: models.ProxyInteraction, TimeStamp: s.r.Start.Add(-time.Second)},
	}
	require.NoError(t, db.Create(&recs).Error)
	return s
}

// The range queries return exact figures on SQLite and Postgres, and
// projects + unattributed reconcile with the total.
func TestGovernanceQueries_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := seedGovernance(t, db)
		all := s.r
		all.AllProjects = true

		by, err := projects.RangeUsageByProject(db, all)
		require.NoError(t, err)
		require.Len(t, by, 2)
		a := by[s.p1]
		assert.Equal(t, map[string]float64{"USD": 3.5}, a.Spent)
		assert.Equal(t, map[string]float64{"USD": 3}, a.APISpent)
		assert.Equal(t, map[string]float64{"USD": 0.5}, a.ChatSpent)
		assert.Equal(t, int64(3), a.Requests)
		assert.Equal(t, int64(34), a.PromptTokens)
		assert.Equal(t, int64(19), a.ResponseTokens)
		assert.Equal(t, int64(2), a.CacheReadTokens)
		assert.Equal(t, int64(1), a.CacheWriteTokens)
		assert.Equal(t, int64(53), a.TotalTokens)
		require.NotNil(t, a.LastActive)
		assert.True(t, a.LastActive.Equal(s.day2), "last active %v", a.LastActive)
		assert.Equal(t, map[string]float64{"EUR": 3}, by[s.p2].Spent)

		scoped := s.r
		scoped.ProjectIDs = []uint{s.p2}
		only, err := projects.RangeUsageByProject(db, scoped)
		require.NoError(t, err)
		require.Len(t, only, 1, "only the projects in scope")
		none, err := projects.RangeUsageByProject(db, s.r)
		require.NoError(t, err)
		assert.Empty(t, none, "an empty scope covers nothing")

		un, err := projects.UnattributedUsage(db, s.r)
		require.NoError(t, err)
		assert.Equal(t, map[string]float64{"USD": 4}, un.Spent)
		var totals []struct {
			Currency string
			Raw      float64
		}
		require.NoError(t, db.Model(&models.LLMChatRecord{}).
			Select("UPPER(CASE WHEN currency = '' THEN 'USD' ELSE currency END) AS currency, SUM(cost) AS raw").
			Where("time_stamp >= ? AND time_stamp < ?", s.r.Start, s.r.End).
			Group("UPPER(CASE WHEN currency = '' THEN 'USD' ELSE currency END)").Scan(&totals).Error)
		total := struct{ Spent map[string]float64 }{Spent: map[string]float64{}}
		for _, x := range totals {
			total.Spent[x.Currency] = x.Raw / 10000
		}
		sum := map[string]float64{}
		for _, u := range by {
			for c, v := range u.Spent {
				sum[c] += v
			}
		}
		for c, v := range un.Spent {
			sum[c] += v
		}
		assert.Equal(t, total.Spent, sum, "projects + unattributed = total")
		assert.Equal(t, map[string]float64{"USD": 7.5, "EUR": 3}, total.Spent)

		daily, err := projects.DailyByProject(db, all)
		require.NoError(t, err)
		d := daily[s.p1]
		require.Len(t, d, 7, "every day of the range")
		assert.Equal(t, "2026-11-01", d[0].Date)
		assert.Equal(t, map[string]float64{"USD": 1}, d[2].Spent)
		assert.Equal(t, map[string]float64{"USD": 2.5}, d[3].Spent)
		assert.Equal(t, int64(2), d[3].Requests)
		assert.Equal(t, map[string]float64{}, d[4].Spent)

		pu, err := projects.ReadProjectUsage(db, s.p1, s.r)
		require.NoError(t, err)
		assert.Equal(t, a.Spent, pu.Total.Spent)
		assert.Equal(t, map[string]float64{"USD": 3}, pu.ByApp[s.app1].Spent)
		require.Len(t, pu.ByModel, 2)
		assert.Equal(t, "gpt-4o", pu.ByModel[0].Model, "by spend")
		assert.Equal(t, "GPT", pu.ByModel[0].LLMName)
		assert.Equal(t, map[string]float64{"USD": 1.5}, pu.ByModel[0].AvgCostPerRequest)
		stacks := pu.ModelStacks(s.r)
		require.Len(t, stacks, 2)
		assert.Equal(t, "GPT: gpt-4o", stacks[0].Label)
		members := pu.AppStacks(s.r, map[uint]string{s.app1: "A"}, map[uint]string{s.app1: "11"})
		require.Len(t, members, 2, "the named member, then other")
		assert.Equal(t, "other", members[1].Key)
		assert.Equal(t, map[string]float64{"USD": 0.5}, members[1].Daily[3].Spent)

		au, err := projects.ReadAppUsage(db, s.p1, s.app2, s.r)
		require.NoError(t, err)
		assert.Equal(t, map[string]float64{"USD": 0.5}, au.Total.Spent)

		out, err := projects.OutsideUsage(db, s.userA, s.r)
		require.NoError(t, err)
		assert.Equal(t, map[string]float64{"USD": 4}, out.Spent)
	})
}

func TestReadAccess(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	llm := models.LLM{Name: "GPT", PrivacyScore: 70}
	require.NoError(t, db.Create(&llm).Error)
	p := models.Project{Name: "Apollo", BudgetCode: "APL-1"}
	require.NoError(t, db.Create(&p).Error)
	require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetLLM, AssetID: "1"}).Error)
	require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetMCPServer, AssetID: "9"}).Error)
	chatOnly := models.Tool{Name: "Generative UI", ToolType: models.ToolTypeREST, RESTAccessDisabled: true, MCPAccessDisabled: true}
	require.NoError(t, db.Create(&chatOnly).Error)
	require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetTool, AssetID: strconv.FormatUint(uint64(chatOnly.ID), 10)}).Error)
	for i, st := range []string{models.ProjectMemberActive, models.ProjectMemberActive, models.ProjectMemberSuspended} {
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: p.ID, UserID: uint(i + 1), Status: st}).Error)
	}
	rows, err := projects.ReadAccess(db, p.ID)
	require.NoError(t, err)
	require.Len(t, rows, 3)
	for _, r := range rows {
		if r.Type == models.ProjectAssetTool {
			assert.Equal(t, projects.AssetLeftOutChatOnly, r.LeftOut)
			assert.Zero(t, r.Members, "no member App holds a chat-only tool")
			continue
		}
		assert.Equal(t, int64(2), r.Members, "active members")
		assert.False(t, r.Since.IsZero())
		if r.Type == models.ProjectAssetLLM {
			require.NotNil(t, r.PrivacyScore)
			assert.Equal(t, 70, *r.PrivacyScore)
			assert.Equal(t, "GPT", r.Name)
		} else {
			assert.Nil(t, r.PrivacyScore)
		}
	}
}

// A project's daily spend is on its UTC day: on Postgres whatever the
// session's time zone, on SQLite whatever zone the row was written in.
func TestDailyByProject_UTCDays_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		if e == pgtest.Postgres {
			// One connection, so that every query runs in the zone set on it.
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.Exec("SET TIME ZONE 'Pacific/Auckland'").Error)
		}
		id := uint(1)
		midnight := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
		require.NoError(t, db.Create(&[]models.LLMChatRecord{
			{ProjectID: &id, Cost: 1_0000, Currency: "USD", TimeStamp: midnight.Add(-30 * time.Minute).In(time.FixedZone("", 13*3600))},
			{ProjectID: &id, Cost: 2_0000, Currency: "USD", TimeStamp: midnight.Add(30 * time.Minute).In(time.FixedZone("", -10*3600))},
		}).Error)
		daily, err := projects.DailyByProject(db, projects.Range{
			Start: midnight.AddDate(0, 0, -2), End: midnight.AddDate(0, 0, 2), AllProjects: true})
		require.NoError(t, err)
		d := daily[id]
		require.Len(t, d, 4)
		assert.Equal(t, map[string]float64{"USD": 1}, d[1].Spent, d[1].Date)
		assert.Equal(t, map[string]float64{"USD": 2}, d[2].Spent, d[2].Date)
	})
}
