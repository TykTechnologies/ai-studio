package models

import "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"

// UsageColumnSQL is the SQL of each column that ReadUsage combines, for a chat
// record and for a summary.
func UsageColumnSQL(db *gorm.DB) map[string][2]string {
	sql := map[string][2]string{}
	for _, c := range usageColumns(db) {
		sql[c.name] = [2]string{c.record, c.summary}
	}
	return sql
}
