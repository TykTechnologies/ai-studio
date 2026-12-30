package models

import "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"

// AnalyticsModels are the tables analytics.Migrate creates: the records the
// analytics recorder writes, including those from edge analytics pulses, so
// a control plane that does not migrate writes them too. They are listed
// here so the schema goldens (and so SchemaVersion) cover them. The agent
// tracing tables (AgentTraceModels) are migrated with them: the hub's pulse
// ingest writes the staging table. Edges never migrate these.
func AnalyticsModels() []interface{} {
	return append([]interface{}{
		&LLMChatRecord{},
		&LLMChatLogEntry{},
		&ToolCallRecord{},
		&ProxyLog{},
		&ComplianceEvent{},
		&MCPCallRecord{},
		// Which edge analytics batches were stored, written with their
		// records so one sent again is not stored twice.
		&EdgeAnalyticsBatch{},
		// The sessions of the records above, extended as they are written.
		&WorkUnit{},
		// What edge batches say about tool definitions and files; an erasure of traces
		// removes their sessions.
		&ToolDefinitionPin{},
		&InstructionFileVersion{},
		&IntegrityAlert{},
		&IntegrityAlertSession{},
		&IntegrityAlertLimit{},
		&IntegrityToolWatch{},
		&GovernanceOutbox{}, // the events about the alerts
		// The repositories the records and sessions name.
		&VCSRepository{},
		&WorkUnitRepository{},
		// What tyk-ai reported for the sessions of records that name none.
		&VCSReport{},
	}, AgentTraceModels()...)
}

// MigrateAnalytics creates or updates the tables of AnalyticsModels, also in a
// database that InitModels does not migrate.
func MigrateAnalytics(db *gorm.DB) error {
	tables := AnalyticsModels()
	if err := prepareIntegrityIndexes(db, tables...); err != nil {
		return err
	}
	return db.AutoMigrate(tables...)
}
