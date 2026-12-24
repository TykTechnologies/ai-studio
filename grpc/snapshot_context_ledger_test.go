package grpc

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/secrets"
)

// lockedBuffer collects what the server's goroutines log.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestSnapshot_ContextLedger(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "ledger-test-key")
	var logs lockedBuffer
	prev := logger.Log.Logger()
	logger.Use(zerolog.New(&logs).Level(zerolog.TraceLevel))
	logrus.SetOutput(&logs)
	t.Cleanup(func() { logger.Use(prev); logrus.SetOutput(os.Stderr) })
	server, db := setupTestServer(t, nil)
	require.NoError(t, models.EnsureStarterTaxonomy(db))
	keys := func() (n int64) {
		require.NoError(t, db.Model(&models.LedgerKey{}).Count(&n).Error)
		return n
	}

	before, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Nil(t, before.ContextLedger, "no settings")
	settings := models.LedgerSettings{ID: 1, RetentionDays: 7}
	require.NoError(t, db.Create(&settings).Error)
	off, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Nil(t, off.ContextLedger, "off")
	assert.Equal(t, before.Checksum, off.Checksum)
	assert.Zero(t, keys(), "no key while it is off")

	require.NoError(t, db.Model(&settings).Update("enabled", true).Error)
	on, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	if !config.IsEnterprise() {
		assert.Nil(t, on.ContextLedger, "Community Edition has no ledger")
		assert.Equal(t, before.Checksum, on.Checksum)
		assert.Zero(t, keys())
		return
	}
	require.NotNil(t, on.ContextLedger)
	assert.NotEqual(t, before.Checksum, on.Checksum, "turning it on marks edges pending")
	assert.EqualValues(t, contextledger.FPVersion, on.ContextLedger.FpVersion)
	assert.EqualValues(t, 1, on.ContextLedger.KeyId)
	var starter models.Taxonomy
	require.NoError(t, db.Where("slug = ?", contextledger.StarterTaxonomy).First(&starter).Error)
	assert.EqualValues(t, *starter.CurrentVersionID, on.ContextLedger.TaxonomyVersionId)

	// The edge can open the key; neither the snapshot, the row, its JSON nor
	// (at the end) a log line shows it.
	encoded := decryptLikeMicrogateway(t, os.Getenv("MICROGATEWAY_ENCRYPTION_KEY"), on.ContextLedger.KeyEncrypted)
	key, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	_, err = contextledger.NewKey(on.ContextLedger.KeyId, key)
	require.NoError(t, err)
	wire, err := proto.Marshal(on)
	require.NoError(t, err)
	js, err := protojson.Marshal(on)
	require.NoError(t, err)
	var row models.LedgerKey
	require.NoError(t, db.First(&row).Error)
	rowJSON, err := json.Marshal(row)
	require.NoError(t, err)
	assert.NotContains(t, string(rowJSON), row.SecretEncrypted)
	hidden := func(form []byte) {
		assert.False(t, bytes.Contains(form, key))
		assert.NotContains(t, string(form), encoded)
		assert.NotContains(t, string(form), hex.EncodeToString(key))
	}
	for _, form := range [][]byte{wire, js, []byte(fmt.Sprintf("%v", on)), []byte(fmt.Sprintf("%+v", row)), rowJSON} {
		hidden(form)
	}

	again, err := server.getConfigurationSnapshot("other")
	require.NoError(t, err)
	assert.Equal(t, encoded, decryptLikeMicrogateway(t, os.Getenv("MICROGATEWAY_ENCRYPTION_KEY"), again.ContextLedger.KeyEncrypted), "one key for all namespaces")
	again, err = server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Equal(t, on.Checksum, again.Checksum, "building it again keeps edges in sync")

	// The dictionary stays on the hub.
	entry := models.LedgerFingerprint{FPVersion: contextledger.FPVersion, KeyID: 1, Fingerprint: bytes.Repeat([]byte{1}, 16), Kind: contextledger.KindOther}
	require.NoError(t, db.Create(&entry).Error)
	require.NoError(t, db.Create(&models.LedgerFingerprintCategory{
		FingerprintID: entry.ID, TaxonomyVersionID: *starter.CurrentVersionID, CategoryID: 1000, Source: contextledger.SourceModel}).Error)
	again, err = server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Empty(t, again.ContextLedger.KnownFingerprints)

	// Without a published starter taxonomy, and without the taxonomy at all.
	for _, change := range []func() error{
		func() error { return db.Model(&starter).Update("current_version_id", nil).Error },
		func() error { return db.Delete(&starter).Error },
	} {
		require.NoError(t, change())
		without, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err, "the rest of the configuration still goes out")
		assert.Nil(t, without.ContextLedger)
	}

	require.NoError(t, db.Model(&settings).Update("taxonomy_version_id", 99).Error)
	other, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.EqualValues(t, 99, other.ContextLedger.TaxonomyVersionId)
	assert.NotEqual(t, on.Checksum, other.Checksum, "so does another taxonomy")

	sealed, err := secrets.EncryptValue(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, contextledger.KeySize)))
	require.NoError(t, err)
	require.NoError(t, db.Create(&models.LedgerKey{ID: 2, SecretEncrypted: sealed}).Error)
	rotated, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.EqualValues(t, 2, rotated.ContextLedger.KeyId, "the newest key is in use")
	assert.NotEqual(t, other.Checksum, rotated.Checksum)

	// With another TYK_AI_SECRET_KEY the rest of the configuration still goes out.
	t.Setenv("TYK_AI_SECRET_KEY", "another-key")
	lost, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Nil(t, lost.ContextLedger)
	assert.EqualValues(t, 2, keys(), "no new key in its place")
	assert.Contains(t, logs.String(), "Context ledger: leaving it out of the snapshot")
	hidden([]byte(logs.String()))
}
