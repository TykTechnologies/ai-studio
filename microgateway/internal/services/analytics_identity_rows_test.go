package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func identityForTest() models.AnalyticsIdentity {
	return models.AnalyticsIdentity{
		ClientID:                "client-1",
		OnBehalfOfIssuer:        "https://idp.example",
		IdentityContractVersion: "1",
	}
}

func assertRowIdentity(t *testing.T, e database.AnalyticsEvent) {
	t.Helper()
	assert.Equal(t, "alice", e.OnBehalfOf)
	assert.Equal(t, "agent-1", e.ActingAgent)
	assert.Equal(t, "client-1", e.ClientID)
	assert.Equal(t, "https://idp.example", e.OnBehalfOfIssuer)
	assert.True(t, e.AnalyticsIdentity.Recorded())
}

// Every way a chat record or proxy log becomes a row keeps its identity:
// standalone chat records, and both batch paths.
func TestAnalyticsRowsKeepTheRecordIdentity(t *testing.T) {
	record := func() *models.LLMChatRecord {
		return &models.LLMChatRecord{
			AppID: 7, LLMID: 1, Name: "m", TotalTokens: 3, TimeStamp: time.Now(),
			OnBehalfOf: "alice", ActingAgent: "agent-1", AnalyticsIdentity: identityForTest(),
		}
	}

	t.Run("standalone chat record", func(t *testing.T) {
		db, wdb := openWriterTestDB(t)
		h := NewMicrogatewaAnalyticsHandler(wdb, nil, nil, nil)
		h.RecordChatRecord(context.Background(), record())

		var events []database.AnalyticsEvent
		require.NoError(t, db.Find(&events).Error)
		require.Len(t, events, 1)
		assertRowIdentity(t, events[0])
	})

	t.Run("chat record batch", func(t *testing.T) {
		db, wdb := openWriterTestDB(t)
		h := NewMicrogatewaAnalyticsHandler(wdb, nil, nil, nil)
		h.processChatRecordsBatchSync([]*models.LLMChatRecord{record()})

		var events []database.AnalyticsEvent
		require.NoError(t, db.Find(&events).Error)
		require.Len(t, events, 1)
		assertRowIdentity(t, events[0])
	})

	t.Run("proxy log batch", func(t *testing.T) {
		db, wdb := openWriterTestDB(t)
		h := NewMicrogatewaAnalyticsHandler(wdb, nil, nil, nil)
		h.processProxyLogsBatchSync([]*models.ProxyLog{{
			AppID: 7, ResponseCode: 200, TimeStamp: time.Now(),
			OnBehalfOf: "alice", ActingAgent: "agent-1", AnalyticsIdentity: identityForTest(),
		}})

		var events []database.AnalyticsEvent
		require.NoError(t, db.Find(&events).Error)
		require.Len(t, events, 1)
		assertRowIdentity(t, events[0])
	})

	// A proxied exchange whose chat record carries no identity keeps the
	// proxy log's.
	t.Run("exchange keeps the proxy log identity", func(t *testing.T) {
		db, wdb := openWriterTestDB(t)
		h := NewMicrogatewaAnalyticsHandler(wdb, nil, nil, nil)
		h.RecordExchange(context.Background(), &models.ProxyLog{
			AppID: 7, ResponseCode: 200, TimeStamp: time.Now(),
			OnBehalfOf: "alice", ActingAgent: "agent-1", AnalyticsIdentity: identityForTest(),
		}, &models.LLMChatRecord{AppID: 7, LLMID: 1, TotalTokens: 3, TimeStamp: time.Now()})

		var events []database.AnalyticsEvent
		require.NoError(t, db.Find(&events).Error)
		require.Len(t, events, 1)
		assertRowIdentity(t, events[0])
	})
}

// A standalone chat record (a guardrail judge's call) hands its identity
// to the data collection plugins, so the hub's copy has it too.
func TestStandaloneAnalyticsDataCarriesTheIdentity(t *testing.T) {
	ic := &authidentity.IdentityContext{AppID: 7, AgentID: "7"}
	data := standaloneAnalyticsData(&models.LLMChatRecord{
		AppID: 7, OnBehalfOf: "alice", ActingAgent: "agent-1", Identity: ic,
	}, "req-1")
	assert.Equal(t, "alice", data.OnBehalfOf)
	assert.Equal(t, "agent-1", data.ActingAgent)
	assert.Same(t, ic, data.Identity)
	assert.Equal(t, "req-1", data.RequestID)
}
