package services

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDecrypt "decrypts" values prefixed "enc:"; anything else fails.
func fakeDecrypt(v string) (string, error) {
	if p, ok := strings.CutPrefix(v, "enc:"); ok {
		return p, nil
	}
	return "", errors.New("does not decrypt")
}

func rateLimitedSnapshot(at time.Time, checksum string, limit int64, settings *pb.RateLimitSettings) *pb.ConfigurationSnapshot {
	llm := syncLLM(1, "fast", at.Add(-time.Hour))
	llm.RateLimitRules = []*pb.RateLimitRule{
		{Name: "per app", Enabled: true, Action: "enforce", LimitType: "requests", LimitValue: limit, WindowSeconds: 60,
			Dimensions: []string{"app_id"}, Models: []string{"gpt-4o"}, CounterGroup: "g1", Position: 0},
		{Name: "in flight", Enabled: true, Action: "log", LimitType: "concurrent", LimitValue: 2,
			Match: map[string]string{"user_id": "7"}, Dimensions: []string{"global"}, CounterGroup: "g2", Position: 1},
	}
	snap := snapshotAt(at, checksum, []*pb.LLMConfig{llm, syncLLM(2, "smart", at.Add(-time.Hour))}, nil)
	snap.RateLimitSettings = settings
	return snap
}

func storedRules(t *testing.T, db *gorm.DB, id uint) []ratelimit.Rule {
	t.Helper()
	var llm database.LLM
	require.NoError(t, db.First(&llm, id).Error)
	rules, err := llm.RateLimitRuleSet()
	require.NoError(t, err)
	return rules
}

// The edge stores each LLM's rules with it and holds the namespace's
// settings in memory; both come back when an edge restarted without a
// control plane applies its stored snapshot, and a later push replaces them.
func TestEdgeSync_RateLimitRulesAndSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=5000"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		require.NoError(t, database.Migrate(db))
		t.Cleanup(func() { database.Close(db) })
		return db
	}
	t.Cleanup(func() { installRateLimitSettings(nil) })

	db := open()
	first := persistingSync(t, db, "")
	at := time.Now().Add(-time.Minute)
	redis := &pb.RateLimitSettings{Backend: "redis", RedisUrlEncrypted: "enc:redis://r:6379", RedisPasswordEncrypted: "enc:pw", FailOpen: false}
	require.NoError(t, first.SyncConfiguration(rateLimitedSnapshot(at, "c1", 10, redis)))

	rules := storedRules(t, db, 1)
	require.Len(t, rules, 2)
	assert.Equal(t, ratelimit.Rule{Name: "per app", Enabled: true, Action: ratelimit.ActionEnforce, LimitType: ratelimit.LimitRequests,
		LimitValue: 10, WindowSeconds: 60, Models: []string{"gpt-4o"}, Dimensions: []string{"app_id"}, CounterGroup: "g1"}, rules[0])
	assert.Equal(t, map[string]string{"user_id": "7"}, rules[1].Match)
	assert.Equal(t, 1, rules[1].Position)
	require.NoError(t, ratelimit.ValidateRules(rules))
	assert.Nil(t, storedRules(t, db, 2), "an LLM without rules has none")
	assert.Equal(t, RateLimitStorage{Backend: "redis", RedisURL: "redis://r:6379", RedisPassword: "pw", FailOpen: false},
		InstalledRateLimitStorage(fakeDecrypt))

	// Restart without a control plane: memory is gone, the stored snapshot
	// brings the settings back (the rules are in the database).
	installRateLimitSettings(nil)
	db2 := open()
	require.NoError(t, PersistAppliedSnapshots(db2, snapshotTestKey))
	t.Cleanup(func() { snapshotSealers.Delete(dbKey(db2)) })
	lkg, err := LoadLastKnownGood(db2, snapshotTestKey, "", 72*time.Hour, time.Now())
	require.NoError(t, err)
	KeepStoredSnapshot(db2, lkg)
	second := NewEdgeSyncService(db2, "")
	require.NoError(t, second.SyncConfiguration(lkg.Snapshot))
	assert.Equal(t, "redis", InstalledRateLimitStorage(fakeDecrypt).Backend, "the settings are back in memory")
	assert.Len(t, storedRules(t, db2, 1), 2)

	// A later push replaces both: new limit, no settings (count in memory).
	require.NoError(t, second.SyncConfiguration(rateLimitedSnapshot(time.Now(), "c2", 20, nil)))
	assert.Equal(t, 20, storedRules(t, db2, 1)[0].LimitValue)
	assert.Equal(t, RateLimitStorage{Backend: "memory", FailOpen: true}, InstalledRateLimitStorage(fakeDecrypt))

	// Rules removed on the hub are removed here.
	cleared := rateLimitedSnapshot(time.Now(), "c3", 20, nil)
	cleared.Llms[0].RateLimitRules = nil
	require.NoError(t, second.SyncConfiguration(cleared))
	assert.Nil(t, storedRules(t, db2, 1))
}

// A Redis URL or password that the hub refused or that does not decrypt is
// never used: the edge counts in memory, keeping fail_open.
func TestInstalledRateLimitStorage_UnusableCredentials(t *testing.T) {
	t.Cleanup(func() { installRateLimitSettings(nil) })
	for name, s := range map[string]*pb.RateLimitSettings{
		"refused url":         {Backend: "redis", RedisUrlEncrypted: "enc:" + secrets.RefusedCredential},
		"undecryptable url":   {Backend: "redis", RedisUrlEncrypted: "garbage"},
		"refused password":    {Backend: "redis", RedisUrlEncrypted: "enc:redis://r:6379", RedisPasswordEncrypted: "enc:" + secrets.RefusedCredential},
		"undecryptable pw":    {Backend: "redis", RedisUrlEncrypted: "enc:redis://r:6379", RedisPasswordEncrypted: "garbage"},
		"redis without a URL": {Backend: "redis"},
	} {
		installRateLimitSettings(s)
		assert.Equal(t, RateLimitStorage{Backend: "memory"}, InstalledRateLimitStorage(fakeDecrypt), name)
	}
	installRateLimitSettings(&pb.RateLimitSettings{Backend: "memory", FailOpen: true})
	assert.Equal(t, RateLimitStorage{Backend: "memory", FailOpen: true}, InstalledRateLimitStorage(fakeDecrypt))
}
