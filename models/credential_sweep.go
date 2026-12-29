package models

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// encryptedColumns lists every column that holds secrets.EncryptValue output
// ("$ENC/..."): as the whole value, or (jsonColumns) as top-level string
// values of a JSON object. The Secret rows have their own sweep
// (secrets.ReencryptLegacySecrets).
var encryptedColumns = []struct {
	table   string
	columns []string
}{
	{"llms", []string{"api_key", "metadata", "resource_signing_secret", "resource_signing_secret_prev"}},
	{"webhook_targets", []string{"headers", "signing_secret", "prev_signing_secret"}},
	{"tyk_connections", []string{"dashboard_access_token", "mdcb_access_token"}},
	{"tyk_gateway_definitions", []string{"definition"}},
	{"submissions", []string{"resource_payload"}},
	{"mcp_credentials", []string{"tyk_key_plain_token"}},
	{"tools", []string{"auth_key"}},
	{"datasources", []string{"db_conn_api_key", "db_conn_string"}},
	{"embedders", []string{"api_key"}},
	{"ledger_keys", []string{"secret_encrypted"}},
	{"policy_signing_keys", []string{"private_key_encrypted"}},
	{"vendor_connectors", []string{"api_key_encrypted"}},
}

// jsonColumns are the encryptedColumns that hold a JSON object whose
// top-level string values are EncryptValue outputs (LLM credential metadata,
// the credential fields of a submission's payload).
var jsonColumns = map[string]bool{"llms.metadata": true, "submissions.resource_payload": true}

// reencryptColumn re-encrypts what the read path would decrypt in one
// column value: the whole value, or the top-level string values of a JSON
// column. Text that only contains "$ENC/" is never touched.
func reencryptColumn(table, column, value string) (string, int) {
	if jsonColumns[table+"."+column] {
		return secrets.ReencryptEncJSON(value)
	}
	if updated, ok := secrets.ReencryptEncValue(value); ok {
		return updated, 1
	}
	return value, 0
}

// reencryptBatch bounds the rows read at a time.
var reencryptBatch = 100

// ReencryptStoredCredentials moves every "$ENC/" value outside the Secret
// table to the format this process writes: a standard build moves legacy
// AES-CFB values to v2 (scrypt+AES-GCM), a FIPS-mode process moves legacy
// and v2 values to v3; current values are left alone. Legacy values are
// refused on normal reads once the sweep has run (secrets.OpenLegacyReadWindow).
// Each row is written only while it still holds what was read, so a value
// saved meanwhile (through the API, or by another replica) keeps its new
// value. Returns how many values were re-encrypted.
func ReencryptStoredCredentials(db *gorm.DB) (int, error) {
	if !secrets.EncryptionKeyConfigured() {
		return 0, nil
	}
	total := 0
	migrator := db.Migrator()
	for _, t := range encryptedColumns {
		if !migrator.HasTable(t.table) {
			continue
		}
		n, err := reencryptTable(db, t.table, t.columns)
		total += n
		if err != nil {
			return total, err
		}
	}
	n, err := encryptPlainKeyIDs(db)
	total += n
	if err != nil {
		return total, err
	}
	if total > 0 {
		// The LLM credential cache remembers ciphertexts read before the
		// sweep; drop it so an unchanged save does not write them back.
		llmCiphers.Range(func(k, _ any) bool { llmCiphers.Delete(k); return true })
	}
	return total, nil
}

// encryptPlainKeyIDs encrypts the key ids that versions up to 2.3.1 stored as
// they are (mcp_credentials, on Dashboards without key hashing), with the same
// guard against concurrent changes. Later versions do so only when they save
// the row, which nothing does for most revoked keys.
func encryptPlainKeyIDs(db *gorm.DB) (int, error) {
	if !db.Migrator().HasTable("mcp_credentials") {
		return 0, nil
	}
	var rows []struct{ ID, TykKeyPlainToken string }
	if err := db.Table("mcp_credentials").Select("id, tyk_key_plain_token").
		Where("tyk_key_plain_token <> '' AND tyk_key_plain_token NOT LIKE ?", "$ENC/%").Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("read mcp_credentials: %w", err)
	}
	encrypted := 0
	for _, r := range rows {
		if r.TykKeyPlainToken == secrets.RefusedCredential {
			continue // no key id is left there
		}
		v, err := secrets.EncryptValue(r.TykKeyPlainToken)
		if err != nil {
			return encrypted, err
		}
		res := db.Exec("UPDATE mcp_credentials SET tyk_key_plain_token = ? WHERE id = ? AND tyk_key_plain_token = ?", v, r.ID, r.TykKeyPlainToken)
		if res.Error != nil {
			return encrypted, fmt.Errorf("write mcp_credentials.tyk_key_plain_token (id %s): %w", r.ID, res.Error)
		}
		encrypted += int(res.RowsAffected)
	}
	return encrypted, nil
}

func reencryptTable(db *gorm.DB, table string, columns []string) (int, error) {
	// CAST(... AS TEXT) so json columns (Postgres has no = or LIKE on json)
	// compare as text in both databases.
	var like []string
	for _, c := range columns {
		like = append(like, fmt.Sprintf("CAST(%s AS TEXT) LIKE ?", c))
	}
	where := strings.Join(like, " OR ")
	args := make([]any, len(columns))
	for i := range args {
		args[i] = "%$ENC/%"
	}

	migrated := 0
	// Keyset paging on id, which is an integer or a UUID string depending on
	// the table; the first page has no lower bound.
	var lastID any
	for {
		sel := "id"
		for _, c := range columns {
			sel += fmt.Sprintf(", CAST(%s AS TEXT)", c)
		}
		q := db.Table(table).Select(sel).Where(where, args...)
		if lastID != nil {
			q = q.Where("id > ?", lastID)
		}
		type row struct {
			id     any
			values []sql.NullString
		}
		var batch []row
		rows, err := q.Order("id").Limit(reencryptBatch).Rows()
		if err != nil {
			return migrated, fmt.Errorf("read %s: %w", table, err)
		}
		for rows.Next() {
			r := row{values: make([]sql.NullString, len(columns))}
			dest := []any{&r.id}
			for i := range r.values {
				dest = append(dest, &r.values[i])
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return migrated, fmt.Errorf("read %s: %w", table, err)
			}
			if b, ok := r.id.([]byte); ok { // a string id, as some drivers return it
				r.id = string(b)
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return migrated, fmt.Errorf("read %s: %w", table, err)
		}
		if len(batch) == 0 {
			return migrated, nil
		}
		for _, r := range batch {
			lastID = r.id
			for i, c := range columns {
				old := r.values[i].String
				if old == "" {
					continue
				}
				updated, n := reencryptColumn(table, c, old)
				if n == 0 {
					continue
				}
				res := db.Exec(fmt.Sprintf("UPDATE %s SET %s = ? WHERE id = ? AND CAST(%s AS TEXT) = ?", table, c, c), updated, r.id, old)
				if res.Error != nil {
					return migrated, fmt.Errorf("write %s.%s (id %v): %w", table, c, r.id, res.Error)
				}
				if res.RowsAffected == 1 {
					migrated += n
				}
			}
		}
	}
}
