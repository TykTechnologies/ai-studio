package toolrules

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Values of Filter.Gap that are not a gap.
const (
	GapAny  = "any"
	GapNone = "none"
)

// Filter selects decisions from From until before To. On Postgres the two say
// which partitions are read. Any other zero field selects all.
type Filter struct {
	From, To  time.Time
	UserID    uint
	AgentType string
	SessionID string
	PackID    string
	RuleID    string
	// Outcome "" is the decisions without one.
	Outcome *string
	// Gap is GapAny, GapNone or one gap.
	Gap string
}

// Cursor is the last decision of a page.
type Cursor struct {
	DecidedAt time.Time
	ID        string
}

func (c *Cursor) String() string {
	return strconv.FormatInt(c.DecidedAt.UnixMicro(), 10) + "." + c.ID
}

// lastMicros is a time that every database can compare with.
var lastMicros = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC).UnixMicro()

// ParseCursor reads what Cursor.String wrote.
func ParseCursor(s string) (*Cursor, error) {
	micros, id, _ := strings.Cut(s, ".")
	at, err := strconv.ParseInt(micros, 10, 64)
	if err != nil || at < 0 || at > lastMicros || !idPattern.MatchString(id) {
		return nil, errors.New("not a cursor")
	}
	return &Cursor{DecidedAt: time.UnixMicro(at).UTC(), ID: id}, nil
}

func (f Filter) byRule() bool { return f.PackID != "" || f.RuleID != "" }

// List returns up to limit decisions that match f, the newest first, from the
// one after after on. The cursor is nil on the last page.
func List(db *gorm.DB, f Filter, after *Cursor, limit int) ([]models.ToolDecision, *Cursor, error) {
	rows := []models.ToolDecision{}
	find := func(db *gorm.DB) error { return list(db, f, after, limit+1).Find(&rows).Error }
	var err error
	if f.byRule() && db.Dialector.Name() == "postgres" {
		err = db.Transaction(func(tx *gorm.DB) error {
			// A plan for any rule may read the newest decisions until a page is
			// full, which for a rule that never matched is all of them. With the
			// rule's name Postgres sees that models.ToolDecisionRuleIndex is better.
			if err := tx.Exec("SET LOCAL plan_cache_mode = force_custom_plan").Error; err != nil {
				return err
			}
			return find(tx)
		})
	} else {
		err = find(db)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(rows) <= limit {
		return rows, nil, nil
	}
	rows = rows[:limit]
	last := rows[limit-1]
	return rows, &Cursor{DecidedAt: last.DecidedAt.UTC(), ID: last.DecisionID}, nil
}

func list(db *gorm.DB, f Filter, after *Cursor, limit int) *gorm.DB {
	q := db.Where("decided_at >= ? AND decided_at < ?", f.From.UTC(), f.To.UTC())
	if after != nil {
		// The first condition alone says which partitions are left.
		q = q.Where("decided_at <= ? AND (decided_at < ? OR decision_id < ?)", after.DecidedAt, after.DecidedAt, after.ID)
	}
	if f.UserID != 0 {
		q = q.Where("user_id = ?", f.UserID)
	}
	for _, c := range []struct{ column, value string }{{"agent_type", f.AgentType}, {"session_id", f.SessionID}, {"pack_id", f.PackID}, {"rule_id", f.RuleID}} {
		if c.value != "" {
			q = q.Where(c.column+" = ?", c.value)
		}
	}
	if f.byRule() {
		// For models.ToolDecisionRuleIndex. A decision with a rule has a pack.
		q = q.Where("pack_id <> ''")
	}
	if f.Outcome != nil {
		q = q.Where("outcome = ?", *f.Outcome)
	}
	switch f.Gap {
	case "":
	case GapAny:
		q = q.Where("gap <> ''")
	case GapNone:
		q = q.Where("gap = ''")
	default:
		q = q.Where("gap = ?", f.Gap)
	}
	return q.Order("decided_at DESC, decision_id DESC").Limit(limit)
}
