package services_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func rlLLM(t *testing.T, db *gorm.DB, name, namespace string) *models.LLM {
	t.Helper()
	l := &models.LLM{Name: name, Vendor: models.OPENAI, Active: true, Namespace: namespace}
	require.NoError(t, l.Create(db))
	return l
}

func rlRule(name string) models.LLMRateLimitRule {
	return models.LLMRateLimitRule{Name: name, Enabled: true, LimitType: "requests", LimitValue: 10, Dimensions: []string{"app_id"}}
}

// listen collects the events published on topic.
func listen(t *testing.T, svc *services.Service, topic string) <-chan eventbridge.Event {
	t.Helper()
	bus := eventbridge.NewBus()
	svc.SystemEvents = services.NewSystemEventEmitter(bus, "test")
	got := make(chan eventbridge.Event, 8)
	sub := bus.Subscribe(topic, func(ev eventbridge.Event) { got <- ev })
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	return got
}

func requireEvent(t *testing.T, got <-chan eventbridge.Event, what string) eventbridge.Event {
	t.Helper()
	select {
	case ev := <-got:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatalf("no event for %s, so edges would not get the change", what)
	}
	return eventbridge.Event{}
}

func TestLLMRateLimitRules_ReplaceReorderAndVersion_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		llm := rlLLM(t, db, "RL "+string(e), "")
		updated := listen(t, svc, services.TopicLLMUpdated)

		empty, err := svc.GetLLMRateLimitRules(llm.ID)
		require.NoError(t, err)
		assert.Equal(t, int64(0), empty.Version)
		assert.Empty(t, empty.Rules)

		conc := rlRule("concurrent")
		conc.LimitType, conc.LimitValue = "concurrent", 2
		set, err := svc.ReplaceLLMRateLimitRules(llm.ID, 0, []models.LLMRateLimitRule{rlRule("a"), rlRule("b"), conc}, 1)
		require.NoError(t, err)
		requireEvent(t, updated, "a rule change")
		assert.Equal(t, int64(1), set.Version)
		require.Len(t, set.Rules, 3)
		a, b := set.Rules[0], set.Rules[1]
		assert.Equal(t, []string{"a", "b", "concurrent"}, []string{a.Name, b.Name, set.Rules[2].Name})
		assert.Equal(t, 60, a.WindowSeconds, "default window")
		assert.Equal(t, 0, set.Rules[2].WindowSeconds, "a concurrent rule has no window")
		assert.Equal(t, models.RateLimitActionEnforce, a.Action)
		assert.NotEmpty(t, a.CounterGroup)
		assert.NotEqual(t, a.CounterGroup, b.CounterGroup)

		// Reorder, edit an unrelated field, drop the concurrent rule: rows
		// and counter groups are kept, even when the writer sends another.
		b.LimitValue, b.CounterGroup = 99, "forged"
		a.Name = "a renamed"
		set, err = svc.ReplaceLLMRateLimitRules(llm.ID, 1, []models.LLMRateLimitRule{b, a}, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(2), set.Version)
		require.Len(t, set.Rules, 2)
		assert.Equal(t, b.ID, set.Rules[0].ID)
		assert.Equal(t, 0, set.Rules[0].Position)
		assert.Equal(t, 99, set.Rules[0].LimitValue)
		assert.Equal(t, a.ID, set.Rules[1].ID)
		assert.Equal(t, "a renamed", set.Rules[1].Name)
		assert.Equal(t, a.CounterGroup, set.Rules[1].CounterGroup, "an edit keeps the counters")
		assert.NotEqual(t, "forged", set.Rules[0].CounterGroup)
		var n int64
		require.NoError(t, db.Model(&models.LLMRateLimitRule{}).Where("llm_id = ?", llm.ID).Count(&n).Error)
		assert.Equal(t, int64(2), n)

		// A client-sent group is ignored on a new rule too.
		forged := rlRule("forged")
		forged.CounterGroup = a.CounterGroup
		set, err = svc.ReplaceLLMRateLimitRules(llm.ID, 2, append(set.Rules, forged), 1)
		require.NoError(t, err)
		assert.NotEqual(t, a.CounterGroup, set.Rules[2].CounterGroup)
		assert.NotEmpty(t, set.Rules[2].CounterGroup)

		// What the write returns is what a read returns.
		read, err := svc.GetLLMRateLimitRules(llm.ID)
		require.NoError(t, err)
		require.Len(t, read.Rules, len(set.Rules))
		assert.Equal(t, read.Version, set.Version)
		for i := range read.Rules {
			assert.Equal(t, read.Rules[i].ID, set.Rules[i].ID)
			assert.Equal(t, read.Rules[i].CounterGroup, set.Rules[i].CounterGroup)
			assert.Equal(t, read.Rules[i].Position, set.Rules[i].Position)
		}

		// Stale version: 409 material, nothing written.
		_, err = svc.ReplaceLLMRateLimitRules(llm.ID, 1, nil, 1)
		assert.ErrorIs(t, err, models.ErrRateLimitRulesVersion)
		got, err := svc.GetLLMRateLimitRules(llm.ID)
		require.NoError(t, err)
		assert.Len(t, got.Rules, 3)
		assert.Equal(t, int64(3), got.Version)

		// A limit type or window change gets a fresh group: the old
		// counters have another shape.
		before := got.Rules
		changed := append([]models.LLMRateLimitRule(nil), before...)
		changed[0].WindowSeconds = 120
		changed[1].LimitType = "tokens"
		set, err = svc.ReplaceLLMRateLimitRules(llm.ID, 3, changed, 1)
		require.NoError(t, err)
		assert.NotEqual(t, before[0].CounterGroup, set.Rules[0].CounterGroup, "window change")
		assert.NotEqual(t, before[1].CounterGroup, set.Rules[1].CounterGroup, "type change")
		assert.Equal(t, before[2].CounterGroup, set.Rules[2].CounterGroup, "unchanged rule")

		// An LLM edit leaves the version alone.
		stored, err := svc.GetLLMByID(llm.ID)
		require.NoError(t, err)
		stored.ShortDescription = "changed"
		require.NoError(t, stored.Update(db))
		got, err = svc.GetLLMRateLimitRules(llm.ID)
		require.NoError(t, err)
		assert.Equal(t, int64(4), got.Version)

		// Deleting the LLM deletes its rules.
		require.NoError(t, svc.DeleteLLM(llm.ID))
		require.NoError(t, db.Model(&models.LLMRateLimitRule{}).Where("llm_id = ?", llm.ID).Count(&n).Error)
		assert.Zero(t, n)
		_, err = svc.GetLLMRateLimitRules(llm.ID)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

func TestLLMRateLimitRules_Invalid_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		llm := rlLLM(t, db, "RL invalid "+string(e), "")
		other := rlLLM(t, db, "RL other "+string(e), "")
		otherSet, err := svc.ReplaceLLMRateLimitRules(other.ID, 0, []models.LLMRateLimitRule{rlRule("x")}, 1)
		require.NoError(t, err)

		global := rlRule("g")
		global.Match = map[string]string{"global": "_"}
		window := rlRule("w")
		window.WindowSeconds = 5
		foreign := rlRule("f")
		foreign.ID = otherSet.Rules[0].ID
		dup, err := svc.ReplaceLLMRateLimitRules(llm.ID, 0, []models.LLMRateLimitRule{rlRule("d")}, 1)
		require.NoError(t, err)
		twice := dup.Rules[0]

		for _, tc := range []struct {
			name    string
			version int64
			rules   []models.LLMRateLimitRule
			msg     string
		}{
			{"global match", 1, []models.LLMRateLimitRule{global}, `rule 1 ("g"): 'global' is not valid as a match condition`},
			{"window", 1, []models.LLMRateLimitRule{rlRule("ok"), window}, `rule 2 ("w"): window_seconds must be between 10 and 3600`},
			{"another LLM's rule", 1, []models.LLMRateLimitRule{foreign}, "unknown rate-limit rule id"},
			{"a rule twice", 1, []models.LLMRateLimitRule{twice, twice}, "unknown rate-limit rule id"},
		} {
			_, err := svc.ReplaceLLMRateLimitRules(llm.ID, tc.version, tc.rules, 1)
			require.ErrorIs(t, err, services.ErrInvalidRateLimit, tc.name)
			assert.Contains(t, err.Error(), tc.msg, tc.name)
		}
		got, err := svc.GetLLMRateLimitRules(llm.ID)
		require.NoError(t, err)
		assert.Equal(t, int64(1), got.Version, "a refused write changes nothing")
		got, err = svc.GetLLMRateLimitRules(other.ID)
		require.NoError(t, err)
		assert.Equal(t, "x", got.Rules[0].Name)

		_, err = svc.ReplaceLLMRateLimitRules(999999, 0, nil, 1)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

func TestRateLimitSettings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		t.Setenv("TYK_AI_SECRET_KEY", "rate-limit-settings-test-key")
		svc := services.NewService(db)
		changed := listen(t, svc, services.TopicRateLimitSettingsChanged)
		ns := fmt.Sprintf("eu-%s", e)
		rlLLM(t, db, "RL ns "+string(e), ns)
		rlLLM(t, db, "RL default "+string(e), "")

		pw, no := "s3cret", false
		row, err := svc.UpsertRateLimitSettings("default", services.RateLimitSettingsInput{Backend: "redis", RedisURL: "redis://:urlpass@r:6379", RedisPassword: &pw, FailOpen: &no})
		require.NoError(t, err)
		requireEvent(t, changed, "a settings change")
		assert.Equal(t, "", row.Namespace)
		assert.False(t, row.FailOpen)

		var raw struct{ RedisURL, RedisPassword string }
		require.NoError(t, db.Raw("SELECT redis_url, redis_password FROM rate_limit_settings WHERE namespace = ''").Scan(&raw).Error)
		assert.NotContains(t, raw.RedisPassword, pw, "a literal password is stored encrypted")
		assert.NotContains(t, raw.RedisURL, "urlpass", "the URL is stored encrypted")
		assert.NotContains(t, raw.RedisURL, "redis://")
		got, err := svc.GetRateLimitSettings("")
		require.NoError(t, err)
		assert.Equal(t, pw, got.RedisPassword)
		assert.Equal(t, "redis://:urlpass@r:6379", got.RedisURL)

		// nil keeps the password; the namespace has a row of its own.
		_, err = svc.UpsertRateLimitSettings("global", services.RateLimitSettingsInput{Backend: "redis", RedisURL: "redis://r2:6379"})
		require.NoError(t, err)
		got, err = svc.GetRateLimitSettings("")
		require.NoError(t, err)
		assert.Equal(t, pw, got.RedisPassword)
		assert.Equal(t, "redis://r2:6379", got.RedisURL)
		ref := "$SECRET/REDIS_PW"
		_, err = svc.UpsertRateLimitSettings(ns, services.RateLimitSettingsInput{Backend: "memory", RedisPassword: &ref})
		require.NoError(t, err)

		ov, err := svc.GetRateLimitSettingsOverview()
		require.NoError(t, err)
		require.Len(t, ov.Settings, 2)
		assert.Equal(t, "", ov.Settings[0].Namespace)
		assert.Equal(t, ref, ov.Settings[1].RedisPassword)
		assert.Contains(t, ov.LLMNamespaces, ns)
		assert.NotContains(t, ov.LLMNamespaces, "")

		_, err = svc.UpsertRateLimitSettings(ns, services.RateLimitSettingsInput{Backend: "redis"})
		assert.ErrorIs(t, err, services.ErrInvalidRateLimit, "redis without a URL")
		_, err = svc.UpsertRateLimitSettings(ns, services.RateLimitSettingsInput{Backend: "kv"})
		assert.ErrorIs(t, err, services.ErrInvalidRateLimit)

		assert.ErrorIs(t, svc.DeleteRateLimitSettings("default"), services.ErrDefaultRateLimitSettings)
		for len(changed) > 0 {
			<-changed
		}
		require.NoError(t, svc.DeleteRateLimitSettings(ns))
		requireEvent(t, changed, "a settings delete")
		assert.ErrorIs(t, svc.DeleteRateLimitSettings(ns), gorm.ErrRecordNotFound)
	})
}

// A window sent on a concurrent rule is dropped, so it never reads as a
// change of shape that would reset the rule's counters.
func TestLLMRateLimitRules_ConcurrentHasNoWindow_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		llm := rlLLM(t, db, "RL concurrent "+string(e), "")
		conc := rlRule("in flight")
		conc.LimitType, conc.LimitValue, conc.WindowSeconds = "concurrent", 2, 30
		set, err := svc.ReplaceLLMRateLimitRules(llm.ID, 0, []models.LLMRateLimitRule{conc}, 1)
		require.NoError(t, err)
		assert.Equal(t, 0, set.Rules[0].WindowSeconds)

		edit := set.Rules[0]
		edit.WindowSeconds, edit.LimitValue = 45, 3
		again, err := svc.ReplaceLLMRateLimitRules(llm.ID, set.Version, []models.LLMRateLimitRule{edit}, 1)
		require.NoError(t, err)
		assert.Equal(t, 0, again.Rules[0].WindowSeconds)
		assert.Equal(t, set.Rules[0].CounterGroup, again.Rules[0].CounterGroup, "the counters are kept")
	})
}
