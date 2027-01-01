package models

import (
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// IntegrityToolWatch says whether changes of one tool's definition open alerts,
// for one agent type in one namespace. Without a row they do. A definition
// that hides something has an alert in any case, and versions are stored in any
// case.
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

// watchKey is what an IntegrityToolWatch is for.
type watchKey struct{ namespace, agentType, server, tool string }

func watchKeyOf(p *ToolDefinitionPin) watchKey {
	return watchKey{p.Namespace, p.AgentType, p.Server, p.Tool}
}

// SetIntegrityToolWatch says whether changes of the tool that a version is of
// open alerts from now on. It returns what was so before and what is now, with
// ChangedBy 0 for a tool that nobody changed. Without a change both are the same.
func SetIntegrityToolWatch(db *gorm.DB, versionID uint, watched bool, by uint, now time.Time) (before, after IntegrityToolWatch, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		var p ToolDefinitionPin
		if err := tx.Take(&p, versionID).Error; err != nil {
			return err
		}
		tool := watchKeyOf(&p)
		watches, err := toolWatches(tx, []watchKey{tool})
		if err != nil {
			return err
		}
		before, after = *watches[tool], *watches[tool]
		if before.Watched == watched {
			return nil
		}
		after.Watched, after.ChangedBy, after.ChangedAt = watched, by, now.UTC()
		// Of administrators who do the same at once, only the first one changes it.
		res := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "namespace"}, {Name: "agent_type"}, {Name: "server"}, {Name: "tool"}},
			DoUpdates: clause.AssignmentColumns([]string{"watched", "changed_by", "changed_at"}),
			Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "integrity_tool_watches.watched <> excluded.watched"}}},
		}).Create(&after)
		if res.Error != nil || res.RowsAffected > 0 {
			return res.Error
		}
		if watches, err = toolWatches(tx, []watchKey{tool}); err != nil {
			return err
		}
		before, after = *watches[tool], *watches[tool]
		return nil
	})
	return before, after, err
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
