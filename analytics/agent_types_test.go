package analytics

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

func agentTypesHandler(t *testing.T) (*DatabaseHandler, *gorm.DB) {
	t.Helper()
	was := agentTypesFlush
	agentTypesFlush = time.Hour // tests flush themselves
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	return edgeBatchHandler(t, db, WithAgentTypeCatalog()), db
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
	h.agentTypes.refresh(context.Background())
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
	h.agentTypes.flush(context.Background())
	h.agentTypes.flush(context.Background()) // nothing left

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
	h.agentTypes.refresh(context.Background())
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
	classified := judge("classified-only", authidentity.AgentTypeDeclared)
	classified.InteractionType = models.ContextClassifierInteraction
	b.ChatRecords = []*models.LLMChatRecord{judge(models.AgentTypeCodex, authidentity.AgentTypeDetected), judge("judged-only", authidentity.AgentTypeDeclared), classified}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		return db.Find(&recs).Error == nil && len(recs) == 4
	}, 5*time.Second, 10*time.Millisecond)
	h.Stop() // everything stored is noted and in the catalog
	for _, r := range recs {
		assert.NotEmpty(t, r.AgentTypeID, "the record keeps the judged request's identity")
		assert.Empty(t, r.AgentVersionFlag, r.AgentTypeID)
	}
	var seen int64
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("request_count > 0 OR status = ?", models.AgentTypeStatusDiscovered).Count(&seen).Error)
	assert.Zero(t, seen)
}

// What could not be written is written the next time.
func TestAgentTypes_FlushFailureKeepsTheCounts(t *testing.T) {
	h, db := agentTypesHandler(t)
	h.agentTypes.note(clientRecord("acme/1.0"))
	require.NoError(t, db.Exec("ALTER TABLE agent_types RENAME TO away").Error)
	h.agentTypes.flush(context.Background())
	h.agentTypes.note(clientRecord("acme/1.1"))
	require.NoError(t, db.Exec("ALTER TABLE away RENAME TO agent_types").Error)
	h.agentTypes.flush(context.Background())
	var got models.CatalogAgentType
	require.NoError(t, db.Where("id = ?", "acme").Take(&got).Error)
	assert.EqualValues(t, 2, got.RequestCount)
	assert.Equal(t, "1.1", got.LastSeenVersion)
}

// Another replica can hold the locks a write needs. The writer of the records
// does not wait for them long, and what was seen is written later.
func TestAgentTypes_FlushDoesNotWaitLong_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	was := agentTypesFlush
	agentTypesFlush = time.Hour
	t.Cleanup(func() { agentTypesFlush = was })
	h := edgeBatchHandler(t, db, WithAgentTypeCatalog())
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
			h.agentTypes.flush(context.Background())
			assert.Less(t, time.Since(start), 5*agentTypesDBTime)
			assert.Len(t, h.agentTypes.pending, 1)

			require.NoError(t, other.Rollback().Error)
			h.agentTypes.flush(context.Background())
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
		a.flush(context.Background())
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

// The catalog is written with no later record needed.
func TestAgentTypes_FlushesByItself(t *testing.T) {
	was := agentTypesFlush
	agentTypesFlush = 20 * time.Millisecond
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	h := edgeBatchHandler(t, db, WithAgentTypeCatalog())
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
	h.agentTypes.flush(context.Background())
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "my_agent_x").
		Updates(map[string]any{"status": models.AgentTypeStatusCustom, "min_version": "2.0"}).Error)
	h.agentTypes.refresh(context.Background())

	rec := agentRecord("my-agent.x", "1.0", authidentity.AgentTypeDeclared)
	verified := agentRecord("my-agent.x", "1.0", authidentity.AgentTypeRegistry)
	h.agentTypes.flag(rec, verified)
	assert.Equal(t, models.AgentVersionBelowMin, rec.AgentVersionFlag)
	assert.Equal(t, "my-agent.x", rec.AgentTypeID, "the record keeps what was sent")
	assert.Empty(t, verified.AgentVersionFlag)
	h.agentTypes.note(rec, verified)
	h.agentTypes.flush(context.Background())
	var n int64
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "my_agent_x").Pluck("request_count", &n).Error)
	assert.EqualValues(t, 2, n)
}

// Ids that differ only in what they start or end with are one type.
func TestAgentTypes_DeclaredIDWithSeparatorsAtTheEnds(t *testing.T) {
	h, db := agentTypesHandler(t)
	h.agentTypes.note(agentRecord("_acme-cli.", "", authidentity.AgentTypeDeclared), clientRecord("acme-cli-/1.0"))
	h.agentTypes.flush(context.Background())
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "acme_cli").
		Updates(map[string]any{"status": models.AgentTypeStatusCustom, "min_version": "2.0"}).Error)
	h.agentTypes.refresh(context.Background())
	rec := agentRecord("_acme-cli.", "1.0", authidentity.AgentTypeDeclared)
	h.agentTypes.flag(rec)
	assert.Equal(t, models.AgentVersionBelowMin, rec.AgentVersionFlag)
	h.agentTypes.note(rec)
	h.agentTypes.flush(context.Background())
	var rows []models.CatalogAgentType
	require.NoError(t, db.Where("request_count > 0").Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, "acme_cli", rows[0].ID)
	assert.EqualValues(t, 3, rows[0].RequestCount)
}

// A declared type's name is held to the rule of the request header, also when
// an edge sent it.
func TestAgentTypes_DeclaredNameIsChecked(t *testing.T) {
	h, db := agentTypesHandler(t)
	b := testEdgeBatch("k1")
	b.ChatRecords = nil
	for _, id := range []string{"evil\nline", "evil\x1b[31mred", "<b>evil</b>", "Evil", " evil", "evil/1.0", strings.Repeat("e", 65), "--", "_", "good-cli.x"} {
		b.ChatRecords = append(b.ChatRecords, agentRecord(id, "", authidentity.AgentTypeDeclared))
	}
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	h.agentTypes.flush(context.Background())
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
			h.agentTypes.flush(context.Background())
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
	h.agentTypes.flush(context.Background())
	assert.Equal(t, 0, count(notListed)-listedBefore, "the catalog has room")
	assert.Equal(t, 3, count(dropped)-droppedBefore)
	assert.True(t, h.agentTypes.fullLogged.IsZero())
	assert.False(t, h.agentTypes.droppedLogged.IsZero())

	for i := range models.MaxDiscoveredAgentTypes + 1 { // acme is listed already
		h.agentTypes.note(clientRecord(fmt.Sprintf("a%d/1.0", i)))
	}
	h.agentTypes.flush(context.Background())
	assert.Equal(t, 2, count(notListed)-listedBefore)
	assert.Equal(t, 3, count(dropped)-droppedBefore)
	assert.False(t, h.agentTypes.fullLogged.IsZero())
}

// blockAgentTypes makes every read of agent_types wait until release is called
// or its time is up.
func blockAgentTypes(t *testing.T, db *gorm.DB) (release func()) {
	t.Helper()
	released := make(chan struct{})
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:block", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]models.CatalogAgentType); !ok {
			return
		}
		select {
		case <-released:
		case <-tx.Statement.Context.Done():
			_ = tx.AddError(tx.Statement.Context.Err())
		}
	}))
	release = sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	return release
}

// No record waits for the agent_types table, whether there are rules yet or
// not, and also while it is being read or written.
func TestAgentTypes_BlockedTableDelaysNoRecord(t *testing.T) {
	was := agentTypesDBTime
	agentTypesDBTime = time.Hour // longer than the test, so a record that waits is not stored
	t.Cleanup(func() { agentTypesDBTime = was })
	for _, loaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("sqlite, rules loaded %t", loaded), func(t *testing.T) {
			h, db := agentTypesHandler(t)
			recordWhileBlocked(t, h, db, loaded, func() { blockAgentTypes(t, db) })
		})
		t.Run(fmt.Sprintf("postgres, rules loaded %t", loaded), func(t *testing.T) {
			db := postgresSchemaDB(t)
			require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
			require.NoError(t, models.EnsureAgentTypes(db))
			recordWhileBlocked(t, edgeBatchHandler(t, db, WithAgentTypeCatalog()), db, loaded, func() {
				other := db.Begin()
				require.NoError(t, other.Exec("LOCK TABLE agent_types IN ACCESS EXCLUSIVE MODE").Error)
				t.Cleanup(func() { other.Rollback() })
			})
		})
	}
}

func recordWhileBlocked(t *testing.T, h *DatabaseHandler, db *gorm.DB, loaded bool, block func()) {
	a := h.agentTypes
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeCodex}).Update("min_version", "1.0.0").Error)
	a.refresh(context.Background())
	if !loaded {
		a.rules.Store(nil)
	}
	block()
	ctx, cancel := context.WithCancel(context.Background())
	busy, reading := make(chan struct{}), make(chan struct{})
	go func() { // as the catalog's goroutine
		defer close(busy)
		close(reading)
		for ctx.Err() == nil {
			a.refresh(ctx)
			if db.Dialector.Name() == "postgres" { // on SQLite every write takes the one lock
				a.flush(ctx)
			}
		}
	}()
	defer func() { cancel(); <-busy }()
	<-reading

	old := func() *models.LLMChatRecord {
		return agentRecord(models.AgentTypeCodex, "0.1.0", authidentity.AgentTypeDetected)
	}
	for round := range 5 {
		h.RecordChatRecord(context.Background(), old())
		h.RecordChatRecord(context.Background(), agentRecord("acme-cli", "", authidentity.AgentTypeDeclared)) // note looks this one up
		b := testEdgeBatch(fmt.Sprintf("k%d", round))
		b.ChatRecords = []*models.LLMChatRecord{old(), agentRecord("acme-cli", "", authidentity.AgentTypeDeclared)}
		batch := make(chan error, 1)
		go func() {
			_, err := h.RecordEdgeBatch(context.Background(), b)
			batch <- err
		}()
		select {
		case err := <-batch:
			require.NoError(t, err)
		case <-time.After(30 * time.Second):
			require.Fail(t, "the edge's batch waits for the table")
		}
		var n int64
		require.Eventually(t, func() bool {
			return db.Model(&models.LLMChatRecord{}).Count(&n).Error == nil && n == int64(4*(round+1))
		}, 30*time.Second, time.Millisecond, "stored while the table is still blocked")
	}
	if !loaded {
		assert.Nil(t, a.catalog(), "the table was blocked all the time")
	}
	var flagged int64
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("agent_version_flag = ?", models.AgentVersionBelowMin).Count(&flagged).Error)
	if loaded {
		assert.EqualValues(t, 10, flagged)
	} else {
		assert.Zero(t, flagged)
	}
}

// sqlLog is a gorm logger that keeps the statements that failed and those on
// agent_types.
type sqlLog struct {
	gormlogger.Interface
	mu   sync.Mutex
	seen []string
}

func (l *sqlLog) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }

func (l *sqlLog) Trace(_ context.Context, _ time.Time, fc func() (string, int64), err error) {
	if sql, _ := fc(); err != nil || strings.Contains(sql, "agent_types") {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.seen = append(l.seen, fmt.Sprintf("%s: %v", sql, err))
	}
}

// A host without the Studio schema, such as one that uses pkg/aigateway, has
// no agent_types table. Its records are stored, and nothing asks for the table.
func TestDatabaseHandler_WithoutTheStudioSchema(t *testing.T) {
	flush, retry := agentTypesFlush, agentTypesRetry
	agentTypesFlush, agentTypesRetry = time.Millisecond, time.Millisecond
	t.Cleanup(func() { agentTypesFlush, agentTypesRetry = flush, retry })
	log := &sqlLog{Interface: gormlogger.Discard}
	db := edgeBatchSQLite(t).Session(&gorm.Session{Logger: log})
	require.NoError(t, Migrate(db))
	require.False(t, db.Migrator().HasTable(&models.CatalogAgentType{}))
	log.seen = nil

	h := NewDatabaseHandler(context.Background(), db)
	t.Cleanup(h.Stop)
	h.RecordChatRecord(context.Background(), agentRecord(models.AgentTypeCodex, "0.1.0", authidentity.AgentTypeDetected))
	h.RecordChatRecordsBatch(context.Background(), []*models.LLMChatRecord{agentRecord("acme-cli", "1.0", authidentity.AgentTypeDeclared)})
	b := testEdgeBatch("k")
	b.ChatRecords = []*models.LLMChatRecord{clientRecord("acme/1.0")}
	b.ProxyLogs = nil // of an App, whose team and project would be looked up
	stored, err := h.RecordEdgeBatch(context.Background(), b)
	require.NoError(t, err)
	require.True(t, stored)
	var n int64
	require.Eventually(t, func() bool {
		return db.Model(&models.LLMChatRecord{}).Count(&n).Error == nil && n == 3
	}, 10*time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond) // many flushes and retries, if there were any
	h.Stop()
	log.mu.Lock()
	defer log.mu.Unlock()
	assert.Empty(t, log.seen)
}

// A start does not wait long for the table. The rules are read soon after.
func TestAgentTypes_StartsWithoutRules(t *testing.T) {
	was := agentTypesRetry
	agentTypesRetry = 20 * time.Millisecond
	t.Cleanup(func() { agentTypesRetry = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	release := blockAgentTypes(t, db)
	start := time.Now()
	h := edgeBatchHandler(t, db, WithAgentTypeCatalog())
	assert.Less(t, time.Since(start), 5*agentTypesDBTime)
	assert.Nil(t, h.agentTypes.catalog())
	release()
	require.Eventually(t, func() bool { return len(h.agentTypes.catalog()) > 0 }, 5*time.Second, 5*time.Millisecond)
}

func TestAgentTypes_FailedRefreshKeepsTheRules(t *testing.T) {
	h, db := agentTypesHandler(t)
	a := h.agentTypes
	floor := func(v string) {
		t.Helper()
		require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeCodex}).Update("min_version", v).Error)
	}
	flagged := func(version string) bool {
		rec := agentRecord(models.AgentTypeCodex, version, authidentity.AgentTypeDetected)
		a.flag(rec)
		return rec.AgentVersionFlag == models.AgentVersionBelowMin
	}
	floor("1.0.0")
	a.refresh(context.Background())
	require.True(t, flagged("0.9.0"))

	floor("2.0.0")
	require.NoError(t, db.Exec("ALTER TABLE agent_types RENAME TO away").Error)
	a.refresh(context.Background())
	assert.True(t, flagged("0.9.0"))
	assert.False(t, flagged("1.5.0"))
	require.NoError(t, db.Exec("ALTER TABLE away RENAME TO agent_types").Error)
	a.refresh(context.Background())
	assert.True(t, flagged("1.5.0"))
}

// Stop writes what was seen since the last write, and does not wait long for
// the table.
func TestAgentTypes_Stop(t *testing.T) {
	h, db := agentTypesHandler(t)
	for range 20 {
		h.RecordChatRecord(context.Background(), clientRecord("acme/1.0"))
	}
	var stored int64
	require.Eventually(t, func() bool {
		return db.Model(&models.LLMChatRecord{}).Count(&stored).Error == nil && stored == 20
	}, 5*time.Second, time.Millisecond)
	h.Stop() // the last record may not be noted yet
	var got models.CatalogAgentType
	require.NoError(t, db.Where("id = ?", "acme").Take(&got).Error)
	assert.EqualValues(t, 20, got.RequestCount)

	h = edgeBatchHandler(t, db, WithAgentTypeCatalog())
	blockAgentTypes(t, db)
	h.agentTypes.note(clientRecord("late/1.0"))
	h.Stop()
	select {
	case <-h.workerDone:
	default:
		assert.Fail(t, "still running")
	}
}

// The last write waits for the writer of the records, but not for good.
func TestAgentTypes_LastWrite(t *testing.T) {
	for _, returns := range []bool{true, false} {
		t.Run(fmt.Sprintf("writer returns %t", returns), func(t *testing.T) {
			h, db := agentTypesHandler(t)
			a := newAgentTypes(db)
			a.dbTime = time.Minute
			if !returns {
				a.dbTime = 200 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(h.ctx)
			cancel()
			writerDone, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				a.run(ctx, writerDone)
			}()
			if returns {
				select {
				case <-stopped:
					assert.Fail(t, "did not wait")
				case <-time.After(100 * time.Millisecond):
				}
				a.note(clientRecord("acme/1.0"))
				close(writerDone)
			}
			select {
			case <-stopped:
			case <-time.After(30 * time.Second):
				require.Fail(t, "still waiting")
			}
			var n int64
			require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "acme").Count(&n).Error)
			assert.Equal(t, returns, n == 1)
		})
	}
}

// Handlers start and stop while records arrive (run with -race).
func TestAgentTypes_StartStopWhileRecording(t *testing.T) {
	was := agentTypesFlush
	agentTypesFlush = time.Millisecond
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	require.NoError(t, models.EnsureAgentTypes(db))
	for i := range 5 {
		h := edgeBatchHandler(t, db, WithAgentTypeCatalog())
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					h.RecordChatRecord(context.Background(), agentRecord("acme-cli", "1.0", authidentity.AgentTypeDeclared))
					h.agentTypes.note(clientRecord("other/1.0"))
				}
			}()
		}
		if i%2 == 0 {
			h.Stop()
		}
		wg.Wait()
		h.Stop()
	}
}

func TestAgentTypes_PurgesByItself(t *testing.T) {
	was := agentTypesFlush
	agentTypesFlush = 10 * time.Millisecond
	t.Cleanup(func() { agentTypesFlush = was })
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.CatalogAgentType{}, &models.AgentPolicyAssignment{}, &models.AgentPolicyGroupAssignment{}, &models.SessionCap{}, &models.WorkUnit{}))
	old := time.Now().UTC().Add(-models.DiscoveredAgentTypeRetention - time.Hour)
	require.NoError(t, db.Create(&models.CatalogAgentType{ID: "gone", Kind: models.AgentTypeKindCodingAgent, Name: "gone",
		Status: models.AgentTypeStatusDiscovered, LastSeenAt: &old}).Error)
	edgeBatchHandler(t, db, WithAgentTypeCatalog())
	require.Eventually(t, func() bool {
		var n int64
		return db.Model(&models.CatalogAgentType{}).Where("id = ?", "gone").Count(&n).Error == nil && n == 0
	}, 10*time.Second, 5*time.Millisecond)
}

func TestAgentTypes_PurgesWhatIsNoLongerSeen(t *testing.T) {
	h, db := agentTypesHandler(t)
	a := h.agentTypes
	old := time.Now().UTC().Add(-models.DiscoveredAgentTypeRetention - time.Hour)
	for _, id := range []string{"gone", "back"} {
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id,
			Status: models.AgentTypeStatusDiscovered, LastSeenAt: &old}).Error)
	}
	listed := func() (ids []string) {
		t.Helper()
		require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("status = ?", models.AgentTypeStatusDiscovered).Order("id").Pluck("id", &ids).Error)
		return ids
	}
	// While what was seen cannot be written, nothing is removed.
	a.note(clientRecord("back/1.0"))
	require.NoError(t, db.Exec("ALTER TABLE agent_types RENAME TO away").Error)
	a.flush(context.Background())
	require.NoError(t, db.Exec("ALTER TABLE away RENAME TO agent_types").Error)
	a.purge(context.Background())
	assert.Equal(t, []string{"back", "gone"}, listed())

	a.flush(context.Background())
	a.purge(context.Background())
	assert.Equal(t, []string{"back"}, listed())

	// Not on every flush.
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: "back"}).Update("last_seen_at", old).Error)
	a.purge(context.Background())
	assert.Equal(t, []string{"back"}, listed())
	a.purged = time.Now().Add(-agentTypesPurge)
	a.purge(context.Background())
	assert.Empty(t, listed())
}

func TestAgentTypes_FailedWritesAreLoggedOnce(t *testing.T) {
	was := logger.Log.Logger()
	t.Cleanup(func() { logger.Use(was) })
	h, db := agentTypesHandler(t)
	h.Stop() // the workers log too
	var logged bytes.Buffer
	logger.Use(zerolog.New(&logged))
	outage := func() {
		t.Helper()
		require.NoError(t, db.Exec("ALTER TABLE agent_types RENAME TO away").Error)
		for range 3 {
			h.agentTypes.note(clientRecord("acme/1.0"))
			h.agentTypes.flush(context.Background())
		}
		require.NoError(t, db.Exec("ALTER TABLE away RENAME TO agent_types").Error)
		h.agentTypes.flush(context.Background())
	}
	outage()
	assert.Equal(t, 1, strings.Count(logged.String(), "Seen agent types not written"))
	outage()
	assert.Equal(t, 2, strings.Count(logged.String(), "Seen agent types not written"), "each outage")
}

// An edge's record can declare what no request's header could. It belongs to
// no type, so no type's version rules apply.
func TestAgentTypes_ImpossibleDeclaredIDIsNotFlagged(t *testing.T) {
	h, db := agentTypesHandler(t)
	require.NoError(t, db.Model(&models.CatalogAgentType{ID: models.AgentTypeCodex}).Update("min_version", "2.0.0").Error)
	h.agentTypes.refresh(context.Background())
	for id, want := range map[string]models.AgentVersionFlag{"codex": models.AgentVersionBelowMin, "codex-": models.AgentVersionBelowMin, "Codex": "", " codex": "", "codex\n": ""} {
		rec := agentRecord(id, "1.0.0", authidentity.AgentTypeDeclared)
		h.agentTypes.flag(rec)
		assert.Equal(t, want, rec.AgentVersionFlag, "%q", id)
	}
}
