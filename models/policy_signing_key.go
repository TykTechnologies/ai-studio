package models

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"
)

// ErrPolicySigningKeyUnusable: a stored signing key cannot be read, because
// TYK_AI_SECRET_KEY is not set or not the one it was stored with.
var ErrPolicySigningKeyUnusable = errors.New("the tool rules signing key is not usable")

// PolicySigningKey is an Ed25519 key that signs the tool rule bundles agents
// download (Enterprise, TAS-109). The one activated last signs; clients trust
// all of them.
type PolicySigningKey struct {
	ID        string `json:"id" gorm:"primaryKey;size:64"`         // the key id in a signed bundle
	PublicKey string `json:"public_key" gorm:"type:text;not null"` // base64
	// PrivateKeyEncrypted is encrypted like other secrets and never returned
	// by an API. Set it with SetPrivateKey; the database refuses it in clear.
	PrivateKeyEncrypted string    `json:"-" gorm:"type:text;not null;check:chk_policy_signing_keys_encrypted,private_key_encrypted LIKE '$ENC/%'"`
	CreatedAt           time.Time `json:"created_at" gorm:"not null"`
	// ActivatedAt is NULL for the next key: clients are told of it before it
	// signs anything.
	ActivatedAt *time.Time `json:"activated_at,omitempty"`
}

// TableName pins the table name.
func (PolicySigningKey) TableName() string { return "policy_signing_keys" }

// SetPrivateKey sets both keys. It fails when the private one cannot be
// encrypted.
func (k *PolicySigningKey) SetPrivateKey(private ed25519.PrivateKey) error {
	if len(private) != ed25519.PrivateKeySize {
		return errors.New("not an Ed25519 private key")
	}
	// From the seed, which is all that is stored.
	public := ed25519.NewKeyFromSeed(private.Seed()).Public().(ed25519.PublicKey)
	sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(private.Seed()))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPolicySigningKeyUnusable, err)
	}
	k.PublicKey, k.PrivateKeyEncrypted = base64.StdEncoding.EncodeToString(public), sealed
	return nil
}

// PrivateKey returns the decrypted private key.
func (k *PolicySigningKey) PrivateKey() (ed25519.PrivateKey, error) {
	if !strings.HasPrefix(k.PrivateKeyEncrypted, encryptedPrefix) {
		return nil, ErrPolicySigningKeyUnusable
	}
	value := secrets.DecryptValue(k.PrivateKeyEncrypted)
	if value == secrets.RefusedCredential {
		return nil, ErrPolicySigningKeyUnusable // DecryptValue has logged why
	}
	seed, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, ErrPolicySigningKeyUnusable
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Public returns the public key.
func (k *PolicySigningKey) Public() (ed25519.PublicKey, error) {
	public, err := base64.StdEncoding.DecodeString(k.PublicKey)
	if err != nil || len(public) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: key %s has no valid public key", ErrPolicySigningKeyUnusable, k.ID)
	}
	return public, nil
}
