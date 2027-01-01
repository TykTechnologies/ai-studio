package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrVendorKeyUnusable: a connector's API key cannot be encrypted or read,
// because TYK_AI_SECRET_KEY is not set or not the one it was stored with.
var ErrVendorKeyUnusable = errors.New("the vendor API key is not usable")

// Usage and cost as the vendors of coding agents report them (Enterprise,
// TAS-112 and TAS-116). None of it enters llm_chat_records, budgets or spend
// anomalies. Amounts are whole nano units (1e-9) of their currency, which is
// never converted.

// VendorConnector reads one vendor account's usage API.
type VendorConnector struct {
	ID     uint   `json:"id" gorm:"primaryKey"`
	Vendor string `json:"vendor" gorm:"size:32;not null"`
	Name   string `json:"name" gorm:"size:255;not null"`
	// APIKeyEncrypted is encrypted like other secrets and never returned by an
	// API. Set it with SetAPIKey; the database refuses it in clear.
	APIKeyEncrypted string `json:"-" gorm:"type:text;not null;check:chk_vendor_connectors_encrypted,api_key_encrypted LIKE '$ENC/%'"`
	// Config are the vendor's other settings, such as an organisation. No
	// credentials.
	Config JSONMap `json:"config" gorm:"type:json"`
	Paused bool    `json:"paused" gorm:"not null;default:false"`
	// ImportedThrough is the last day that was imported, NULL before the first.
	ImportedThrough *time.Time `json:"imported_through,omitempty" gorm:"type:date"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastError       string     `json:"last_error" gorm:"type:text;not null;default:''"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// TableName pins the table name.
func (VendorConnector) TableName() string { return "vendor_connectors" }

// SetAPIKey sets the key. It fails when the key cannot be encrypted.
func (c *VendorConnector) SetAPIKey(key string) error {
	if key == "" || key == CredentialRedacted {
		return errors.New("no API key given")
	}
	sealed, err := secrets.EncryptValue(key)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrVendorKeyUnusable, err)
	}
	c.APIKeyEncrypted = sealed
	return nil
}

// APIKey returns the decrypted key.
func (c *VendorConnector) APIKey() (string, error) {
	if !strings.HasPrefix(c.APIKeyEncrypted, encryptedPrefix) {
		return "", ErrVendorKeyUnusable
	}
	key := secrets.DecryptValue(c.APIKeyEncrypted)
	if key == secrets.RefusedCredential {
		return "", ErrVendorKeyUnusable // DecryptValue has logged why
	}
	return key, nil
}

// SyncSecretReferences records the secret that the key refers to, if any. For a
// key that cannot be read, what is recorded stays.
func (c *VendorConnector) SyncSecretReferences(tx *gorm.DB) error {
	key, err := c.APIKey()
	if err != nil {
		return nil
	}
	return syncSecretReferences(tx, SecretRefObjectVendorConnector, c.ID, c.Name, []string{key})
}

// ClearSecretReferences is for a connector that is deleted.
func (c *VendorConnector) ClearSecretReferences(tx *gorm.DB) error {
	return clearSecretReferences(tx, SecretRefObjectVendorConnector, c.ID)
}

// Kinds of VendorUsageDay.Actor.
const (
	VendorActorUser   = "user"    // an email address or login, stored in lower case; the vendor's id without one
	VendorActorAPIKey = "api_key" // the vendor's name or id of a key, never the key
	// The vendor's ids of other identities.
	VendorActorServiceAccount = "service_account"
	VendorActorFederated      = "federated"    // signed in with a cloud's or another provider's identity
	VendorActorUnattributed   = "unattributed" // the vendor does not say who; Actor is empty
)

// Products of VendorUsageDay rows that are a user's part of what the vendor bills,
// not something the user did.
const (
	VendorProductCopilotSeats   = "copilot_seats"
	VendorProductCopilotCredits = "copilot_credits"
)

// VendorCostProducts are those products. What asks who used a vendor has to leave
// them out: a seat costs without any use too.
var VendorCostProducts = []string{VendorProductCopilotSeats, VendorProductCopilotCredits}

// VendorUsageDay is what one user or key did with a product on one UTC day. A
// vendor corrects earlier days, so a later import replaces the row.
type VendorUsageDay struct {
	ID          uint      `json:"id" gorm:"primaryKey"`
	ConnectorID uint      `json:"connector_id" gorm:"not null;uniqueIndex:idx_vendor_usage_days_key,priority:1"`
	Vendor      string    `json:"vendor" gorm:"size:32;not null;index:idx_vendor_usage_days_actor,priority:1"`
	Product     string    `json:"product" gorm:"size:64;not null;uniqueIndex:idx_vendor_usage_days_key,priority:3"`
	Day         time.Time `json:"day" gorm:"type:date;not null;uniqueIndex:idx_vendor_usage_days_key,priority:2;index:idx_vendor_usage_days_actor,priority:3;index:idx_vendor_usage_days_day"`
	ActorType   string    `json:"actor_type" gorm:"size:16;not null;uniqueIndex:idx_vendor_usage_days_key,priority:4"`
	Actor       string    `json:"actor" gorm:"size:255;not null;uniqueIndex:idx_vendor_usage_days_key,priority:5;index:idx_vendor_usage_days_actor,priority:2"`
	Currency    string    `json:"currency" gorm:"size:8;not null;default:'';uniqueIndex:idx_vendor_usage_days_key,priority:6"`

	// NULL is not reported, which is not zero.
	Requests         *int64    `json:"requests,omitempty"`
	InputTokens      *int64    `json:"input_tokens,omitempty"`
	OutputTokens     *int64    `json:"output_tokens,omitempty"`
	CacheReadTokens  *int64    `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64    `json:"cache_write_tokens,omitempty"`
	CostNanos        *int64    `json:"cost_nanos,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (VendorUsageDay) TableName() string { return "vendor_usage_days" }

// VendorIdentity says which Studio user a vendor's user is, for vendors that
// don't report an email address. Actor is the vendor's own id of the user, since a
// user name can pass to someone else.
type VendorIdentity struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	Vendor    string    `json:"vendor" gorm:"size:32;not null;uniqueIndex:idx_vendor_identities_actor,priority:1"`
	Actor     string    `json:"actor" gorm:"size:255;not null;uniqueIndex:idx_vendor_identities_actor,priority:2"`
	UserID    uint      `json:"user_id" gorm:"not null;index"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (VendorIdentity) TableName() string { return "vendor_identities" }

// VendorIdentityImport is what an import of mappings changed, for the audit
// record. It is not a table.
type VendorIdentityImport struct {
	Vendor string
	// Mappings are the changed ones: the Studio user's id by the vendor's id.
	Mappings JSONMap
}

// DeleteUserVendorIdentities deletes the mappings to a user, with the user.
func DeleteUserVendorIdentities(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&VendorIdentity{}).Error
}

// VendorSeatPrice is what an administrator says a vendor's seats cost, from a
// day on until the next row of the vendor.
type VendorSeatPrice struct {
	ID         uint      `json:"id" gorm:"primaryKey"`
	Vendor     string    `json:"vendor" gorm:"size:32;not null;uniqueIndex:idx_vendor_seat_prices_from,priority:1"`
	ValidFrom  time.Time `json:"valid_from" gorm:"type:date;not null;uniqueIndex:idx_vendor_seat_prices_from,priority:2"`
	PriceNanos int64     `json:"price_nanos" gorm:"not null"` // of one seat for a month
	Currency   string    `json:"currency" gorm:"size:8;not null"`
	Seats      int       `json:"seats" gorm:"not null"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (VendorSeatPrice) TableName() string { return "vendor_seat_prices" }

// BypassType is how a BypassFinding was noticed.
type BypassType string

const (
	BypassNotOnGateway     BypassType = "not_on_gateway"    // active at the vendor, absent from the gateway
	BypassUnknownKey       BypassType = "unknown_key"       // a vendor key not seen before
	BypassUnverifiedPolicy BypassType = "unverified_policy" // signed in without a verified managed policy
	BypassOldClient        BypassType = "old_client"        // below the agent type's minimum version
)

// States of a BypassFinding.
const (
	BypassOpen         = "open"
	BypassAcknowledged = "acknowledged"
	// BypassGateway: the Actor is the gateway's own at the vendor, so its use is
	// the gateway's. It opens no finding again, of any type.
	BypassGateway = "gateway"
)

// BypassFinding is a user or key that seems to use a coding agent around the
// gateway or its policy. The vendor's Actor identifies it, whichever user that
// is matched to; only a finding without one is the UserID's.
type BypassFinding struct {
	ID        uint       `json:"id" gorm:"primaryKey"`
	Type      BypassType `json:"type" gorm:"size:32;not null;uniqueIndex:idx_bypass_findings_actor,where:actor <> '',priority:1;uniqueIndex:idx_bypass_findings_user,where:actor = '',priority:1"`
	Vendor    string     `json:"vendor" gorm:"size:32;not null;default:'';uniqueIndex:idx_bypass_findings_actor,where:actor <> '',priority:2;uniqueIndex:idx_bypass_findings_user,where:actor = '',priority:2"`
	Actor     string     `json:"actor" gorm:"size:255;not null;default:'';uniqueIndex:idx_bypass_findings_actor,where:actor <> '',priority:3"` // VendorUsageDay.Actor
	AgentType string     `json:"agent_type" gorm:"size:64;not null;default:'';uniqueIndex:idx_bypass_findings_actor,where:actor <> '',priority:4;uniqueIndex:idx_bypass_findings_user,where:actor = '',priority:3"`
	UserID    uint       `json:"user_id" gorm:"not null;default:0;uniqueIndex:idx_bypass_findings_user,where:actor = '',priority:4;index"` // 0 = not matched
	// Detail is what was seen, comma-separated, as far as it fits: the client's
	// versions, the policy pack that applies to the user, or the features that the
	// vendor reports.
	Detail         string     `json:"detail" gorm:"size:255;not null;default:''"`
	Status         string     `json:"status" gorm:"size:16;not null;default:'open';index:idx_bypass_findings_status,priority:1"`
	FirstSeenAt    time.Time  `json:"first_seen_at" gorm:"not null"`
	LastSeenAt     time.Time  `json:"last_seen_at" gorm:"not null;index:idx_bypass_findings_status,priority:2"`
	AcknowledgedBy uint       `json:"acknowledged_by" gorm:"not null;default:0"` // User.ID
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
}

// TableName pins the table name.
func (BypassFinding) TableName() string { return "bypass_findings" }

// DeleteUserBypassFindings deletes the findings about a user, with the user.
func DeleteUserBypassFindings(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&BypassFinding{}).Error
}
