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
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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
	assert.EqualValues(t, contextledger.PinVersion, on.ContextLedger.ToolPinVersion)
	assert.EqualValues(t, contextledger.FilesVersion, on.ContextLedger.InstructionFileVersion)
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

// The snapshot names the classifier with the LLMs whose calls it may read, and
// leaves it out when it can't be used.
func TestSnapshot_ContextLedgerClassifier(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the ledger is Enterprise only")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "ledger-test-key")
	server, db := setupTestServer(t, nil)
	require.NoError(t, models.EnsureStarterTaxonomy(db))
	add := func(name string, vendor models.Vendor, model string, privacy int) *models.LLM {
		llm := &models.LLM{Name: name, Vendor: vendor, DefaultModel: model, PrivacyScore: privacy, Active: true}
		require.NoError(t, db.Create(llm).Error)
		return llm
	}
	classifier := add("classifier", models.OPENAI, "gpt-6-luna", 50)
	lower, same := add("lower", models.ANTHROPIC, "claude", 10), add("same", models.ANTHROPIC, "claude", 50)
	add("higher", models.ANTHROPIC, "claude", 51)
	require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RetentionDays: 7, Enabled: true, ClassifierSample: 0.25}).Error)
	set := func(column string, value any) {
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update(column, value).Error)
	}
	snapshot := func() *pb.ConfigurationSnapshot {
		t.Helper()
		out, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		require.NotNil(t, out.ContextLedger, "the ledger goes out with and without a classifier")
		return out
	}

	without := snapshot()
	assert.Nil(t, without.ContextLedger.Classifier)
	set("classifier_llm_id", classifier.ID)
	with := snapshot()
	assert.NotEqual(t, without.Checksum, with.Checksum, "choosing one marks edges pending")
	got := with.ContextLedger.Classifier
	require.NotNil(t, got)
	assert.EqualValues(t, classifier.ID, got.LlmId)
	assert.Equal(t, "gpt-6-luna", got.Model)
	assert.Equal(t, 0.25, got.Sample)
	assert.Equal(t, []uint32{uint32(classifier.ID), uint32(lower.ID), uint32(same.ID)}, got.ReadableLlmIds)

	var stored int64
	require.NoError(t, db.Model(&models.TaxonomyCategory{}).Where("taxonomy_version_id = ?", with.ContextLedger.TaxonomyVersionId).Count(&stored).Error)
	require.NotEmpty(t, got.Categories)
	assert.Less(t, len(got.Categories), int(stored), "without those of blocks nothing placed")
	unplaced := map[uint32]bool{}
	for _, c := range contextledger.Unplaced {
		unplaced[uint32(c.ID)] = true
	}
	ids := map[uint32]bool{}
	for _, c := range got.Categories {
		ids[c.Id] = true
		assert.NotEmpty(t, c.Name)
		assert.False(t, unplaced[c.Id], c.Key)
	}
	for _, c := range got.Categories {
		assert.True(t, c.ParentId == 0 || ids[c.ParentId], c.Key)
	}

	// Its earlier answers go out with it, to the edges of the namespace they are
	// from, and change nothing that makes edges pending.
	assert.Empty(t, with.ContextLedger.KnownFingerprints)
	for i, of := range []struct {
		namespace string
		llm       uint
	}{{"default", classifier.ID}, {"other", classifier.ID}, {"default", classifier.ID}, {"default", lower.ID}} {
		entry := models.LedgerFingerprint{Namespace: of.namespace, FPVersion: contextledger.FPVersion, KeyID: 1, Fingerprint: bytes.Repeat([]byte{byte(i)}, 16), Kind: contextledger.KindToolDef}
		require.NoError(t, db.Create(&entry).Error)
		require.NoError(t, db.Create(&models.LedgerFingerprintCategory{FingerprintID: entry.ID, TaxonomyVersionID: uint(with.ContextLedger.TaxonomyVersionId),
			CategoryID: contextledger.CategoryID(1000 + i), Source: contextledger.SourceModel, ClassifierLLMID: &of.llm}).Error)
	}
	for namespace, want := range map[string][]uint32{"": {1000, 1002}, "default": {1000, 1002}, "other": {1001}, "third": nil} {
		out, err := server.getConfigurationSnapshot(namespace)
		require.NoError(t, err)
		var got []uint32
		for _, k := range out.ContextLedger.KnownFingerprints {
			assert.Equal(t, bytes.Repeat([]byte{byte(k.CategoryId - 1000)}, 16), k.Fingerprint)
			got = append(got, k.CategoryId)
		}
		assert.Equal(t, want, got, namespace)
	}
	require.Equal(t, with.Checksum, snapshot().Checksum)
	summed, err := server.checksummedSnapshot("default")
	require.NoError(t, err)
	assert.Equal(t, with.Checksum, summed.Checksum)
	assert.Empty(t, summed.ContextLedger.KnownFingerprints, "not read for the checksum")

	// When they can't be read, the rest goes out.
	const table = "ledger_fingerprint_categories"
	require.NoError(t, db.Migrator().RenameTable(table, "gone"))
	unread := snapshot()
	assert.NotNil(t, unread.ContextLedger.Classifier)
	assert.Empty(t, unread.ContextLedger.KnownFingerprints)
	assert.Equal(t, with.Checksum, unread.Checksum)
	require.NoError(t, db.Migrator().RenameTable("gone", table))
	require.Len(t, snapshot().ContextLedger.KnownFingerprints, 2)

	set("classifier_llm_id", nil)
	assert.Empty(t, snapshot().ContextLedger.KnownFingerprints)
	set("classifier_llm_id", classifier.ID)

	set("classifier_sample", 0.5)
	assert.NotEqual(t, with.Checksum, snapshot().Checksum, "so does another share")
	set("classifier_sample", 0)
	assert.Nil(t, snapshot().ContextLedger.Classifier)
	set("classifier_sample", 0.25)
	assert.Equal(t, with.Checksum, snapshot().Checksum)
	require.NoError(t, db.Model(classifier).Update("default_model", "gpt-4o").Error)
	assert.Nil(t, snapshot().ContextLedger.Classifier, "no decision model any more")
}
