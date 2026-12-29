package models

import (
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// AgentTypeGoose is the contract id of Block's Goose. It has no sign-in
// client, so it is not in SignInAgentTypes.
const AgentTypeGoose = "goose"

// BuiltinAgentTypes are the agent types EnsureAgentTypes seeds: every one
// with a sign-in client, so each id a token can carry has a catalog row,
// and Goose.
var BuiltinAgentTypes = append(append([]string{}, SignInAgentTypes...), AgentTypeGoose)

// AgentTypeKind is what sort of software an agent type is.
type AgentTypeKind string

// AgentTypeKindCodingAgent is a coding agent (a harness such as Claude Code).
const AgentTypeKindCodingAgent AgentTypeKind = "coding_agent"

// AgentTypeStatus is how an agent type came to be in the catalog.
type AgentTypeStatus string

const (
	AgentTypeStatusBuiltin AgentTypeStatus = "builtin" // seeded by Studio
	AgentTypeStatusCustom  AgentTypeStatus = "custom"  // created by an admin
	// AgentTypeStatusDiscovered was seen in traffic only. It is a sighting
	// and never grants anything.
	AgentTypeStatusDiscovered AgentTypeStatus = "discovered"
)

// AgentTypeDetection is how requests of an agent type are recognised that the
// gateway does not recognise in code (CatalogAgentType.DetectionFixed).
type AgentTypeDetection struct {
	UserAgentPattern string `json:"user_agent_pattern,omitempty"`
}

// CatalogAgentType is an entry of the agent type catalog: a class of agent
// software, such as claude_code. ID is the identity contract's id, in its
// underscore form (authidentity.AgentType.ID); analytics records, sign-in
// bindings and policy assignments refer to it as a plain string.
type CatalogAgentType struct {
	ID     string          `json:"id" gorm:"primaryKey;type:varchar(64)"`
	Kind   AgentTypeKind   `json:"kind" gorm:"type:varchar(32);not null"`
	Name   string          `json:"name" gorm:"type:varchar(255);not null"`
	Status AgentTypeStatus `json:"status" gorm:"type:varchar(16);not null;index"`
	// MinVersion is the lowest version in good standing ("" for any), and
	// BlockedVersions the exact versions that are not.
	MinVersion      string             `json:"min_version" gorm:"type:varchar(64);not null;default:''"`
	BlockedVersions []string           `json:"blocked_versions" gorm:"type:text;serializer:json"`
	Detection       AgentTypeDetection `json:"detection" gorm:"type:text;serializer:json"`
	// DetectionFixed: the gateway recognises the type in code, so Detection
	// cannot be set. It is not stored.
	DetectionFixed bool `json:"detection_fixed" gorm:"-"`
	// FirstSeenAt and LastSeenAt are nil until the type is seen in traffic.
	FirstSeenAt *time.Time `json:"first_seen_at,omitempty"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	// LastSeenVersion is the version the latest call gave, not the highest
	// one seen; "" when no call gave a readable one. Clients report it
	// themselves.
	LastSeenVersion string `json:"last_seen_version" gorm:"type:varchar(64);not null;default:''"`
	// RequestCount is about how many model calls were seen. It is written
	// every few seconds, and what a Studio saw last can be lost when it ends,
	// so it is approximate; usage reports read the chat records.
	RequestCount int64     `json:"request_count" gorm:"not null;default:0"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (CatalogAgentType) TableName() string { return "agent_types" }

// AfterFind sets DetectionFixed.
func (t *CatalogAgentType) AfterFind(*gorm.DB) error {
	t.DetectionFixed = agentident.Detects(t.ID)
	return nil
}

// EnsureAgentTypes seeds the built-in agent types that are missing (runs on
// every start, under the migration lock). An existing row keeps what an admin
// set. If an admin or traffic made it before Studio had the type built in, only
// its status changes.
func EnsureAgentTypes(db *gorm.DB) error {
	rows := make([]CatalogAgentType, 0, len(BuiltinAgentTypes))
	for _, id := range BuiltinAgentTypes {
		name := signInClientNames[id]
		if id == AgentTypeGoose {
			name = "Goose"
		}
		rows = append(rows, CatalogAgentType{ID: id, Kind: AgentTypeKindCodingAgent, Name: name, Status: AgentTypeStatusBuiltin})
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
		return fmt.Errorf("seeding the built-in agent types: %w", err)
	}
	if err := db.Model(&CatalogAgentType{}).Where("id IN ? AND status <> ?", BuiltinAgentTypes, AgentTypeStatusBuiltin).
		UpdateColumn("status", AgentTypeStatusBuiltin).Error; err != nil {
		return fmt.Errorf("making existing agent types built-in: %w", err)
	}
	return nil
}
