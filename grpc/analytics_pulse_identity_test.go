package grpc

import (
	"context"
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
