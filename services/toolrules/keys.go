// Package toolrules is Studio's side of the tool rules of coding agents
// (Enterprise, TAS-109): it signs the rules that apply to a client, and stores
// what they decided on the developer's machine. Package
// pkg/agentpolicy/toolrule is what both sides share.
package toolrules

import (
	"crypto/ed25519"
	"errors"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

var (
	ErrNextKeyExists = errors.New("there is already a next signing key; activate it first")
	ErrKeyNotFound   = errors.New("no such signing key")
	ErrKeyActivated  = errors.New("this signing key was activated already")
)

// KeySet are the signing keys of this Studio.
type KeySet struct {
	// All is in the order in which they were made, and Active the one that
	// signs.
	All    []models.PolicySigningKey
	Active models.PolicySigningKey
	// Public are the keys that clients trust, by id: all of them, so that the
	// next one is known before it signs anything.
	Public map[string]ed25519.PublicKey
}

// Keys returns the signing keys, and makes the first one when there is none.
func Keys(db *gorm.DB) (*KeySet, error) {
	all, err := loadKeys(db)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		now := time.Now().UTC()
		// Another replica's may be first, which then is the one.
		if _, _, err := addKey(db, 1, &now); err != nil {
			return nil, err
		}
		if all, err = loadKeys(db); err != nil {
			return nil, err
		}
	}
	set := &KeySet{All: all, Public: map[string]ed25519.PublicKey{}}
	for _, k := range all {
		public, err := k.Public()
		if err != nil {
			return nil, err
		}
		set.Public[k.ID] = public
		if k.ActivatedAt != nil && (set.Active.ActivatedAt == nil || k.ActivatedAt.After(*set.Active.ActivatedAt)) {
			set.Active = k
		}
	}
	if set.Active.ID == "" {
		return nil, errors.New("no signing key of the tool rules is active")
	}
	return set, nil
}

func loadKeys(db *gorm.DB) ([]models.PolicySigningKey, error) {
	var keys []models.PolicySigningKey
	return keys, db.Order("created_at, id").Find(&keys).Error
}

// addKey stores a new key as number n, unless there is one with that number.
// The number makes replicas that do so at the same time agree on one.
func addKey(db *gorm.DB, n int, activated *time.Time) (key *models.PolicySigningKey, added bool, err error) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, false, err
	}
	key = &models.PolicySigningKey{ID: strconv.Itoa(n), CreatedAt: time.Now().UTC(), ActivatedAt: activated}
	if err := key.SetPrivateKey(private); err != nil {
		return nil, false, err
	}
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(key)
	return key, res.RowsAffected > 0, res.Error
}

// CreateNextKey makes the key that will sign after ActivateKey. Machine packs
// and bundles name it from now on.
func CreateNextKey(db *gorm.DB) (*models.PolicySigningKey, error) {
	keys, err := Keys(db)
	if err != nil {
		return nil, err
	}
	for _, k := range keys.All {
		if k.ActivatedAt == nil {
			return nil, ErrNextKeyExists
		}
	}
	key, added, err := addKey(db, len(keys.All)+1, nil)
	if err != nil {
		return nil, err
	}
	if !added {
		return nil, ErrNextKeyExists
	}
	return key, nil
}

// ActivateKey makes the next key the one that signs.
func ActivateKey(db *gorm.DB, id string) (*models.PolicySigningKey, error) {
	keys, err := Keys(db)
	if err != nil {
		return nil, err
	}
	for _, k := range keys.All {
		if k.ID != id {
			continue
		}
		if k.ActivatedAt != nil {
			return nil, ErrKeyActivated
		}
		if _, err := k.PrivateKey(); err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		if last := *keys.Active.ActivatedAt; !now.After(last) { // the other replica's clock is ahead
			now = last.Add(time.Millisecond)
		}
		res := db.Model(&models.PolicySigningKey{}).Where("id = ? AND activated_at IS NULL", id).Update("activated_at", now)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			return nil, ErrKeyActivated
		}
		k.ActivatedAt = &now
		return &k, nil
	}
	return nil, ErrKeyNotFound
}
