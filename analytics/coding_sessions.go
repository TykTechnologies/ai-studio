package analytics

import (
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// CodingSessionFilter narrows CodingSessions; nil means any. AgentType is an
// id of the agent type catalog. UserID 0 is the sessions without a known user.
type CodingSessionFilter struct {
	AgentType *string
	AppID     *uint
	UserID    *uint
	ProjectID *uint
	SessionID *string // the harness's own id
}

// CodingSessions returns a page of the coding-agent sessions whose first call
// was between startDate and endDate, latest first, and how many there are.
func CodingSessions(db *gorm.DB, startDate, endDate time.Time, f CodingSessionFilter, offset, limit int) ([]models.WorkUnit, int64, error) {
	q := db.Model(&models.WorkUnit{}).
		Where("type = ? AND started_at >= ? AND started_at < ?", models.WorkUnitSession, startDate.UTC(), endDate.UTC())
	if f.AppID != nil {
		q = q.Where("app_id = ?", *f.AppID)
	}
	if f.UserID != nil {
		q = q.Where("user_id = ?", *f.UserID)
	}
	if f.ProjectID != nil {
		q = q.Where("project_id = ?", *f.ProjectID)
	}
	if f.SessionID != nil {
		q = q.Where("external_key = ?", *f.SessionID)
	}
	if f.AgentType != nil {
		ids, err := agentTypeSpellings(q, "agent_type", *f.AgentType)
		if err != nil {
			return nil, 0, err
		}
		q = q.Where("agent_type IN ?", ids)
	}
	var total int64
	units := []models.WorkUnit{}
	q = q.Session(&gorm.Session{})
	if err := q.Count(&total).Error; err != nil || total == 0 {
		return units, 0, err
	}
	err := q.Order("started_at DESC, id DESC").Offset(offset).Limit(limit).Find(&units).Error
	return units, total, err
}

// WhereAgentType narrows q, a query of llm_chat_records or proxy_logs, to the
// calls of one agent type of the catalog. A call keeps the id its client
// declared, so those of acme_bot can say acme-bot. The non-empty condition is
// the one of the index on agent_type_id (models.ChatRecordAgentTypeIndex).
func WhereAgentType(q *gorm.DB, id string) (*gorm.DB, error) {
	ids, err := agentTypeSpellings(q.Session(&gorm.Session{}).
		Where("agent_type_source = ?", authidentity.AgentTypeDeclared), "agent_type_id", id)
	if err != nil {
		return nil, err
	}
	return q.Where("agent_type_id <> '' AND (agent_type_id = ? OR agent_type_source = ? AND agent_type_id IN ?)", id, authidentity.AgentTypeDeclared, ids), nil
}

// agentTypeSpellings returns id and the values of col in q's rows that the
// catalog lists as id (DeclaredAgentTypeID).
func agentTypeSpellings(q *gorm.DB, col, id string) ([]string, error) {
	// '_' in a LIKE pattern is any character, which is what it stands for in a
	// catalog id. It matches more than the spellings of id, on
	// SQLite also in capitals.
	var seen []string
	if err := q.Session(&gorm.Session{}).Where(col+" LIKE ?", "%"+id+"%").Distinct().Pluck(col, &seen).Error; err != nil {
		return nil, err
	}
	seen = slices.DeleteFunc(seen, func(s string) bool { return s == id || DeclaredAgentTypeID(s) != id })
	return append(seen, id), nil
}

// ProxyLogFilter narrows proxy logs to the calls of one agent type of the
// catalog, one source of agent types, and one session by the harness's own id;
// nil means any. VersionFlagged keeps only calls from an agent version the
// catalog does not accept, TypeMismatch only calls whose agent type their
// project does not expect, or that have none.
type ProxyLogFilter struct {
	AgentType       *string
	AgentTypeSource *string
	SessionID       *string
	VersionFlagged  bool
	TypeMismatch    bool
}

// onChatRecord reports whether the filter reads the calls' chat records.
func (f ProxyLogFilter) onChatRecord() bool { return f.VersionFlagged || f.TypeMismatch }

func filterProxyLogs(q *gorm.DB, filters []ProxyLogFilter) (*gorm.DB, error) {
	for _, f := range filters {
		if f.AgentTypeSource != nil {
			q = q.Where("agent_type_source = ?", *f.AgentTypeSource)
		}
		if f.SessionID != nil {
			q = q.Where("session_id = ?", *f.SessionID)
		}
		if f.onChatRecord() {
			// The flags are on the attempt's chat record (proxyLogChatRecords).
			flags := ""
			if f.VersionFlagged {
				flags += " AND f.agent_version_flag <> ''"
			}
			if f.TypeMismatch {
				flags += " AND f.agent_type_mismatch <> ''"
			}
			q = q.Where("proxy_logs.request_id <> '' AND EXISTS (SELECT 1 FROM llm_chat_records f" +
				" WHERE f.request_id = proxy_logs.request_id AND f.llm_id = proxy_logs.llm_id" +
				flags + " AND f.deleted_at IS NULL AND " + models.NotOwnCallSQL("f.") + ")")
		}
		if f.AgentType != nil {
			var err error
			if q, err = WhereAgentType(q, *f.AgentType); err != nil {
				return nil, err
			}
		}
	}
	return q, nil
}
