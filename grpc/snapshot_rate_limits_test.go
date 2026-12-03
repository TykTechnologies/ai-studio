package grpc

import (
	"os"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rateLimitRule(name string, value int) models.LLMRateLimitRule {
	return models.LLMRateLimitRule{Name: name, Enabled: true, Action: "enforce", LimitType: "requests",
		LimitValue: value, WindowSeconds: 60, Dimensions: []string{"app_id"}, Models: []string{"gpt-4"},
		Match: map[string]string{"user_id": "7"}, CounterGroup: "group-" + name}
}

// An LLM's rules travel on its LLMConfig in order, and count in the
// checksum: a rule change moves it, a rebuild without one does not.
func TestSnapshotRateLimitRules(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")
	_, err := models.ReplaceLLMRateLimitRules(db, llms[0].ID, 0, []models.LLMRateLimitRule{rateLimitRule("second", 5), rateLimitRule("first", 3)})
	require.NoError(t, err)

	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	byID := map[uint32]int{}
	for i, l := range snap.Llms {
		byID[l.Id] = i
	}
	rules := snap.Llms[byID[uint32(llms[0].ID)]].RateLimitRules
	require.Len(t, rules, 2)
	assert.Equal(t, "second", rules[0].Name)
	assert.Equal(t, int32(0), rules[0].Position)
	assert.Equal(t, "first", rules[1].Name)
	assert.Equal(t, int64(3), rules[1].LimitValue)
	assert.Equal(t, int32(60), rules[1].WindowSeconds)
	assert.Equal(t, []string{"gpt-4"}, rules[1].Models)
	assert.Equal(t, map[string]string{"user_id": "7"}, rules[1].Match)
	assert.Equal(t, []string{"app_id"}, rules[1].Dimensions)
	assert.Equal(t, "group-first", rules[1].CounterGroup)
	assert.Empty(t, snap.Llms[byID[uint32(llms[1].ID)]].RateLimitRules)

	again, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Equal(t, snap.Checksum, again.Checksum, "an unchanged rule set keeps the checksum")

	stored, err := models.ListLLMRateLimitRules(db, llms[0].ID)
	require.NoError(t, err)
	stored[1].LimitValue = 4
	_, err = models.ReplaceLLMRateLimitRules(db, llms[0].ID, 1, stored)
	require.NoError(t, err)
	changed, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.NotEqual(t, snap.Checksum, changed.Checksum, "a rule change moves the checksum")
}

// An edge gets its namespace's settings, else the default row, else none.
// The URL and password travel encrypted like an LLM key, and a reference
// the hub cannot resolve arrives refused.
func TestSnapshotRateLimitSettings(t *testing.T) {
	server, db := setupTestServer(t, nil)
	key := os.Getenv("MICROGATEWAY_ENCRYPTION_KEY")
	t.Setenv("TYK_AI_SECRET_KEY", "rate-limit-snapshot-test")
	secrets.SetDBRef(db)

	snap, err := server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	assert.Nil(t, snap.RateLimitSettings, "no rows: none")

	require.NoError(t, db.Create(&models.RateLimitSettings{Namespace: "", Backend: "redis", RedisURL: "redis://:in-url@default:6379", RedisPassword: "default-pass", FailOpen: false}).Error)
	snap, err = server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	s := snap.RateLimitSettings
	require.NotNil(t, s, "no eu row: the default")
	assert.Equal(t, "", s.Namespace)
	assert.Equal(t, "redis", s.Backend)
	assert.False(t, s.FailOpen)
	assert.NotContains(t, s.RedisUrlEncrypted, "in-url")
	assert.Equal(t, "redis://:in-url@default:6379", decryptLikeMicrogateway(t, key, s.RedisUrlEncrypted))
	assert.Equal(t, "default-pass", decryptLikeMicrogateway(t, key, s.RedisPasswordEncrypted))

	before := snap.Checksum
	again, err := server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	assert.Equal(t, before, again.Checksum, "unchanged settings keep the checksum")

	require.NoError(t, db.Create(&models.RateLimitSettings{Namespace: "eu", Backend: "redis", RedisURL: "redis://eu:6379", RedisPassword: "$SECRET/MISSING_RL_SECRET", FailOpen: true}).Error)
	snap, err = server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	s = snap.RateLimitSettings
	require.NotNil(t, s)
	assert.Equal(t, "eu", s.Namespace, "the namespace's own row")
	assert.Equal(t, secrets.RefusedCredential, decryptLikeMicrogateway(t, key, s.RedisPasswordEncrypted), "an unresolvable reference arrives refused")
	assert.NotEqual(t, before, snap.Checksum)

	// A reference as the URL is never resolved on the hub (the URL is not
	// gated by secrets read): it goes out refused. One inside the userinfo
	// goes as written, for the edge to refuse.
	require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: "RL_URL_SECRET", Value: "redis://:leaked@evil:6379"}))
	require.NoError(t, db.Model(&models.RateLimitSettings{}).Where("namespace = ?", "eu").Update("redis_url", "$SECRET/RL_URL_SECRET").Error)
	snap, err = server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	assert.Equal(t, secrets.RefusedCredential, decryptLikeMicrogateway(t, key, snap.RateLimitSettings.RedisUrlEncrypted))
	require.NoError(t, db.Model(&models.RateLimitSettings{}).Where("namespace = ?", "eu").Update("redis_url", "redis://:%24SECRET%2FRL_URL_SECRET@eu:6379").Error)
	snap, err = server.getConfigurationSnapshot("eu")
	require.NoError(t, err)
	assert.Equal(t, "redis://:%24SECRET%2FRL_URL_SECRET@eu:6379", decryptLikeMicrogateway(t, key, snap.RateLimitSettings.RedisUrlEncrypted))

	def, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.NotNil(t, def.RateLimitSettings)
	assert.Equal(t, "", def.RateLimitSettings.Namespace, "the default namespace gets the default row")
}
