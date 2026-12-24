package grpc

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// An edge from before agent_identity_v1 sends none of the agent call
// fields: its records are stored as before, with nothing known about the
// call's session.
func TestSendAnalyticsPulse_OlderEdgeWithoutAgentCall(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)

	resp, err := server.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 1,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "r1", AppId: 1, LlmId: 1, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				RequestTokens: 10, ResponseTokens: 5, TotalTokens: 15, Cost: 100, Timestamp: timestamppb.New(time.Now())},
		},
	})
	require.NoError(t, err)
	require.True(t, resp.Success)

	var rec models.LLMChatRecord
	require.Eventually(t, func() bool { return db.First(&rec).Error == nil }, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, 15, rec.TotalTokens)
	assert.Equal(t, 100.0, rec.Cost)
	assert.Equal(t, models.AgentCall{}, rec.AgentCall)
	assert.Empty(t, rec.AgentTypeID)
	assert.Empty(t, rec.SessionID)
}

// The agent call fields survive the wire, and reasoning tokens keep zero
// apart from not reported.
func TestAnalyticsEvent_AgentCallOnTheWire(t *testing.T) {
	in := &pb.AnalyticsEvent{TurnId: "t1", ParentSessionId: "p1", RequestClass: "subagent", Autonomy: "autonomous",
		ReasoningTokens: proto.Uint32(0), AgentTypeMismatch: "unknown", SessionBinding: "inferred"}
	raw, err := proto.Marshal(in)
	require.NoError(t, err)
	var out pb.AnalyticsEvent
	require.NoError(t, proto.Unmarshal(raw, &out))
	assert.True(t, proto.Equal(in, &out), "%v", &out)
	require.NotNil(t, out.ReasoningTokens)
	assert.Nil(t, (&pb.AnalyticsEvent{}).ReasoningTokens)
}

func agentIdentityProto(user uint32, session string) *pb.IdentityContextProto {
	return authidentitypb.ToProto(&authidentity.IdentityContext{
		AppID: 1, UserID: uint(user), SessionID: session, CredentialType: authidentity.CredentialAPIKey,
		AgentType:     &authidentity.AgentType{ID: "opencode", Version: "2.6.6", Source: authidentity.AgentTypeDetected},
		ManagedPolicy: &authidentity.ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab", Verification: authidentity.VerificationDeclared},
	})
}

// A current edge's agent call reaches the chat record and its session, on
// both ingestion paths, and a pulse sent again adds nothing.
func TestSendAnalyticsPulse_AgentCall(t *testing.T) {
	for _, bootID := range []string{"", "boot-1"} {
		t.Run("boot="+bootID, func(t *testing.T) {
			db := setupPulseTestDB(t)
			require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
			server := setupControlServer(t, db)
			event := func(id, session, parent string) *pb.AnalyticsEvent {
				return &pb.AnalyticsEvent{RequestId: id, AppId: 1, LlmId: 11, ModelName: "gpt-6", Vendor: "openai", StatusCode: 200,
					RequestTokens: 10, ResponseTokens: 5, TotalTokens: 15, Cost: 100, Timestamp: timestamppb.New(time.Now()),
					Identity: agentIdentityProto(2, session), TurnId: "t1", ParentSessionId: parent, RequestClass: "subagent",
					Autonomy: "unknown", ReasoningTokens: proto.Uint32(3), SessionBinding: "inferred"}
			}
			old := event("r3", "mine", "")
			old.SessionBinding = "" // took it from X-Tyk-Session-Id
			pulse := &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 3, BootId: bootID,
				AnalyticsEvents: []*pb.AnalyticsEvent{event("r1", "root", ""), event("r2", "child", "root"), old}}
			sends := 1
			if bootID != "" {
				sends = 2 // the acknowledgement was lost
			}
			for range sends {
				resp, err := server.SendAnalyticsPulse(requestCtx("test"), pulse)
				require.NoError(t, err)
				require.True(t, resp.Success)
			}

			units := map[string]models.WorkUnit{}
			require.Eventually(t, func() bool {
				var all []models.WorkUnit
				if db.Find(&all).Error != nil {
					return false
				}
				for _, u := range all {
					units[u.ExternalKey] = u
				}
				return len(all) == 3 && units["child"].ParentID != nil
			}, 5*time.Second, 20*time.Millisecond)
			assert.Equal(t, units["root"].ID, *units["child"].ParentID)
			assert.Equal(t, models.WorkUnitInferred, units["root"].BindingSource)
			assert.Equal(t, models.WorkUnitAsserted, units["mine"].BindingSource)
			assert.EqualValues(t, 2, units["root"].UserID)

			usage, err := models.SessionUsages(db, []uint{units["root"].ID})
			require.NoError(t, err)
			require.Len(t, usage, 1)
			assert.EqualValues(t, 2, usage[0].Calls)
			assert.EqualValues(t, 6, usage[0].ReasoningTokens)
			assert.EqualValues(t, 30, usage[0].TotalTokens, "reasoning tokens are not added")
			assert.Equal(t, 200.0, usage[0].Cost)

			three := 3
			var rec models.LLMChatRecord
			require.NoError(t, db.First(&rec, "session_id = ?", "child").Error)
			assert.Equal(t, models.AgentCall{TurnID: "t1", ParentSessionID: "root", RequestClass: models.RequestClassSubagent,
				Autonomy: models.AutonomyUnknown, ReasoningTokens: &three, ManagedPolicyChecksum: "sha256:ab"}, rec.AgentCall)
			assert.Equal(t, "opencode", rec.AgentTypeID)
			assert.Equal(t, "2.6.6", rec.AgentTypeVersion)
			assert.Equal(t, "detected", rec.AgentTypeSource)
		})
	}
}

// Edge values are untrusted: what is too long is cut, what is not a known
// value is dropped, and reasoning stays within the response tokens.
func TestEdgeAgentCall_Untrusted(t *testing.T) {
	long := strings.Repeat("x", 5000)
	id := &authidentity.IdentityContext{SessionID: "s", ManagedPolicy: &authidentity.ManagedPolicy{ID: "p", Checksum: long}}
	got := edgeAgentCall(&pb.AnalyticsEvent{TurnId: "a\x00" + long, ParentSessionId: long, RequestClass: "root", Autonomy: long,
		AgentTypeMismatch: "verified", ResponseTokens: 5, ReasoningTokens: proto.Uint32(4_000_000_000), SessionBinding: "synced"}, id)
	five := 5
	assert.LessOrEqual(t, len(got.TurnID), 255)
	assert.NotContains(t, got.TurnID, "\x00")
	assert.LessOrEqual(t, len(got.ParentSessionID), 255)
	assert.LessOrEqual(t, len(got.ManagedPolicyChecksum), 128)
	got.TurnID, got.ParentSessionID, got.ManagedPolicyChecksum = "", "", ""
	assert.Equal(t, models.AgentCall{ReasoningTokens: &five, SessionBinding: models.WorkUnitAsserted}, got)
}
