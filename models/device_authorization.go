package models

import "time"

// Device authorization states (DeviceAuthorization.Status).
const (
	DeviceAuthPending  = "pending"  // waiting for the user
	DeviceAuthApproved = "approved" // approved, not yet redeemed
	DeviceAuthDenied   = "denied"   // the user refused
	DeviceAuthRedeemed = "redeemed" // tokens issued; never again
)

// DeviceAuthorization is one RFC 8628 device authorization request
// (midsommar-clean-znqr.30): the device code the client polls with and the
// user code the user enters, held only as keyed hashes
// (secrets.LookupHash), with the client, the expiry and the state. A row
// moves pending -> approved -> redeemed, or pending -> denied, each step a
// conditional update, so a user code is approved once and a device code
// redeemed once.
type DeviceAuthorization struct {
	ID uint `gorm:"primaryKey"`
	// DeviceCodeHash and UserCodeHash are secrets.LookupHash of the codes.
	DeviceCodeHash string `gorm:"type:varchar(80);uniqueIndex;not null"`
	UserCodeHash   string `gorm:"type:varchar(80);uniqueIndex;not null"`
	ClientID       string `gorm:"type:varchar(255);not null"`
	Scope          string `gorm:"type:varchar(255)"`
	Status         string `gorm:"type:varchar(16);not null;default:'pending'"`
	// IntervalSeconds is the least time between polls; slow_down raises it.
	IntervalSeconds int       `gorm:"not null"`
	ExpiresAt       time.Time `gorm:"not null;index"`
	LastPolledAt    *time.Time
	// UserID and AppID are set when the user approves: who the tokens are
	// for and the App they are bound to.
	UserID *uint
	AppID  *uint `gorm:"column:app_id"`
	// ProjectID is set at approval for a sign-in client (znqr.32): the
	// project the user chose, or the default one. The tokens' agent type and
	// policy are read when they are issued.
	ProjectID *uint `gorm:"column:project_id"`
	CreatedAt time.Time
}

func (DeviceAuthorization) TableName() string { return "device_authorizations" }
