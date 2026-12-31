package models

import (
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// IntegrityToolWatch says whether changes of one tool's definition open alerts,
// for one agent type in one namespace. Without a row it is WatchedByDefault. A
// definition that hides something has an alert in any case, and versions are
// stored in any case.
type IntegrityToolWatch struct {
	Namespace string    `json:"namespace" gorm:"primaryKey;size:255"`
	AgentType string    `json:"agent_type" gorm:"primaryKey;size:64"`
	Server    string    `json:"server" gorm:"primaryKey;size:255"` // as in ToolDefinitionPin, and so is Tool
	Tool      string    `json:"tool" gorm:"primaryKey;size:255"`
	Watched   bool      `json:"watched" gorm:"not null"`
	ChangedBy uint      `json:"changed_by" gorm:"not null"` // User.ID
	ChangedAt time.Time `json:"changed_at" gorm:"not null"`
}

// TableName pins the table name.
func (IntegrityToolWatch) TableName() string { return "integrity_tool_watches" }

// ownTool is a tool that a client has itself, of no MCP server.
type ownTool struct{ agentType, tool string }

// varyingTools are the own tools that clients describe differently from request
// to request, as recorded (testdata/agent_tracing/harness, instructions.jsonl).
// The names of an MCP server's tools in this client are always split into server
// and tool, so none can be taken for one of these.
var varyingTools = map[ownTool]bool{
	{agentident.Codex, "functions/exec"}: true, // another text for a sub-agent
}

// WatchedByDefault reports whether changes of a tool's definition open alerts
// when no administrator said so.
func WatchedByDefault(agentType, server, tool string) bool {
	return server != "" || !varyingTools[ownTool{agentType, tool}]
}

// watchKey is what an IntegrityToolWatch is for.
type watchKey struct{ namespace, agentType, server, tool string }

func watchKeyOf(p *ToolDefinitionPin) watchKey {
	return watchKey{p.Namespace, p.AgentType, p.Server, p.Tool}
}

// SetIntegrityToolWatch says whether changes of the tool that a version is of
// open alerts from now on. It returns the row, and whether that is a change: if
// not, the row is as it was, with ChangedBy 0 for a default.
func SetIntegrityToolWatch(db *gorm.DB, versionID uint, watched bool, by uint, now time.Time) (w IntegrityToolWatch, changed bool, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		var p ToolDefinitionPin
		if err := tx.Take(&p, versionID).Error; err != nil {
			return err
		}
		w = IntegrityToolWatch{Namespace: p.Namespace, AgentType: p.AgentType, Server: p.Server, Tool: p.Tool,
			Watched: WatchedByDefault(p.AgentType, p.Server, p.Tool)}
		key := tx.Where("namespace = ? AND agent_type = ? AND server = ? AND tool = ?", p.Namespace, p.AgentType, p.Server, p.Tool).Session(&gorm.Session{})
		var rows []IntegrityToolWatch
		if err := key.Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			w = rows[0]
		}
		if w.Watched == watched {
			return nil
		}
		w.Watched, w.ChangedBy, w.ChangedAt = watched, by, now.UTC()
		// Of administrators who do the same at once, only the first one changes it.
		res := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "namespace"}, {Name: "agent_type"}, {Name: "server"}, {Name: "tool"}},
			DoUpdates: clause.AssignmentColumns([]string{"watched", "changed_by", "changed_at"}),
			Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "integrity_tool_watches.watched <> excluded.watched"}}},
		}).Create(&w)
		if changed = res.RowsAffected > 0; changed || res.Error != nil {
			return res.Error
		}
		w = IntegrityToolWatch{}
		return key.Take(&w).Error
	})
	return w, changed && err == nil, err
}

// notWatched are the tools of pins that are not watched.
func notWatched(tx *gorm.DB, pins []*seenPin) (map[watchKey]bool, error) {
	out := map[watchKey]bool{}
	for batch := range slices.Chunk(pins, integrityBatch) {
		tools := make([]watchKey, len(batch))
		for i, p := range batch {
			tools[i] = watchKeyOf(&p.ToolDefinitionPin)
		}
		watches, err := toolWatches(tx, tools)
		if err != nil {
			return nil, err
		}
		for k, w := range watches {
			out[k] = !w.Watched
		}
	}
	return out, nil
}
