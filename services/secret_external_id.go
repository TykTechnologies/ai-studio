package services

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// secretSpec is a secret's operator-owned attributes: its name and its
// value. The value is compared by a digest of its plaintext, so the view
// Apply compares never holds the value itself (values are AES-GCM with a
// random salt: the ciphertexts of one value differ).
type secretSpec struct {
	VarName     string `json:"var_name"`
	ValueDigest string `json:"value_digest"`
}

func secretSpecOf(s *secrets.Secret) secretSpec {
	sum := sha256.Sum256([]byte(s.Value))
	return secretSpec{VarName: s.VarName, ValueDigest: hex.EncodeToString(sum[:])}
}

// SecretApplyAdapter wires secrets to Apply (PUT
// /secrets/by-external-id/...). Load decrypts the stored value for the
// comparison only; Create and Update are the existing CreateSecret and
// UpdateSecret (name rules, encryption). A no-op writes nothing: the
// ciphertext and updated_at stay as they are. The adapter emits no events:
// the API emits the secret.* events, as POST and PATCH do.
//
// The objects Apply returns carry the decrypted value (Load) or the
// ciphertext (Create, Update): callers must answer with a reference
// (secrets.Secret.PreserveReference), never the value.
func (s *Service) SecretApplyAdapter() ApplyAdapter[secrets.Secret] {
	return ApplyAdapter[secrets.Secret]{
		Kind: ExternalKindSecret,
		Load: func(db *gorm.DB, id uint) (*secrets.Secret, error) {
			// preserveRef false: decrypted, so the digest compares plaintext.
			const preserveRef = false
			return secrets.GetSecretByID(db, id, preserveRef)
		},
		Owned: func(sec *secrets.Secret) any { return secretSpecOf(sec) },
		Create: func(_ *gorm.DB, d *secrets.Secret) (*secrets.Secret, error) {
			created := &secrets.Secret{VarName: d.VarName, Value: d.Value, WorkspaceID: d.WorkspaceID, ExternalRef: d.ExternalRef}
			if err := s.CreateSecret(created); err != nil {
				return nil, err
			}
			return created, nil
		},
		Update: func(_ *gorm.DB, stored, d *secrets.Secret) (*secrets.Secret, error) {
			oldName := stored.VarName
			stored.VarName, stored.Value = d.VarName, d.Value
			if d.ManagedBy != "" {
				stored.ManagedBy = d.ManagedBy
			}
			if err := s.UpdateSecret(stored, oldName, stored.WorkspaceID, true); err != nil {
				return nil, err
			}
			return stored, nil
		},
	}
}
