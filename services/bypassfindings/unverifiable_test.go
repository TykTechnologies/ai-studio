package bypassfindings

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestUnverifiable_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		calls := func(n int, credential authidentity.CredentialType, agent string, at time.Time, kind models.InteractionType) {
			for range n {
				w.call(models.LLMChatRecord{TimeStamp: at, UserID: 999, InteractionType: kind,
					AnalyticsIdentity: models.AnalyticsIdentity{CredentialType: string(credential), AgentTypeID: agent, AgentTypeSource: "detected"}})
			}
		}
		const proxy = models.ProxyInteraction
		in := func(d int) time.Time { return day(d).Add(10 * time.Hour) }
		calls(2, authidentity.CredentialAppSecret, "claude_code", in(4), proxy)
		calls(1, authidentity.CredentialAPIKey, "claude-code", in(6).In(time.FixedZone("", 14*3600)), proxy)
		calls(1, authidentity.CredentialAppSecret, "claude_code", day(3), proxy)
		calls(1, authidentity.CredentialJWT, "claude_code", in(9), proxy)
		calls(1, authidentity.CredentialSVIDJWT, "claude_code", in(5), proxy)
		calls(1, authidentity.CredentialJWT, "codex", day(10).Add(-time.Millisecond), proxy)

		calls(1, authidentity.CredentialAppSecret, "early", day(3).Add(-time.Millisecond), proxy)
		calls(1, authidentity.CredentialAppSecret, "today", day(10), proxy)
		calls(1, authidentity.CredentialAppSecret, "", in(5), proxy)
		calls(1, authidentity.CredentialSession, "chat", in(5), models.ChatInteraction)
		calls(1, "", "unknown", in(5), proxy)
		calls(1, authidentity.CredentialAppSecret, "claude_code", in(5), models.GuardrailJudgeInteraction)
		calls(1, authidentity.CredentialAppSecret, "claude_code", in(5), models.ContextClassifierInteraction)
		signedIn := signIn(1, "claude_code", 5)
		signedIn.CredentialType = string(authidentity.CredentialOAuthOpaque)
		w.call(signedIn)

		got, err := unverifiableCalls(w.db, today)
		require.NoError(w, err)
		assert.Equal(w, []time.Time{day(3), day(10)}, []time.Time{got.From, got.To})
		assert.False(w, got.More)
		assert.Equal(w, []UnverifiableCalls{
			{CredentialAppKey, "claude_code", 4, day(6)},
			{CredentialExternalToken, "claude_code", 2, day(9)},
			{CredentialExternalToken, "codex", 1, day(9)},
		}, got.Calls)

		// They stay out of the findings.
		w.pass(today)
		assert.Empty(w, w.findings())

		// One more than are counted in a day.
		calls(3, authidentity.CredentialAppSecret, "made_up_z", in(7), proxy)
		calls(1, authidentity.CredentialAppSecret, "made_up_z", in(8), proxy)
		var many []models.LLMChatRecord
		for i := range maxTypesADay {
			many = append(many, models.LLMChatRecord{TimeStamp: in(8), InteractionType: proxy, AnalyticsIdentity: models.AnalyticsIdentity{CredentialType: "app_secret", AgentTypeID: fmt.Sprintf("made_up_%d", i)}})
		}
		require.NoError(w, w.db.CreateInBatches(&many, 50).Error)
		got, err = unverifiableCalls(w.db, today)
		require.NoError(w, err)
		assert.True(w, got.More)
		assert.Len(w, got.Calls, maxCalls)
		assert.Equal(w, int64(4), got.Calls[0].Calls)
		assert.Contains(w, got.Calls, UnverifiableCalls{CredentialAppKey, "made_up_z", 3, day(7)})
	})
}

// TestUnverifiableCounts_Postgres: a day is counted once, whoever asks, and nobody waits
// for a slow count.
func TestUnverifiableCounts_Postgres(t *testing.T) { eachEngine(t, testCounts) }

func testCounts(w world) {
	t, db := w.T, w.db
	var mu sync.Mutex
	queries, block, fail := 0, chan struct{}(nil), error(nil)
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count", func(tx *gorm.DB) {
		mu.Lock()
		wait, err := block, fail
		queries++
		mu.Unlock()
		if wait != nil {
			<-wait
		}
		if err != nil {
			_ = tx.AddError(err)
		}
	}))
	set := func(b chan struct{}, err error) { mu.Lock(); block, fail = b, err; mu.Unlock() }
	asked := func() int { mu.Lock(); defer mu.Unlock(); return queries }
	var u UnverifiableCounts
	get := func(now time.Time) (*UnverifiableCount, error) { return u.Get(t.Context(), db, now) }

	slow := make(chan struct{})
	set(slow, nil)
	var all sync.WaitGroup
	for range 5 {
		all.Go(func() {
			c, err := get(today)
			assert.NoError(t, err)
			assert.Nil(t, c, "still counting")
		})
	}
	all.Wait()
	close(slow)
	set(nil, nil)
	require.Eventually(t, func() bool { c, err := get(today); return err == nil && c != nil }, 5*time.Second, 5*time.Millisecond)
	first, err := get(today.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, day(10), first.To)
	assert.Equal(t, lookBack, asked(), "one count")

	// The next day, yesterday's count until the new one is there.
	tomorrow := today.AddDate(0, 0, 1)
	slow = make(chan struct{})
	set(slow, nil)
	c, err := get(tomorrow)
	require.NoError(t, err)
	assert.Same(t, first, c)
	close(slow)
	set(nil, nil)
	require.Eventually(t, func() bool { c, _ := get(tomorrow); return c.To.Equal(day(11)) }, 5*time.Second, 5*time.Millisecond)

	// A count that fails is not repeated at once.
	u = UnverifiableCounts{}
	set(nil, errors.New("no database"))
	before := asked()
	require.Eventually(t, func() bool { _, err = get(today); return err != nil }, 5*time.Second, 5*time.Millisecond)
	for range 3 {
		_, err = get(today)
		assert.ErrorContains(t, err, "no database")
	}
	assert.Equal(t, before+1, asked())
	set(nil, nil)
	u.failedAt = u.failedAt.Add(-countPause)
	require.Eventually(t, func() bool { c, err = get(today); return err == nil && c != nil }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, day(10), c.To)

	// Who asked can leave, but Stop ends the count.
	u = UnverifiableCounts{}
	started, ended := make(chan struct{}), make(chan error, 1)
	require.NoError(t, db.Callback().Row().Before("gorm:row").Replace("test:count", func(tx *gorm.DB) {
		close(started)
		<-tx.Statement.Context.Done()
		ended <- tx.Statement.Context.Err()
	}))
	ctx, leave := context.WithCancel(t.Context())
	leave()
	c, err = u.Get(ctx, db, today)
	assert.Nil(t, c)
	assert.ErrorIs(t, err, context.Canceled)
	<-started
	assert.Empty(t, ended)
	u.Stop()
	assert.ErrorIs(t, <-ended, context.Canceled)
	_, err = get(today)
	assert.Error(t, err, "no other one starts")
}
