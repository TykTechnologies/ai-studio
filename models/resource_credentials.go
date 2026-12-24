package models

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Tool auth keys, datasource API keys and connection strings, and embedder
// API keys are encrypted at rest the way LLM keys are (llm_credentials.go): a literal value is stored
// as secrets.EncryptValue output ($ENC/), references ($SECRET/, $ENV/) and
// the redaction placeholder as written. BeforeSave encrypts, AfterSave and
// AfterFind decrypt, so every reader sees plaintext; a value that does not
// decrypt reads as secrets.RefusedCredential. The LLM ciphertext cache
// (llmCiphers) is shared, by table-qualified field, so an unchanged save
// writes the same ciphertext.

// resourceCredential is one encrypted-at-rest column of a table.
type resourceCredential struct {
	table, column string
}

var (
	toolAuthKey          = resourceCredential{"tools", "auth_key"}
	datasourceConnAPIKey = resourceCredential{"datasources", "db_conn_api_key"}
	// The connection string can carry the vector store's password
	// (postgres://user:pass@host/db, redis://:pass@host).
	datasourceConnString = resourceCredential{"datasources", "db_conn_string"}
	embedderAPIKey       = resourceCredential{"embedders", "api_key"}
)

// resourceCredentials are the columns BackfillResourceCredentialEncryption
// encrypts.
var resourceCredentials = []resourceCredential{toolAuthKey, datasourceConnAPIKey, datasourceConnString, embedderAPIKey}

func (c resourceCredential) field() string { return c.table + "." + c.column }

// encrypt puts *v in its stored form: a literal value is encrypted (the
// ciphertext it was read from when unchanged); anything else is kept.
func (c resourceCredential) encrypt(id uint, v *string) error {
	plain, ok := LLMCredentialValue(*v)
	if !ok || strings.HasPrefix(plain, encryptedPrefix) {
		return nil
	}
	enc, err := encryptLLMCredential(id, c.field(), plain)
	if err != nil {
		return fmt.Errorf("%s: %w", c.field(), err)
	}
	*v = enc
	return nil
}

// decrypt puts a stored *v back in plaintext.
func (c resourceCredential) decrypt(id uint, v *string) {
	if strings.HasPrefix(*v, encryptedPrefix) {
		*v = decryptStoredCredential(c.table, id, c.field(), *v)
	}
}

// writesStruct reports whether a save writes the hook's struct: not for a
// column or map update (Update("active", ...)), which writes no credential
// and leaves the struct alone.
func writesStruct(tx *gorm.DB) bool {
	return reflect.Indirect(reflect.ValueOf(tx.Statement.Dest)).Kind() != reflect.Map
}

// EncryptCredentialUpdates puts the credential columns of table in a
// column update (Model(...).Updates(updates)) in their stored form: such an
// update runs no BeforeSave. id is the row updated. updates is changed in
// place.
func EncryptCredentialUpdates(table string, id uint, updates map[string]interface{}) error {
	for _, c := range resourceCredentials {
		if c.table != table {
			continue
		}
		v, ok := updates[c.column].(string)
		if !ok {
			continue
		}
		if err := c.encrypt(id, &v); err != nil {
			return err
		}
		updates[c.column] = v
	}
	return nil
}

// BeforeSave encrypts the datasource's API key and connection string (see
// resourceCredential).
func (d *Datasource) BeforeSave(tx *gorm.DB) error {
	if !writesStruct(tx) {
		return nil
	}
	if err := d.ValidateIdentityRequirements(); err != nil {
		return err
	}
	if err := datasourceConnAPIKey.encrypt(d.ID, &d.DBConnAPIKey); err != nil {
		return err
	}
	return datasourceConnString.encrypt(d.ID, &d.DBConnString)
}

// AfterFind decrypts the datasource's API key and connection string.
func (d *Datasource) AfterFind(tx *gorm.DB) error {
	d.decryptCredentials()
	return nil
}

func (d *Datasource) decryptCredentials() {
	datasourceConnAPIKey.decrypt(d.ID, &d.DBConnAPIKey)
	datasourceConnString.decrypt(d.ID, &d.DBConnString)
}

// BeforeSave encrypts the embedder's API key (see resourceCredential).
func (e *Embedder) BeforeSave(tx *gorm.DB) error {
	if !writesStruct(tx) {
		return nil
	}
	return embedderAPIKey.encrypt(e.ID, &e.APIKey)
}

// AfterFind decrypts the embedder's API key.
func (e *Embedder) AfterFind(tx *gorm.DB) error {
	embedderAPIKey.decrypt(e.ID, &e.APIKey)
	return nil
}

// AfterFind decrypts the tool's auth key.
func (t *Tool) AfterFind(tx *gorm.DB) error {
	toolAuthKey.decrypt(t.ID, &t.AuthKey)
	return nil
}

// BackfillResourceCredentialEncryption encrypts the literal tool auth keys,
// datasource API keys and connection strings, and embedder API keys (soft-deleted rows included)
// written before they were encrypted at rest. It does nothing without
// TYK_AI_SECRET_KEY. Each row is written with a compare-and-set on what was
// read, so an edit made meanwhile, or another replica's backfill, is never
// overwritten. Returns the number of values encrypted.
func BackfillResourceCredentialEncryption(db *gorm.DB) (int, error) {
	if !secrets.EncryptionKeyConfigured() {
		return 0, nil
	}
	n := 0
	for _, c := range resourceCredentials {
		type row struct {
			ID    uint
			Value string
		}
		var rows []row
		if err := db.Session(&gorm.Session{NewDB: true}).Table(c.table).
			Select("id", c.column+" AS value").
			Where(c.column+" <> '' AND "+c.column+" NOT LIKE ?", encryptedPrefix+"%").
			Scan(&rows).Error; err != nil {
			return n, fmt.Errorf("read %s: %w", c.field(), err)
		}
		for _, r := range rows {
			enc := r.Value
			if err := c.encrypt(r.ID, &enc); err != nil {
				return n, fmt.Errorf("%s %d: %w", c.table, r.ID, err)
			}
			if enc == r.Value {
				continue // a reference, or the redaction placeholder
			}
			res := db.Session(&gorm.Session{NewDB: true}).Table(c.table).
				Where("id = ? AND "+c.column+" = ?", r.ID, r.Value).
				UpdateColumn(c.column, enc)
			if res.Error != nil {
				return n, fmt.Errorf("%s %d: %w", c.table, r.ID, res.Error)
			}
			n += int(res.RowsAffected)
		}
	}
	return n, nil
}
