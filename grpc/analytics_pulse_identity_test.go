package grpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Who an edge request was for and the agent that made it, when an edge auth
// plugin said, land on the hub's proxy log and chat record.
func TestSendAnalyticsPulse_IdentityPersisted(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)

	pulse := &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 1,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "r1", AppId: 1, LlmId: 1, UserId: 3, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				Timestamp: timestamppb.New(time.Now()), OnBehalfOf: "alice@example.com", ActingAgent: "agent-7"},
		},
	}
	resp, err := server.SendAnalyticsPulse(requestCtx("test"), pulse)
	require.NoError(t, err)
	require.True(t, resp.Success)

	require.Eventually(t, func() bool {
		var n int64
		db.Model(&models.LLMChatRecord{}).Count(&n)
		return n == 1
	}, 5*time.Second, 50*time.Millisecond)

	var log models.ProxyLog
	require.NoError(t, db.First(&log).Error)
	assert.Equal(t, "alice@example.com", log.OnBehalfOf)
	assert.Equal(t, "agent-7", log.ActingAgent)
	assert.Equal(t, uint(3), log.UserID, "the user id stays the App owner")

	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	assert.Equal(t, "alice@example.com", rec.OnBehalfOf)
	assert.Equal(t, "agent-7", rec.ActingAgent)
}

// An edge's identity context reaches the hub's proxy log, bounded: the
// derived values are recomputed, so an edge cannot raise the assurance
// level.
func TestSendAnalyticsPulse_IdentityContext(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)
	rec := &identityRecorder{}

	pulse := &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 2,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "r1", AppId: 1, LlmId: 1, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				Timestamp: timestamppb.New(time.Now()), OnBehalfOf: "alice@example.com", ActingAgent: "agent-7",
				Identity: &pb.IdentityContextProto{
					ContractVersion: "1", AppId: 1, CredentialType: "api_key", Assurance: "attested",
					Subject: &pb.IdentityPrincipalProto{Id: "alice@example.com", Verification: "asserted"},
					Actor:   &pb.IdentityPrincipalProto{Id: "agent-7", Verification: "verified"},
				}},
			{RequestId: "r2", AppId: 1, LlmId: 1, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				Timestamp: timestamppb.New(time.Now())},
		},
	}
	resp, err := server.SendAnalyticsPulse(analytics.WithHandler(requestCtx("test"), rec), pulse)
	require.NoError(t, err)
	require.True(t, resp.Success)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Len(t, rec.got, 2)
	id := rec.got[0].Identity
	require.NotNil(t, id)
	assert.Equal(t, "alice@example.com", id.Subject.ID)
	assert.Equal(t, authidentity.VerificationAsserted, id.Subject.Verification)
	assert.Equal(t, "agent-7", id.Actor.ID)
	assert.Equal(t, authidentity.AssuranceKey, id.Assurance(), "the edge's derived values are not believed")
	assert.Equal(t, "alice@example.com", rec.got[0].OnBehalfOf, "the old fields stay populated")
	assert.Nil(t, rec.got[1].Identity, "an event with no context has none")
}

// identityRecorder keeps the proxy logs a pulse records.
type identityRecorder struct {
	pulseRecorder
	got []*models.ProxyLog
}

func (r *identityRecorder) RecordProxyLogsBatch(_ context.Context, ls []*models.ProxyLog) {
	r.mu.Lock()
	r.got = append(r.got, ls...)
	r.mu.Unlock()
}

// An edge's identity context is stored as the section 9 fields on the hub's
// proxy log and chat record, from the bounded context (the edge's derived
// values are recomputed), and its on_behalf_of and acting_agent are bounded
// to their columns.
func TestSendAnalyticsPulse_IdentityFieldsPersisted(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)
	long := strings.Repeat("a", 300)

	pulse := &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 1,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "r1", AppId: 7, LlmId: 1, UserId: 3, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				Timestamp: timestamppb.New(time.Now()), OnBehalfOf: long, ActingAgent: "client-a",
				Identity: &pb.IdentityContextProto{
					ContractVersion: "1", AppId: 7, AgentId: "7", UserId: 118, CredentialType: "jwt", Assurance: "attested",
					DelegationDepth: 9, DelegationMode: "as_self", SessionId: "s-1",
					Subject: &pb.IdentityPrincipalProto{Iss: "https://idp.example", Id: long, Verification: "verified"},
					Actor:   &pb.IdentityPrincipalProto{Id: "support-bot", Verification: "verified"},
					// As every edge with the identity context sends them.
					PriorActors: []*pb.IdentityPrincipalProto{{Iss: "https://idp.example", Id: "orchestrator"}, {Id: "root-bot"}},
					ClientId:    "client-a",
					AgentType:   &pb.IdentityAgentTypeProto{Id: "claude_code", Version: "2.3.1", Source: "registry"},
				}},
		},
	}
	resp, err := server.SendAnalyticsPulse(requestCtx("test"), pulse)
	require.NoError(t, err)
	require.True(t, resp.Success)
	require.Eventually(t, func() bool {
		var n int64
		db.Model(&models.LLMChatRecord{}).Count(&n)
		return n == 1
	}, 5*time.Second, 50*time.Millisecond)

	var log models.ProxyLog
	require.NoError(t, db.First(&log).Error)
	var rec models.LLMChatRecord
	require.NoError(t, db.First(&rec).Error)
	for _, f := range []models.AnalyticsIdentity{log.AnalyticsIdentity, rec.AnalyticsIdentity} {
		require.NotNil(t, f.AgentID)
		assert.Equal(t, uint(7), *f.AgentID)
		require.NotNil(t, f.IdentityUserID)
		assert.Equal(t, uint(118), *f.IdentityUserID)
		assert.Equal(t, "delegated", f.Assurance, "derived on the hub, not the edge's attested")
		assert.Equal(t, "on_behalf_of", f.DelegationMode)
		require.NotNil(t, f.DelegationDepth)
		assert.Equal(t, 3, *f.DelegationDepth, "not the edge's 9")
		require.NotNil(t, f.PriorActors)
		assert.Equal(t, `[{"iss":"https://idp.example","id":"orchestrator"},{"id":"root-bot"}]`, *f.PriorActors)
		assert.Equal(t, "https://idp.example", f.OnBehalfOfIssuer)
		assert.Equal(t, "client-a", f.ClientID)
		assert.Equal(t, "claude_code", f.AgentTypeID)
		assert.Equal(t, "s-1", f.SessionID)
		assert.Equal(t, "1", f.IdentityContractVersion)
	}
	assert.Equal(t, uint(3), rec.UserID, "user_id stays the App owner")
	assert.Equal(t, models.BoundTraceIdentity(long), log.OnBehalfOf)
	assert.Equal(t, models.BoundTraceIdentity(long), rec.OnBehalfOf)
}
