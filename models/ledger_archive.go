package models

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// LedgerArchiveName is what the archive is called where secrets list their users.
const LedgerArchiveName = "Context ledger archive"

// LedgerArchive says where the raw context ledger is archived before it
// expires: an S3 bucket, or a store with the same API. Without a bucket there is
// no archive.
type LedgerArchive struct {
	// ID is made when the archive is switched on, and is part of every object's
	// path: installations that share a bucket and a prefix do not take each
	// other's days for their own.
	ID     string `json:"id"`
	Bucket string `json:"bucket"`
	Prefix string `json:"prefix"`
	Region string `json:"region"`
	// Endpoint is the URL of a store that is not AWS, "" for AWS. PathStyle puts
	// the bucket in the path and not in the host name.
	Endpoint  string `json:"endpoint"`
	PathStyle bool   `json:"path_style"`
	// The keys are stored as secret references, never as values.
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
}

// ParseLedgerArchive reads LedgerSettings.Archive. It is nil for none.
func ParseLedgerArchive(stored string) (*LedgerArchive, error) {
	if stored == "" {
		return nil, nil
	}
	var a LedgerArchive
	if err := json.Unmarshal([]byte(stored), &a); err != nil {
		return nil, fmt.Errorf("the stored archive setting cannot be read: %w", err)
	}
	if a.Bucket == "" || a.ID == "" {
		return nil, errors.New("the stored archive setting is incomplete")
	}
	return &a, nil
}

// AfterSave keeps the secret references of the archive current. The row is read
// again, as an update has only the changed columns.
func (s *LedgerSettings) AfterSave(tx *gorm.DB) error {
	if !secretReferenceIndexAvailable(tx) {
		return nil
	}
	return syncLedgerArchiveSecrets(tx.Session(&gorm.Session{NewDB: true}))
}

func syncLedgerArchiveSecrets(db *gorm.DB) error {
	var stored []string
	if err := db.Model(&LedgerSettings{}).Where("id = ?", 1).Pluck("archive", &stored).Error; err != nil {
		return err
	}
	var values []string
	if len(stored) > 0 {
		// One that cannot be read uses no secret either.
		if a, err := ParseLedgerArchive(stored[0]); err == nil && a != nil {
			values = []string{a.AccessKeyID, a.SecretAccessKey}
		}
	}
	return syncSecretReferences(db, SecretRefObjectLedgerArchive, 1, LedgerArchiveName, values)
}
