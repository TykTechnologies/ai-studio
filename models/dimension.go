package models

import "time"

// DimensionRecordKind is the kind of record a Dimension describes.
type DimensionRecordKind string

const (
	DimensionOnChatRecord DimensionRecordKind = "llm_chat_record" // RecordID is LLMChatRecord.ID
	DimensionOnWorkUnit   DimensionRecordKind = "work_unit"       // RecordID is WorkUnit.ID
)

// DimensionProvenance is how a dimension's value was established. As with
// WorkUnitBinding, an inferred value never replaces an asserted or synced
// one.
type DimensionProvenance string

const (
	DimensionInferred DimensionProvenance = "inferred"
	DimensionAsserted DimensionProvenance = "asserted"
	DimensionSynced   DimensionProvenance = "synced"
)

// Dimension is an open key and value on a record (a cost centre, a matter),
// stamped when the record is written. A record has one value per key.
type Dimension struct {
	ID         uint                `gorm:"primaryKey"`
	RecordKind DimensionRecordKind `gorm:"type:varchar(32);not null;uniqueIndex:idx_dimensions_record_key,priority:1"`
	RecordID   uint                `gorm:"not null;uniqueIndex:idx_dimensions_record_key,priority:2"`
	Key        string              `gorm:"type:varchar(128);not null;uniqueIndex:idx_dimensions_record_key,priority:3;index:idx_dimensions_key_value,priority:1"`
	Value      string              `gorm:"type:varchar(255);not null;index:idx_dimensions_key_value,priority:2"`
	Provenance DimensionProvenance `gorm:"type:varchar(16);not null"`
	CreatedAt  time.Time
}

// TableName pins the table name.
func (Dimension) TableName() string { return "dimensions" }
