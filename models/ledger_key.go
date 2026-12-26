package models

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ErrLedgerKeyUnusable: the installation's fingerprint key cannot be encrypted
// or decrypted, because TYK_AI_SECRET_KEY is not set or not the one it was
// stored with.
var ErrLedgerKeyUnusable = errors.New("the context ledger's fingerprint key is not usable")

// CurrentLedgerKey returns the fingerprint key in use, and makes the first one
// when there is none. Replicas that do so at the same time get the same key.
func CurrentLedgerKey(db *gorm.DB) (id uint32, secret []byte, err error) {
	var keys []LedgerKey
	if err := db.Order("id DESC").Limit(1).Find(&keys).Error; err != nil {
		return 0, nil, err
	}
	if len(keys) == 0 {
		made := make([]byte, contextledger.KeySize)
		_, _ = rand.Read(made) // never fails
		sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(made))
		if err != nil {
			return 0, nil, fmt.Errorf("%w: %w", ErrLedgerKeyUnusable, err)
		}
		first := LedgerKey{ID: 1, SecretEncrypted: sealed, CreatedAt: time.Now().UTC()}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&first).Error; err != nil {
			return 0, nil, err
		}
		// Another replica's may have been first.
		if err := db.Order("id DESC").Limit(1).Find(&keys).Error; err != nil {
			return 0, nil, err
		}
		if len(keys) == 0 {
			return 0, nil, errors.New("the context ledger's new fingerprint key was not stored")
		}
	}
	if secret, err = keys[0].secret(); err != nil {
		return 0, nil, err
	}
	return uint32(keys[0].ID), secret, nil
}

// LedgerKeys returns the fingerprint keys by id, without those that are not
// usable.
func LedgerKeys(db *gorm.DB) (map[int32]*contextledger.Key, error) {
	var stored []LedgerKey
	if err := db.Find(&stored).Error; err != nil {
		return nil, err
	}
	keys := map[int32]*contextledger.Key{}
	for _, k := range stored {
		if secret, err := k.secret(); err == nil {
			if key, err := contextledger.NewKey(uint32(k.ID), secret); err == nil {
				keys[k.ID] = key
			}
		}
	}
	return keys, nil
}

func (k *LedgerKey) secret() ([]byte, error) {
	secret, err := base64.StdEncoding.DecodeString(secrets.DecryptValue(k.SecretEncrypted))
	if err != nil || len(secret) != contextledger.KeySize {
		return nil, ErrLedgerKeyUnusable // DecryptValue has logged why
	}
	return secret, nil
}
