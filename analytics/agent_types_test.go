package analytics

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func agentTypesHandler(t *testing.T) (*DatabaseHandler, *gorm.DB) {
	t.Helper()
	was := agentTypesFlush
	agentTypesFlush = time.Hour // tests flush themselves
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	return edgeBatchHandler(t, db), db
}

func agentRecord(id, version string, source authidentity.AgentTypeSource) *models.LLMChatRecord {
	return &models.LLMChatRecord{Name: "m", TimeStamp: time.Now(),
		AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: id, AgentTypeVersion: version, AgentTypeSource: string(source)}}
}

func clientRecord(client string) *models.LLMChatRecord {
	return &models.LLMChatRecord{Name: "m", TimeStamp: time.Now(), AgentCall: models.AgentCall{Client: client}}
}

func TestAgentTypes_VersionFlag(t *testing.T) {
	h, db := agentTypesHandler(t)
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeClaudeCode}).
		Select("min_version", "blocked_versions").
		Updates(&models.CatalogAgentType{MinVersion: "2.1.100", BlockedVersions: []string{"2.1.200", "2.0.0"}}).Error)
	const claude, detected = models.AgentTypeClaudeCode, authidentity.AgentTypeDetected
	for _, tc := range []struct {
		rec  *models.LLMChatRecord
		want models.AgentVersionFlag
	}{
		{agentRecord(claude, "2.1.99", detected), models.AgentVersionBelowMin},
		{agentRecord(claude, "2.1.99", authidentity.AgentTypeToken), models.AgentVersionBelowMin},
		{agentRecord(claude, "2.1.99", authidentity.AgentTypeRegistry), models.AgentVersionBelowMin},
		{agentRecord(claude, "2.1.100", detected), ""},
		{agentRecord(claude, "2.1.200", detected), models.AgentVersionBlocked},
		{agentRecord(claude, "2.0.0", detected), models.AgentVersionBlocked}, // too old as well
		{agentRecord(claude, "", detected), ""},
		{agentRecord(claude, "dev", detected), ""},
		{agentRecord(models.AgentTypeCodex, "0.1.0", detected), ""},
		{agentRecord("unheard_of", "0.1.0", authidentity.AgentTypeDeclared), ""},
		{clientRecord("acme/0.1.0"), ""},
	} {
		h.agentTypes.flag(tc.rec)
		assert.Equal(t, tc.want, tc.rec.AgentVersionFlag, "%s %s %s", tc.rec.AgentTypeID, tc.rec.AgentTypeVersion, tc.rec.AgentTypeSource)
	}

	// Every way in stores the flag.
	SetHandler(h)
	t.Cleanup(ResetHandler)
	h.RecordChatRecord(context.Background(), agentRecord(claude, "2.1.1", detected))
	h.RecordChatRecordsBatch(context.Background(), []*models.LLMChatRecord{agentRecord(claude, "2.1.2", detected)})
	b := testEdgeBatch("k1")
	b.ChatRecords = []*models.LLMChatRecord{agentRecord(claude, "2.1.3", detected)}
	_, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var n int64
		db.Model(&models.LLMChatRecord{}).Where("agent_version_flag = ?", models.AgentVersionBelowMin).Count(&n)
		return n == 3
	}, 5*time.Second, 10*time.Millisecond)
}

func TestAgentTypes_Sightings(t *testing.T) {
	h, db := agentTypesHandler(t)
	b := testEdgeBatch("k1")
	b.ChatRecords = []*models.LLMChatRecord{
		agentRecord(models.AgentTypeCodex, "0.179.0", authidentity.AgentTypeDetected),
		agentRecord(models.AgentTypeCodex, "0.179.0", authidentity.AgentTypeToken),
		agentRecord("acme-cli", "", authidentity.AgentTypeDeclared),
		agentRecord("internal_bot", "", authidentity.AgentTypeRegistry), // an admin's label
		clientRecord("acme-cli/1.2.0"),                                  // the same client, not declaring itself
		clientRecord("other/2.0"),
		agentRecord(models.AgentTypeOpenCode, "<b>1.0</b>", authidentity.AgentTypeDetected),
		agentRecord(models.AgentTypeOpenCode, "1.0-"+strings.Repeat("x", 100), authidentity.AgentTypeDetected),
		clientRecord("Not A Client"),
		{Name: "m", TimeStamp: time.Now()},
		{Name: "m", TimeStamp: time.Now().Add(400 * 24 * time.Hour), AgentCall: models.AgentCall{Client: "future/1.0"}},
	}
	for range 2 { // a repeated batch counts once
		_, err := h.RecordEdgeBatch(context.Background(), b)
		require.NoError(t, err)
	}
	h.agentTypes.flush(h)
	h.agentTypes.flush(h) // nothing left

	var rows []models.CatalogAgentType
	require.NoError(t, db.Where("request_count > 0").Order("id").Find(&rows).Error)
	got := map[string]string{}
	for _, r := range rows {
		got[r.ID] = fmt.Sprintf("%s %d %s", r.Status, r.RequestCount, r.LastSeenVersion)
		assert.False(t, r.LastSeenAt.After(time.Now()), "an edge's clock does not count")
	}
	assert.Equal(t, map[string]string{"codex": "builtin 2 0.179.0", "opencode": "builtin 2 ", "acme_cli": "discovered 2 1.2.0", "other": "discovered 1 2.0", "future": "discovered 1 1.0"}, got)
}

// A guardrail judge's call has the agent type of the request it judged. It is
// no sighting of the type and gets no version flag.
func TestAgentTypes_JudgeCallsAreNotTheAgents(t *testing.T) {
	h, db := agentTypesHandler(t)
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeCodex}).Update("min_version", "1.0.0").Error)
	judge := func(id string, source authidentity.AgentTypeSource) *models.LLMChatRecord {
		r := agentRecord(id, "0.1.0", source)
		r.InteractionType = models.GuardrailJudgeInteraction
		return r
	}
	// A context as the guardrail runner has it, and an edge's batch.
	SetHandler(h)
	t.Cleanup(ResetHandler)
	RecordChatRecord(agentCtx("s1", nil), &models.LLMChatRecord{Name: "m", TimeStamp: time.Now(), InteractionType: models.GuardrailJudgeInteraction})
	b := testEdgeBatch("k1")
	b.ChatRecords = []*models.LLMChatRecord{judge(models.AgentTypeCodex, authidentity.AgentTypeDetected), judge("judged-only", authidentity.AgentTypeDeclared)}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		return db.Find(&recs).Error == nil && len(recs) == 3
	}, 5*time.Second, 10*time.Millisecond)
	h.Stop() // the worker has noted what it stored
	for _, r := range recs {
		assert.NotEmpty(t, r.AgentTypeID, "the record keeps the judged request's identity")
		assert.Empty(t, r.AgentVersionFlag, r.AgentTypeID)
	}
	assert.Empty(t, h.agentTypes.pending)
}

// What could not be written is written the next time.
func TestAgentTypes_FlushFailureKeepsTheCounts(t *testing.T) {
	h, db := agentTypesHandler(t)
	h.agentTypes.note(clientRecord("acme/1.0"))
	require.NoError(t, db.Exec("ALTER TABLE agent_types RENAME TO away").Error)
	h.agentTypes.flush(h)
	h.agentTypes.note(clientRecord("acme/1.1"))
	require.NoError(t, db.Exec("ALTER TABLE away RENAME TO agent_types").Error)
	h.agentTypes.flush(h)
	var got models.CatalogAgentType
	require.NoError(t, db.Where("id = ?", "acme").Take(&got).Error)
	assert.EqualValues(t, 2, got.RequestCount)
	assert.Equal(t, "1.1", got.LastSeenVersion)
}

// Another replica can hold the locks a write needs. The writer of the records
// does not wait for them long, and what was seen is written later.
func TestAgentTypes_FlushDoesNotWaitLong_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	was := agentTypesFlush
	agentTypesFlush = time.Hour
	t.Cleanup(func() { agentTypesFlush = was })
	h := edgeBatchHandler(t, db)
	for name, tc := range map[string]struct {
		rec  *models.LLMChatRecord
		id   string
		lock func(tx *gorm.DB) error
	}{
		"a row": {agentRecord(models.AgentTypeCodex, "", authidentity.AgentTypeDetected), models.AgentTypeCodex, func(tx *gorm.DB) error {
			return tx.Exec("SELECT id FROM agent_types FOR UPDATE").Error
		}},
		"discovering": {clientRecord("acme/1.0"), "acme", func(tx *gorm.DB) error { // which one replica at a time does
			_, _, err := models.RecordAgentTypeSightings(tx, []models.AgentTypeSighting{{ID: "other", Name: "other", Requests: 1, FirstSeen: time.Now(), LastSeen: time.Now()}}, time.Now())
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			other := db.Begin()
			require.NoError(t, other.Error)
			defer other.Rollback()
			require.NoError(t, tc.lock(other))
			h.agentTypes.note(tc.rec)
			start := time.Now()
			h.agentTypes.flush(h)
			assert.Less(t, time.Since(start), 5*agentTypesFlushTime)
			assert.Len(t, h.agentTypes.pending, 1)

			require.NoError(t, other.Rollback().Error)
			h.agentTypes.flush(h)
			assert.Empty(t, h.agentTypes.pending)
			var n int64
			require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", tc.id).Pluck("request_count", &n).Error)
			assert.EqualValues(t, 1, n)
		})
	}
}

func TestAgentTypes_PendingIsBounded(t *testing.T) {
	a := newAgentTypes(nil)
	for i := range maxPendingAgentTypes + 5 {
		a.note(clientRecord(fmt.Sprintf("a%d/1.0", i)))
	}
	a.note(clientRecord("a0/1.0"))
	assert.Len(t, a.pending, maxPendingAgentTypes)
	assert.EqualValues(t, 5, a.dropped)
	assert.EqualValues(t, 2, a.pending[agentTypeKey{"a0", false}].Requests)
}

// However often a write fails, what waits stays within the limit, and every
// call there is no room for is counted.
func TestAgentTypes_FailedFlushesStayBounded(t *testing.T) {
	h, db := agentTypesHandler(t)
	a := h.agentTypes
	require.NoError(t, db.Migrator().DropTable(&models.CatalogAgentType{}))
	calls := func(name string, n int) {
		for range n {
			a.note(clientRecord(name + "/1.0"))
		}
	}
	for round := range 3 {
		for i := range maxPendingAgentTypes {
			calls(fmt.Sprintf("r%d-%d", round, i), 1)
		}
		calls(fmt.Sprintf("r%d-0", round), 1)
		a.flush(h)
		assert.Len(t, a.pending, maxPendingAgentTypes, "round %d", round)
	}

	// A name that has no place when it is put back counts with all its calls.
	seen := *a.pending[agentTypeKey{"r0_0", false}]
	assert.EqualValues(t, 2, seen.Requests)
	delete(a.pending, agentTypeKey{"r0_0", false})
	calls("new", 1)
	a.dropped = 0
	a.add(seen)
	assert.EqualValues(t, 2, a.dropped)
	assert.Len(t, a.pending, maxPendingAgentTypes)
}

// The worker writes on its own, with no later record needed.
func TestAgentTypes_WorkerFlushes(t *testing.T) {
	was := agentTypesFlush
	agentTypesFlush = 20 * time.Millisecond
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.WorkUnit{}))
	h := edgeBatchHandler(t, db)
	t.Cleanup(h.Stop) // before agentTypesFlush is set back
	h.RecordChatRecord(context.Background(), clientRecord("acme/1.0"))
	require.Eventually(t, func() bool {
		var n int64
		db.Model(&models.CatalogAgentType{}).Where("id = ?", "acme").Count(&n)
		return n == 1
	}, 5*time.Second, 10*time.Millisecond)
}

func TestStampIdentity_Client(t *testing.T) {
	stamp := func(agentType *authidentity.AgentType) string {
		id := &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 1, AgentType: agentType}}
		ctx := agentident.WithClient(authidentity.With(context.Background(), id), agentident.Client{Product: "acme", Version: "1.0"})
		rec := &models.LLMChatRecord{}
		stampIdentity(ctx, &models.ProxyLog{}, rec)
		if agentType == nil {
			assert.Empty(t, rec.AgentTypeID, "the client's name is not its agent type")
		}
		return rec.Client
	}
	assert.Equal(t, "acme/1.0", stamp(nil))
	assert.Empty(t, stamp(&authidentity.AgentType{ID: "internal_bot", Source: authidentity.AgentTypeRegistry}), "the type is known")
}

// A declared id with '-' or '.' belongs to the type an admin made of the
// discovered one, for the count and for the version rule. A verified id is
// taken as it is.
func TestAgentTypes_DeclaredIDMatchesThePromotedType(t *testing.T) {
	h, db := agentTypesHandler(t)
	h.agentTypes.note(agentRecord("my-agent.x", "", authidentity.AgentTypeDeclared))
	h.agentTypes.flush(h)
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "my_agent_x").
		Updates(map[string]any{"status": models.AgentTypeStatusCustom, "min_version": "2.0"}).Error)
	h.agentTypes.loadedAt = time.Time{} // the catalog is read again

	rec := agentRecord("my-agent.x", "1.0", authidentity.AgentTypeDeclared)
	verified := agentRecord("my-agent.x", "1.0", authidentity.AgentTypeRegistry)
	h.agentTypes.flag(rec, verified)
	assert.Equal(t, models.AgentVersionBelowMin, rec.AgentVersionFlag)
	assert.Equal(t, "my-agent.x", rec.AgentTypeID, "the record keeps what was sent")
	assert.Empty(t, verified.AgentVersionFlag)
	h.agentTypes.note(rec, verified)
	h.agentTypes.flush(h)
	var n int64
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "my_agent_x").Pluck("request_count", &n).Error)
	assert.EqualValues(t, 2, n)
}

// A declared type's name is held to the rule of the request header, also when
// an edge sent it.
func TestAgentTypes_DeclaredNameIsChecked(t *testing.T) {
	h, db := agentTypesHandler(t)
	b := testEdgeBatch("k1")
	b.ChatRecords = nil
	for _, id := range []string{"evil\nline", "evil\x1b[31mred", "<b>evil</b>", "Evil", " evil", "evil/1.0", strings.Repeat("e", 65), "good-cli.x"} {
		b.ChatRecords = append(b.ChatRecords, agentRecord(id, "", authidentity.AgentTypeDeclared))
	}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	h.agentTypes.flush(h)
	var names []string
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("status = ?", models.AgentTypeStatusDiscovered).Pluck("name", &names).Error)
	assert.Equal(t, []string{"good-cli.x"}, names)
}

// The time of an edge's record counts only when it is plausible: not one
// without a time (1970) or from a clock that is far behind.
func TestAgentTypes_ImplausibleTimeIsNow(t *testing.T) {
	now := time.Now().UTC()
	for name, tc := range map[string]struct {
		at   time.Time
		kept bool
	}{
		"unset":     {time.Unix(0, 0), false},
		"zero":      {time.Time{}, false},
		"too old":   {now.Add(-maxSightingAge - time.Hour), false},
		"held back": {now.Add(-maxSightingAge + time.Hour), true},
	} {
		t.Run(name, func(t *testing.T) {
			h, db := agentTypesHandler(t)
			known, fresh := agentRecord(models.AgentTypeCodex, "", authidentity.AgentTypeDetected), clientRecord("acme/1.0")
			known.TimeStamp, fresh.TimeStamp = tc.at, tc.at
			h.agentTypes.note(known, fresh)
			h.agentTypes.flush(h)
			want := now
			if tc.kept {
				want = tc.at
			}
			for _, id := range []string{models.AgentTypeCodex, "acme"} {
				var got models.CatalogAgentType
				require.NoError(t, db.Where("id = ?", id).Take(&got).Error)
				require.NotNil(t, got.FirstSeenAt, id)
				require.NotNil(t, got.LastSeenAt, id)
				assert.WithinDuration(t, want, *got.FirstSeenAt, time.Minute, id)
				assert.WithinDuration(t, want, *got.LastSeenAt, time.Minute, id)
			}
		})
	}
}

// A full catalog and a full list of what waits to be written are reported
// apart.
func TestAgentTypes_FullListAndDroppedCallsAreReportedApart(t *testing.T) {
	metrics.Init()
	const notListed, dropped = "aistudio_agent_types_not_listed_total", "aistudio_agent_type_calls_dropped_total"
	count := func(name string) int {
		m := regexp.MustCompile(`(?m)^` + name + `(?:\{[^}]*\})? (\S+)$`).FindStringSubmatch(scrapeMetrics(t))
		if m == nil {
			return 0
		}
		n, err := strconv.ParseFloat(m[1], 64)
		require.NoError(t, err)
		return int(n)
	}
	h, _ := agentTypesHandler(t)
	listedBefore, droppedBefore := count(notListed), count(dropped)

	h.agentTypes.add(models.AgentTypeSighting{ID: "acme", Name: "acme", Requests: 1, FirstSeen: time.Now(), LastSeen: time.Now()})
	h.agentTypes.dropped = 3
	h.agentTypes.flush(h)
	assert.Equal(t, 0, count(notListed)-listedBefore, "the catalog has room")
	assert.Equal(t, 3, count(dropped)-droppedBefore)
	assert.True(t, h.agentTypes.fullLogged.IsZero())
	assert.False(t, h.agentTypes.droppedLogged.IsZero())

	for i := range models.MaxDiscoveredAgentTypes + 1 { // acme is listed already
		h.agentTypes.note(clientRecord(fmt.Sprintf("a%d/1.0", i)))
	}
	h.agentTypes.flush(h)
	assert.Equal(t, 2, count(notListed)-listedBefore)
	assert.Equal(t, 3, count(dropped)-droppedBefore)
	assert.False(t, h.agentTypes.fullLogged.IsZero())
}

// While the version rules are read again, records are noted and flagged with
// the ones there are. Only the first read is waited for.
func TestAgentTypes_SlowReloadHoldsUpNobody(t *testing.T) {
	h, db := agentTypesHandler(t)
	a := h.agentTypes
	var reads atomic.Int32
	started, release := make(chan struct{}, 10), make(chan struct{})
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:slow", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]models.CatalogAgentType); ok {
			reads.Add(1)
			started <- struct{}{}
			<-release
		}
	}))
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	within := func(done <-chan map[string]agentVersionRule) map[string]agentVersionRule {
		t.Helper()
		select {
		case rules := <-done:
			return rules
		case <-time.After(5 * time.Second):
			require.Fail(t, "held up by the read")
			return nil
		}
	}
	read := func() <-chan map[string]agentVersionRule {
		done := make(chan map[string]agentVersionRule, 1)
		go func() { done <- a.catalog() }()
		return done
	}

	// The first read: a second caller waits for it and does not read itself.
	first := read()
	<-started
	second := read()
	select {
	case <-second:
		require.Fail(t, "answered without any rules")
	case <-time.After(50 * time.Millisecond):
	}
	release <- struct{}{}
	assert.Contains(t, within(first), models.AgentTypeCodex)
	assert.Contains(t, within(second), models.AgentTypeCodex)
	assert.EqualValues(t, 1, reads.Load())

	// A later one.
	a.mu.Lock()
	a.loadedAt = time.Now().Add(-2 * agentTypesTTL)
	a.mu.Unlock()
	reload := read()
	<-started
	assert.Contains(t, within(read()), models.AgentTypeCodex)
	noted := make(chan map[string]agentVersionRule)
	go func() {
		a.note(agentRecord("acme-cli", "", authidentity.AgentTypeDeclared))
		close(noted)
	}()
	within(noted)
	assert.EqualValues(t, 2, reads.Load())
	let()
	assert.Contains(t, within(reload), models.AgentTypeCodex)
}
