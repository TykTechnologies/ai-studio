package analytics

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func identityCtx(ic authidentity.IdentityContext) context.Context {
	return authidentity.With(context.Background(), &authidentity.Identity{IdentityContext: ic, Method: authidentity.MethodToken})
}

// A personal key: the identity's user is the App owner, so identity_user_id
// and user_id agree.
func TestRecordExchange_IdentityFields_PersonalKey(t *testing.T) {
	withHandler(t, &pairHandler{})
	ctx := identityCtx(authidentity.IdentityContext{
		AppID: 5, UserID: 11, CredentialType: authidentity.CredentialAPIKey,
		Subject: &authidentity.Principal{ID: "11", Verification: authidentity.VerificationVerified},
	})
	log := &models.ProxyLog{AppID: 5, UserID: 11}
	rec := &models.LLMChatRecord{AppID: 5, UserID: 11}
	RecordExchange(ctx, log, rec)

	for _, f := range []models.AnalyticsIdentity{log.AnalyticsIdentity, rec.AnalyticsIdentity} {
		require.NotNil(t, f.IdentityUserID)
		assert.Equal(t, uint(11), *f.IdentityUserID)
		assert.Equal(t, "key", f.Assurance)
		assert.Equal(t, "api_key", f.CredentialType)
		assert.Equal(t, "on_behalf_of", f.DelegationMode)
		assert.Nil(t, f.AgentID)
		assert.Equal(t, "1", f.IdentityContractVersion)
	}
	assert.Equal(t, rec.UserID, *rec.IdentityUserID)
}

// An agent App carrying a resolved human subject: user_id stays the agent
// App's owner, identity_user_id is the subject's user, agent_id the agent
// App.
func TestRecordExchange_IdentityFields_AgentAppWithSubject(t *testing.T) {
	withHandler(t, &pairHandler{})
	ctx := identityCtx(authidentity.IdentityContext{
		AppID: 7, AgentID: "7", UserID: 118, CredentialType: authidentity.CredentialJWT,
		Subject:   &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified},
		Client:    &authidentity.Client{ID: "client-a"},
		AgentType: &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeRegistry},
		SessionID: "s-1",
	})
	log := &models.ProxyLog{AppID: 7, UserID: 3}
	rec := &models.LLMChatRecord{AppID: 7, UserID: 3}
	RecordExchange(ctx, log, rec)

	assert.Equal(t, uint(3), rec.UserID, "user_id stays the App owner")
	require.NotNil(t, rec.IdentityUserID)
	assert.Equal(t, uint(118), *rec.IdentityUserID)
	require.NotNil(t, rec.AgentID)
	assert.Equal(t, uint(7), *rec.AgentID)
	assert.Equal(t, "alice", rec.OnBehalfOf)
	assert.Equal(t, "client-a", rec.ActingAgent, "acting_agent falls back to the client (R4)")
	assert.Equal(t, "client-a", rec.ClientID)
	assert.Empty(t, rec.ActingAgentIssuer, "a client has no issuer")
	assert.Equal(t, "https://idp.example", rec.OnBehalfOfIssuer)
	assert.Equal(t, "delegated", rec.Assurance)
	assert.Equal(t, "claude_code", rec.AgentTypeID)
	assert.Equal(t, "registry", rec.AgentTypeSource)
	assert.Equal(t, "s-1", rec.SessionID)
	assert.Equal(t, log.AnalyticsIdentity, rec.AnalyticsIdentity)

	e := models.NewProxyLogResponse(*log).Attributes
	require.NotNil(t, e.Identity)
	assert.Equal(t, "118", e.Identity.UserID)
	assert.Equal(t, uint(3), e.UserID)
	assert.Equal(t, "7", e.Identity.AgentID)
}

// The hub ingesting an edge's records has no identity on its context: the
// proxy log's identity context gives the fields, and the chat record gets
// the log's. A writer's own fields are kept.
func TestRecordExchange_IdentityFields_FromLogContext(t *testing.T) {
	withHandler(t, &pairHandler{})
	log := &models.ProxyLog{AppID: 7, Identity: &authidentity.IdentityContext{AppID: 7, AgentID: "7", CredentialType: authidentity.CredentialAppSecret}}
	rec := &models.LLMChatRecord{AppID: 7}
	RecordExchange(context.Background(), log, rec)
	require.NotNil(t, rec.AgentID)
	assert.Equal(t, uint(7), *rec.AgentID)
	assert.Equal(t, "key", rec.Assurance)

	preset := models.NewAnalyticsIdentity(&authidentity.IdentityContext{AgentID: "9"})
	log2 := &models.ProxyLog{AppID: 7, AnalyticsIdentity: preset, Identity: &authidentity.IdentityContext{AgentID: "7"}}
	RecordProxyLog(context.Background(), log2)
	assert.Equal(t, uint(9), *log2.AgentID, "fields a writer set are kept")

	// No identity at all: no fields.
	log3 := &models.ProxyLog{AppID: 1}
	rec3 := &models.LLMChatRecord{AppID: 1}
	RecordExchange(context.Background(), log3, rec3)
	assert.False(t, log3.AnalyticsIdentity.Recorded())
	assert.False(t, rec3.AnalyticsIdentity.Recorded())
	assert.Nil(t, models.NewProxyLogResponse(*log3).Attributes.Identity)
}

// A chat record written on its own gets the fields from the context.
func TestRecordChatRecord_IdentityFields(t *testing.T) {
	withHandler(t, &pairHandler{})
	rec := &models.LLMChatRecord{AppID: 7}
	RecordChatRecord(identityCtx(authidentity.IdentityContext{AppID: 7, AgentID: "7", CredentialType: authidentity.CredentialAppSecret}), rec)
	require.NotNil(t, rec.AgentID)
	assert.Equal(t, uint(7), *rec.AgentID)
	require.NotNil(t, rec.Identity, "the context travels with it to the edge pulse")
	assert.Equal(t, "7", rec.Identity.AgentID)
}

// on_behalf_of and acting_agent have no length limit in a token: they are
// stored bounded (midsommar-clean-znqr.86), on Studio and hub-ingested rows.
func TestRecordExchange_BoundsOnBehalfOfAndActingAgent(t *testing.T) {
	withHandler(t, &pairHandler{})
	long := strings.Repeat("s", 300)
	ctx := identityCtx(authidentity.IdentityContext{
		AppID:   1,
		Subject: &authidentity.Principal{ID: long, Verification: authidentity.VerificationVerified},
		Actor:   &authidentity.Principal{ID: long + "a", Verification: authidentity.VerificationVerified},
	})
	log := &models.ProxyLog{AppID: 1}
	rec := &models.LLMChatRecord{AppID: 1}
	RecordExchange(ctx, log, rec)
	for _, v := range []string{log.OnBehalfOf, log.ActingAgent, rec.OnBehalfOf, rec.ActingAgent} {
		assert.LessOrEqual(t, len(v), 255)
	}
	assert.Equal(t, models.BoundTraceIdentity(long), rec.OnBehalfOf)
	assert.NotEqual(t, rec.OnBehalfOf, rec.ActingAgent)

	// A writer's own value (the hub, an edge's) is bounded too.
	edgeLog := &models.ProxyLog{AppID: 1, OnBehalfOf: long}
	RecordProxyLog(context.Background(), edgeLog)
	assert.Equal(t, models.BoundTraceIdentity(long), edgeLog.OnBehalfOf)
}

// A tool call made by an authenticated gateway request records its App and
// identity; one with none (chat) records nothing.
func TestStampToolCallIdentity(t *testing.T) {
	rec := &models.ToolCallRecord{}
	stampToolCallIdentity(identityCtx(authidentity.IdentityContext{
		AppID: 7, AgentID: "7", CredentialType: authidentity.CredentialAppSecret,
		Subject: &authidentity.Principal{ID: strings.Repeat("u", 300), Verification: authidentity.VerificationAsserted},
	}), rec)
	require.NotNil(t, rec.AppID)
	assert.Equal(t, uint(7), *rec.AppID)
	require.NotNil(t, rec.AgentID)
	assert.Equal(t, "asserted", rec.SubjectVerification)
	assert.LessOrEqual(t, len(rec.OnBehalfOf), 255)

	none := &models.ToolCallRecord{}
	stampToolCallIdentity(context.Background(), none)
	assert.Nil(t, none.AppID)
	assert.False(t, none.AnalyticsIdentity.Recorded())
}

// legacyIdentityChatRecord is llm_chat_records before the section 9 fields.
type legacyIdentityChatRecord struct {
	ID         uint `gorm:"primaryKey"`
	AppID      uint
	UserID     uint
	OnBehalfOf string `gorm:"size:255"`
	Cost       float64
	Currency   string
	TimeStamp  time.Time
}

func (legacyIdentityChatRecord) TableName() string { return "llm_chat_records" }

// The fields round-trip through the database, old rows read with none
// (NULL), and the identity usage report groups and filters by agent_id,
// user_id (identity_user_id) and agent_type_id.
func assertIdentityFieldsStored(t *testing.T, db *gorm.DB) {
	t.Helper()
	day := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, db.AutoMigrate(&legacyIdentityChatRecord{}))
	require.NoError(t, db.Create(&legacyIdentityChatRecord{AppID: 1, UserID: 3, OnBehalfOf: "old", Cost: 10000, Currency: "USD", TimeStamp: day}).Error)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.ProxyLog{}, &models.ToolCallRecord{}, &models.UsageDaily{}, &models.UsageDailyState{}))

	agentCtx := &authidentity.IdentityContext{
		AppID: 7, AgentID: "7", UserID: 118, CredentialType: authidentity.CredentialJWT,
		Subject:   &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified},
		Client:    &authidentity.Client{ID: "client-a"},
		AgentType: &authidentity.AgentType{ID: "claude_code", Version: "2.3.1", Source: authidentity.AgentTypeToken},
	}
	keyCtx := &authidentity.IdentityContext{AppID: 5, UserID: 11, CredentialType: authidentity.CredentialAPIKey}
	recs := []models.LLMChatRecord{
		{AppID: 7, UserID: 3, Cost: 20000, Currency: "USD", TotalTokens: 5, TimeStamp: day, OnBehalfOf: "alice", AnalyticsIdentity: models.NewAnalyticsIdentity(agentCtx)},
		{AppID: 7, UserID: 3, Cost: 20000, Currency: "USD", TotalTokens: 5, TimeStamp: day, OnBehalfOf: "alice", AnalyticsIdentity: models.NewAnalyticsIdentity(agentCtx)},
		{AppID: 5, UserID: 11, Cost: 10000, Currency: "USD", TotalTokens: 7, TimeStamp: day, AnalyticsIdentity: models.NewAnalyticsIdentity(keyCtx)},
	}
	require.NoError(t, db.Create(&recs).Error)
	require.NoError(t, db.Create(&models.ProxyLog{AppID: 7, TimeStamp: day, AnalyticsIdentity: models.NewAnalyticsIdentity(agentCtx)}).Error)
	require.NoError(t, db.Create(&models.ToolCallRecord{Name: "op", TimeStamp: day, AnalyticsIdentity: models.NewAnalyticsIdentity(agentCtx)}).Error)

	var stored models.LLMChatRecord
	require.NoError(t, db.First(&stored, recs[0].ID).Error)
	assert.Equal(t, recs[0].AnalyticsIdentity, stored.AnalyticsIdentity)
	var old models.LLMChatRecord
	require.NoError(t, db.Where("on_behalf_of = ?", "old").First(&old).Error)
	assert.False(t, old.AnalyticsIdentity.Recorded())
	assert.Nil(t, old.AgentID)
	assert.Nil(t, old.IdentityUserID)
	var pl models.ProxyLog
	require.NoError(t, db.First(&pl).Error)
	assert.Equal(t, uint(7), *pl.AgentID)
	var tc models.ToolCallRecord
	require.NoError(t, db.First(&tc).Error)
	assert.Equal(t, "claude_code", tc.AgentTypeID)

	from, to := day.Add(-time.Hour), day.Add(time.Hour)
	byAgent, err := GetIdentityUsage(db, from, to, IdentityGroupAgent, IdentityUsageFilter{})
	require.NoError(t, err)
	require.Len(t, byAgent.Rows, 2)
	assert.Equal(t, "7", *byAgent.Rows[0].Key)
	assert.Equal(t, int64(2), byAgent.Rows[0].Requests)
	assert.InDelta(t, 4.0, byAgent.Rows[0].Cost, 1e-9)
	assert.Nil(t, byAgent.Rows[1].Key, "records of other Apps, and old rows, have no agent")
	assert.Equal(t, int64(2), byAgent.Rows[1].Requests)

	byUser, err := GetIdentityUsage(db, from, to, IdentityGroupUser, IdentityUsageFilter{})
	require.NoError(t, err)
	keys := map[string]int64{}
	for _, r := range byUser.Rows {
		k := "<nil>"
		if r.Key != nil {
			k = *r.Key
		}
		keys[k] = r.Requests
	}
	assert.Equal(t, map[string]int64{"118": 2, "11": 1, "<nil>": 1}, keys, "user_id is the resolved user, not the App owner (3)")

	byType, err := GetIdentityUsage(db, from, to, IdentityGroupAgentType, IdentityUsageFilter{})
	require.NoError(t, err)
	require.NotEmpty(t, byType.Rows)
	types := map[string]int64{}
	for _, r := range byType.Rows {
		k := "<nil>"
		if r.Key != nil {
			k = *r.Key
		}
		types[k] = r.Requests
	}
	assert.Equal(t, map[string]int64{"claude_code": 2, "<nil>": 2}, types, "an empty agent type is none")

	uid, agent, ct := uint(118), uint(7), "claude_code"
	for _, f := range []IdentityUsageFilter{{UserID: &uid}, {AgentID: &agent}, {AgentTypeID: &ct}} {
		got, err := GetIdentityUsage(db, from, to, IdentityGroupAgent, f)
		require.NoError(t, err)
		require.Len(t, got.Rows, 1)
		assert.Equal(t, int64(2), got.Rows[0].Requests)
	}
	_, err = GetIdentityUsage(db, from, to, "user_id; DROP TABLE x", IdentityUsageFilter{})
	assert.Error(t, err)
}

// A guardrail's judge call has the identity of the request it judged, but is
// the judge LLM's spend: the report shows only the requests. A row with no
// interaction type is a request.
func TestIdentityUsageLeavesOutJudgeCalls(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.UsageDaily{}, &models.UsageDailyState{}))
	day := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	add := func(typ models.InteractionType, app uint, tokens int, cost float64) *models.LLMChatRecord {
		rec := &models.LLMChatRecord{AppID: app, TotalTokens: tokens, Cost: cost, Currency: "USD", TimeStamp: day, InteractionType: typ}
		agent, user := uint(7), uint(118)
		rec.AgentID, rec.IdentityUserID, rec.AgentTypeID = &agent, &user, "claude_code"
		require.NoError(t, db.Create(rec).Error)
		return rec
	}
	add(models.ProxyInteraction, 7, 5, 20000)
	require.NoError(t, db.Model(add("", 7, 1, 10000)).Update("interaction_type", nil).Error)
	judge := add(models.GuardrailJudgeInteraction, 0, 129, 70000)
	add(models.ContextClassifierInteraction, 0, 129, 70000)

	for groupBy, key := range map[string]string{IdentityGroupAgent: "7", IdentityGroupUser: "118", IdentityGroupAgentType: "claude_code"} {
		got, err := GetIdentityUsage(db, day.Add(-time.Hour), day.Add(time.Hour), groupBy, IdentityUsageFilter{})
		require.NoError(t, err)
		require.Len(t, got.Rows, 1, groupBy)
		assert.Equal(t, IdentityUsageRow{Key: &key, Currency: "USD", Requests: 2, TotalTokens: 6, Cost: 3}, got.Rows[0], groupBy)
	}

	var stored models.LLMChatRecord
	require.NoError(t, db.First(&stored, judge.ID).Error)
	assert.Equal(t, uint(118), *stored.IdentityUserID, "the record still says whose request was judged")
}

// A report holds at most identityUsageMaxRows rows, the most expensive,
// and says when it dropped some: agent types are declared by clients, so
// their number has no bound.
func TestIdentityUsageIsCapped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.UsageDaily{}, &models.UsageDailyState{}))
	old := identityUsageMaxRows
	identityUsageMaxRows = 2
	t.Cleanup(func() { identityUsageMaxRows = old })

	day := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i, typ := range []string{"cheap", "dear", "middle"} {
		rec := models.LLMChatRecord{AppID: 7, Cost: float64([]int{1, 3, 2}[i]) * 10000, Currency: "USD", TimeStamp: day}
		rec.AgentTypeID = typ
		require.NoError(t, db.Create(&rec).Error)
	}
	from, to := day.Add(-time.Hour), day.Add(time.Hour)
	got, err := GetIdentityUsage(db, from, to, IdentityGroupAgentType, IdentityUsageFilter{})
	require.NoError(t, err)
	require.Len(t, got.Rows, 2)
	assert.Equal(t, "dear", *got.Rows[0].Key)
	assert.Equal(t, "middle", *got.Rows[1].Key)
	assert.True(t, got.Truncated)

	identityUsageMaxRows = 3
	got, err = GetIdentityUsage(db, from, to, IdentityGroupAgentType, IdentityUsageFilter{})
	require.NoError(t, err)
	assert.Len(t, got.Rows, 3)
	assert.False(t, got.Truncated)
}

func TestIdentityFieldsStored(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	assertIdentityFieldsStored(t, db)
}

func TestIdentityFieldsStored_Postgres(t *testing.T) {
	assertIdentityFieldsStored(t, postgresSchemaDB(t))
}

// A subject longer than the column fails a Postgres insert unless bounded
// (midsommar-clean-znqr.86): a row recorded through RecordExchange stores.
func TestLongOnBehalfOfStores_Postgres(t *testing.T) {
	db := postgresSchemaDB(t)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.ProxyLog{}))
	withHandler(t, &pairHandler{})
	long := strings.Repeat("ü", 300) // 300 characters, 600 bytes
	ctx := identityCtx(authidentity.IdentityContext{
		AppID:     1,
		Subject:   &authidentity.Principal{Issuer: long, ID: long, Verification: authidentity.VerificationVerified},
		Actor:     &authidentity.Principal{ID: long, Verification: authidentity.VerificationVerified},
		SessionID: long,
	})
	log := &models.ProxyLog{AppID: 1, TimeStamp: time.Now()}
	rec := &models.LLMChatRecord{AppID: 1, TimeStamp: time.Now()}
	RecordExchange(ctx, log, rec)
	require.NoError(t, db.Create(log).Error)
	require.NoError(t, db.Create(rec).Error)
}

// A NUL byte in an identity value (an edge pulse, an IdP claim) is dropped
// before it is stored: Postgres refuses it in text, and one such row would
// fail the whole chat-record batch, losing unrelated spend records
// (midsommar-clean-znqr.111).
func assertNULIdentityStoresBatch(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}, &models.ProxyLog{}))
	withHandler(t, &pairHandler{})
	ctx := identityCtx(authidentity.IdentityContext{
		AppID: 1, SessionID: "s\x00x", CredentialType: authidentity.CredentialJWT,
		Subject:       &authidentity.Principal{Issuer: "https://idp\x00.example", ID: "ali\x00ce", Verification: authidentity.VerificationVerified},
		Actor:         &authidentity.Principal{Issuer: "i\x00ss", ID: "bo\x00t", Verification: authidentity.VerificationVerified},
		Client:        &authidentity.Client{ID: "cli\x00ent"},
		AgentType:     &authidentity.AgentType{ID: "claude\x00code", Version: "1\x00", Source: authidentity.AgentTypeToken},
		ManagedPolicy: &authidentity.ManagedPolicy{ID: "p\x00", Version: "7\x00", Verification: authidentity.VerificationDeclared},
	})
	log := &models.ProxyLog{AppID: 1, TimeStamp: time.Now()}
	bad := &models.LLMChatRecord{AppID: 1, Cost: 1, TimeStamp: time.Now()}
	RecordExchange(ctx, log, bad)
	plain := &models.LLMChatRecord{AppID: 2, Cost: 2, TimeStamp: time.Now()}

	require.NoError(t, db.CreateInBatches([]*models.LLMChatRecord{plain, bad}, 100).Error)
	require.NoError(t, db.Create(log).Error)
	var n int64
	require.NoError(t, db.Model(&models.LLMChatRecord{}).Count(&n).Error)
	assert.Equal(t, int64(2), n, "the batch is stored, unrelated rows included")
	var got models.LLMChatRecord
	require.NoError(t, db.First(&got, bad.ID).Error)
	assert.Equal(t, "alice", got.OnBehalfOf)
	assert.Equal(t, "claudecode", got.AgentTypeID)
	assert.Equal(t, "sx", got.SessionID)
}

func TestNULIdentityStoresBatch(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	assertNULIdentityStoresBatch(t, db)
}

func TestNULIdentityStoresBatch_Postgres(t *testing.T) {
	assertNULIdentityStoresBatch(t, postgresSchemaDB(t))
}
