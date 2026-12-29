package analytics

import (
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every daily chart puts a row on its UTC day: on Postgres whatever the
// session's time zone, on SQLite whatever zone the row was written in.
func TestUsageCharts_UTCDays_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.ToolCallRecord{}))
		if e == pgtest.Postgres {
			// One connection, so that every query runs in the zone set on it.
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.Exec("SET TIME ZONE 'Pacific/Auckland'").Error)
		}
		assertUTCDays(t, db)
	})
}

func assertUTCDays(t *testing.T, db *gorm.DB) {
	t.Helper()
	const appID, llmID, toolID = 7, 3, 5
	east, west := time.FixedZone("", 13*3600), time.FixedZone("", -10*3600)
	midnight := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	// One row before UTC midnight and two after, each written in another zone.
	for i, at := range []time.Time{
		midnight.Add(-30 * time.Minute).In(east), // 2 October there
		midnight.Add(30 * time.Minute).In(west),  // 1 October there
		midnight.Add(23 * time.Hour).In(east),    // 3 October there
	} {
		require.NoError(t, db.Create(&[]models.LLMChatRecord{
			{AppID: appID, LLMID: llmID, UserID: uint(i + 1), ChatID: "chat", Vendor: "openai", Name: "gpt-4o",
				Currency: "USD", Cost: 10000, TotalTokens: 1, TimeStamp: at},
			{AppID: appID, LLMID: llmID, UserID: uint(i + 1), ChatID: "chat", Vendor: "openai", Name: "gpt-4o",
				Currency: "USD", Cost: 10000, TotalTokens: 1, TimeStamp: at,
				RequestKind: models.DecisionRequest, DecisionQuestions: 1, Choices: 1},
		}).Error)
		require.NoError(t, db.Create(&models.ToolCallRecord{ToolID: toolID, Name: "op", TimeStamp: at}).Error)
	}

	start, end := midnight.AddDate(0, 0, -3), midnight.AddDate(0, 0, 4)
	chart := func(c *ChartData, err error) ([]string, []float64, error) {
		if err != nil {
			return nil, nil, err
		}
		return c.Labels, c.Data, nil
	}
	multi := func(c *models.MultiAxisChartData, err error) ([]string, []float64, error) {
		if err != nil {
			return nil, nil, err
		}
		return c.Labels, c.Datasets[0].Data, nil
	}
	for name, c := range map[string]struct {
		read func() ([]string, []float64, error)
		want []float64
	}{
		"GetChatRecordsPerDay": {func() ([]string, []float64, error) { return chart(GetChatRecordsPerDay(db, &start, &end)) }, []float64{2, 4}},
		"GetToolCallsPerDay":   {func() ([]string, []float64, error) { return chart(GetToolCallsPerDay(db, start, end)) }, []float64{1, 2}},
		"GetCostAnalysis": {func() ([]string, []float64, error) {
			m, err := GetCostAnalysis(db, start, end, nil)
			if err != nil {
				return nil, nil, err
			}
			return chart(m["USD"], nil)
		}, []float64{2, 4}},
		"GetToolOperationsUsageOverTime": {func() ([]string, []float64, error) {
			return multi(GetToolOperationsUsageOverTime(db, toolID, start, end))
		}, []float64{1, 2}},
		"GetUniqueUsersPerDay":       {func() ([]string, []float64, error) { return chart(GetUniqueUsersPerDay(db, start, end)) }, []float64{1, 2}},
		"GetTokenUsageForApp":        {func() ([]string, []float64, error) { return chart(GetTokenUsageForApp(db, start, end, appID)) }, []float64{2, 4}},
		"GetChatInteractionsForChat": {func() ([]string, []float64, error) { return chart(GetChatInteractionsForChat(db, start, end, "chat")) }, []float64{2, 4}},
		"GetAppInteractionsOverTime": {func() ([]string, []float64, error) { return chart(GetAppInteractionsOverTime(db, start, end, appID)) }, []float64{2, 4}},
		"GetModelUsage":              {func() ([]string, []float64, error) { return chart(GetModelUsage(db, start, end, "gpt-4o")) }, []float64{2, 4}},
		"GetVendorUsage":             {func() ([]string, []float64, error) { return chart(GetVendorUsage(db, start, end, "openai", nil)) }, []float64{2, 4}},
		"GetUsage":                   {func() ([]string, []float64, error) { return multi(GetUsage(db, start, end, "", nil, nil, nil, "")) }, []float64{2, 4}},
		"GetTokenUsageAndCostForApp": {func() ([]string, []float64, error) { return multi(GetTokenUsageAndCostForApp(db, start, end, appID)) }, []float64{2, 4}},
		"GetDecisionUsage": {func() ([]string, []float64, error) {
			u, err := GetDecisionUsage(db, start, end, nil, nil)
			if err != nil {
				return nil, nil, err
			}
			var requests []float64
			for _, n := range u.ByDay.Requests {
				requests = append(requests, float64(n))
			}
			return u.ByDay.Labels, requests, nil
		}, []float64{1, 2}},
	} {
		t.Run(name, func(t *testing.T) {
			labels, data, err := c.read()
			require.NoError(t, err)
			assert.Equal(t, []string{dayLabel(db, "2026-10-01"), dayLabel(db, "2026-10-02")}, labels)
			assert.Equal(t, c.want, data)
		})
	}
}

// dayLabel is a chart's label for a day. A Postgres date reaches the label as
// a time.
func dayLabel(db *gorm.DB, day string) string {
	if isPostgres(db) {
		return fmt.Sprintf("%sT00:00:00Z", day)
	}
	return day
}

// A day's range holds that UTC day's rows only, whatever zone SQLite keeps
// their times in.
func TestGetChatRecordsPerDay_OneUTCDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		midnight := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
		end := midnight.AddDate(0, 0, 1)
		for _, offset := range []int{13, -10} {
			require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&models.LLMChatRecord{}).Error)
			for _, h := range []int{-6, -1, 1, 6, 23, 25} {
				at := midnight.Add(time.Duration(h) * time.Hour).In(time.FixedZone("", offset*3600))
				require.NoError(t, db.Create(&models.LLMChatRecord{TimeStamp: at}).Error)
			}
			chart, err := GetChatRecordsPerDay(db, &midnight, &end)
			require.NoError(t, err)
			assert.Equal(t, []string{dayLabel(db, "2026-10-02")}, chart.Labels, "%+d", offset)
			assert.Equal(t, []float64{3}, chart.Data, "%+d", offset)
		}
		for _, r := range [][2]time.Time{{}, {midnight, {}}, {end, midnight}} {
			chart, err := GetChatRecordsPerDay(db, &r[0], &r[1])
			require.NoError(t, err)
			assert.Empty(t, chart.Data, "%s to %s", r[0], r[1])
		}
		empty, err := GetChatRecordsPerDay(db, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, &ChartData{Labels: []string{}, Data: []float64{}}, empty)
	})
}
