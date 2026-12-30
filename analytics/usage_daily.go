package analytics

import (
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// readUsage is models.ReadUsage for a report with a start and an end. There a
// zero end is a date like any other, before every record, not an open side.
func readUsage(db *gorm.DB, start, end time.Time) (models.UsageRows, error) {
	src, err := models.ReadUsage(db, start, end)
	if err == nil && !start.Before(end) {
		src.Query = src.Query.Where("1 = 0").Session(&gorm.Session{})
	}
	return src, err
}

// SummariseUsage sums the chat records that q selects, per UTC day and
// dimensions. The parts of the cost are at today's prices
// (costBreakdownSQL). q's conditions name columns with their table: it also
// joins the prices.
func SummariseUsage(q *gorm.DB) ([]models.UsageDaily, error) {
	day := models.UTCDaySQL(q)
	columns := []string{
		day + " AS utc_day",
		models.EarliestSQL(q, "llm_chat_records.time_stamp") + " AS first",
		models.LatestSQL(q, "llm_chat_records.time_stamp") + " AS last",
		costBreakdownSQL(false),
	}
	group := []string{day}
	for _, dimension := range models.UsageDimensionColumns {
		columns = append(columns, "llm_chat_records."+dimension)
		group = append(group, "llm_chat_records."+dimension)
	}
	for _, sum := range models.UsageSums {
		if sum.Record != "" {
			columns = append(columns, "SUM(COALESCE("+sum.Record+", 0)) AS "+sum.Column)
		}
	}
	var rows []struct {
		models.UsageDaily
		UTCDay ScanTime
		First  ScanTime
		Last   ScanTime
	}
	err := joinPrices(q.Model(&models.LLMChatRecord{})).
		Select(strings.Join(columns, ", ")).
		Group(strings.Join(group, ", ")).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]models.UsageDaily, len(rows))
	for i := range rows {
		out[i] = rows[i].UsageDaily
		out[i].Day = models.UTCDay(rows[i].UTCDay.Time)
		out[i].DimensionHash = out[i].Hash()
		out[i].FirstAt, out[i].LastAt = rows[i].First.Time, rows[i].Last.Time
	}
	return out, nil
}
