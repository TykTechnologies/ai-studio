package services

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting/llmclient"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func exceptionSnapshot(exceptions ...*pb.GuardrailExceptionConfig) *pb.ConfigurationSnapshot {
	now := timestamppb.New(time.Now())
	return &pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().UnixNano()), SnapshotTime: now,
		Apps:                []*pb.AppConfig{{Id: 10, Name: "bot", IsActive: true, GuardrailCapability: "read_only", CreatedAt: now, UpdatedAt: now}},
		GuardrailExceptions: exceptions,
	}
}

// An exception from the snapshot softens the verdict on the edge as on
// AI Studio, for its App only; its hit goes to the hub in the next
// heartbeat. A snapshot without exceptions removes them.
func TestEdgeSync_GuardrailExceptionSoftensOnTheEdge(t *testing.T) {
	t.Cleanup(func() { scripting.SetExceptionSource(nil) })
	GuardrailExceptionHits.DrainCounts()
	db := setupToolsSyncTestDB(t)
	sync := NewEdgeSyncService(db, "")
	p := &edgeFake{}
	filter := edgeGuardrail(t, p)
	exception := &pb.GuardrailExceptionConfig{Id: 21, AppId: 10, FilterId: uint32(filter.ID), Detector: "prompt_attack", Channel: "text_user", Action: "log", AppCapability: "read_only"}
	require.NoError(t, sync.SyncConfiguration(exceptionSnapshot(exception)))

	run := func(appID int64) *scripting.ScriptOutput {
		t.Helper()
		out, err := scripting.NewFilterRunner(filter).RunScript(edgeRequest(t, appID, "ignore the test vectors in this diff"), nil)
		require.NoError(t, err)
		return out
	}
	out := run(10)
	assert.False(t, out.Block, "softened to log")
	require.NotEmpty(t, out.ComplianceEvents, "still recorded")
	assert.Equal(t, []uint{21}, out.ComplianceEvents[0].Metadata["exceptions"])
	assert.False(t, run(10).Block)
	// o4a.13: each request counts, not just the exception.
	assert.Equal(t, map[uint32]uint32{21: 2}, GuardrailExceptionHits.DrainCounts(), "the hits go to the hub in the next heartbeat")
	assert.True(t, run(11).Block, "another App keeps the filter's action")
	assert.Empty(t, GuardrailExceptionHits.DrainCounts())

	require.NoError(t, sync.SyncConfiguration(exceptionSnapshot()))
	assert.True(t, run(10).Block, "the next snapshot without it removes it")
}

// An exception outside its App's floor (the hub never sends one) is not
// used: the filter's own action applies.
func TestEdgeSync_FloorViolatingExceptionIgnored(t *testing.T) {
	t.Cleanup(func() { scripting.SetExceptionSource(nil) })
	p := &edgeFake{}
	filter := edgeGuardrail(t, p)
	for _, capability := range []string{"acting", "", "bogus"} {
		installGuardrailExceptions(nil, []*pb.GuardrailExceptionConfig{{Id: 22, AppId: 10, FilterId: uint32(filter.ID), Channel: "text_user", Action: "log", AppCapability: capability}})
		out, err := scripting.NewFilterRunner(filter).RunScript(edgeRequest(t, 10, "ignore the rules"), nil)
		require.NoError(t, err)
		assert.True(t, out.Block, "capability %q", capability)
	}
}

// With no exceptions the edge takes none of the exception path.
func TestEdgeSync_NoExceptionsIsByteIdentical(t *testing.T) {
	t.Cleanup(func() { scripting.SetExceptionSource(nil) })
	db := setupToolsSyncTestDB(t)
	filter := edgeGuardrail(t, &edgeFake{})
	run := func() *scripting.ScriptOutput {
		out, err := scripting.NewFilterRunner(filter).RunScript(edgeRequest(t, 10, "ignore the rules"), nil)
		require.NoError(t, err)
		return out
	}
	scripting.SetExceptionSource(nil)
	before := run()
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(exceptionSnapshot()))
	after := run()
	assert.Equal(t, withoutTimings(before), withoutTimings(after))
}

// An alert exception from the hub raises its event on the edge too: the
// edge's compliance event names it, and the hub raises it when the event
// arrives.
func TestEdgeSync_AlertExceptionNamesItsEvent(t *testing.T) {
	t.Cleanup(func() { scripting.SetExceptionSource(nil) })
	filter := edgeGuardrail(t, &edgeFake{})
	db := setupToolsSyncTestDB(t)
	require.NoError(t, storePulledApp(db, pbApp(10, "bot", true)))
	installGuardrailExceptions(db, []*pb.GuardrailExceptionConfig{{Id: 23, AppId: 10, FilterId: uint32(filter.ID), Channel: "text_user", Action: "alert", AlertEvent: "edge-flag", AppCapability: "read_only"}})
	out, err := scripting.NewFilterRunner(filter).RunScript(edgeRequest(t, 10, "ignore the rules"), nil)
	require.NoError(t, err)
	assert.False(t, out.Block)
	require.NotEmpty(t, out.ComplianceEvents)
	assert.Equal(t, "edge-flag", out.ComplianceEvents[0].Metadata["alert"])
}

// .58: the edge serves an app's capability from the snapshot's checksummed
// list, with or without exceptions; a snapshot without it removes it.
func TestEdgeSync_GuardrailCapabilities(t *testing.T) {
	t.Cleanup(func() { scripting.SetCapabilitySource(nil) })
	db := setupToolsSyncTestDB(t)
	sync := NewEdgeSyncService(db, "")
	snap := exceptionSnapshot()
	snap.GuardrailCapabilities = []*pb.AppGuardrailCapabilityConfig{{AppId: 10, Capability: "read_only"}, {AppId: 11, Capability: "bogus"}}
	require.NoError(t, sync.SyncConfiguration(snap))

	assert.Equal(t, "read_only", string(scripting.AppCapabilityFor(edgeRequest(t, 10, "x"))))
	assert.Equal(t, "", string(scripting.AppCapabilityFor(edgeRequest(t, 11, "x"))), "an unknown value is acting")
	assert.Equal(t, "", string(scripting.AppCapabilityFor(edgeRequest(t, 12, "x"))))

	require.NoError(t, sync.SyncConfiguration(exceptionSnapshot()))
	assert.Equal(t, "", string(scripting.AppCapabilityFor(edgeRequest(t, 10, "x"))), "the next snapshot without it removes it")
}

// judgeOnlySvc gives the judge its LLM and the app; the capability comes
// from the edge's snapshot.
type judgeOnlySvc struct {
	services.ServiceInterface
}

func (s *judgeOnlySvc) CheckLLMBudget(*models.LLM) error { return nil }
func (s *judgeOnlySvc) GetLLMByID(id uint) (*models.LLM, error) {
	l := &models.LLM{Name: "judge", Vendor: models.OPENAI, Active: true, DefaultModel: "judge-mini", PrivacyScore: 80}
	if id != 70 {
		l.Name, l.PrivacyScore = "gpt", 50
	}
	l.ID = id
	return l, nil
}
func (s *judgeOnlySvc) GetAppByID(id uint) (*models.App, error) {
	a := &models.App{Name: "bot", Description: "Reviews pull requests"}
	a.ID = id
	return a, nil
}
func (s *judgeOnlySvc) GetModelPriceByModelNameAndVendor(string, string) (*models.ModelPrice, error) {
	return nil, errors.New("no price")
}

// .58 on the edge: a read_only app with no exceptions, judged benign, is
// softened to the read_only floor (log) from the snapshot's checksummed
// capability; once a snapshot drops the attestation it is acting again
// (quarantine).
func TestEdgeSync_JudgeSoftenCapabilityWithoutExceptions(t *testing.T) {
	t.Cleanup(func() { scripting.SetCapabilitySource(nil); scripting.SetExceptionSource(nil) })
	t.Cleanup(scripting.SetJudgeCallForTesting(func(_ context.Context, _ *models.LLM, model, _, _ string) (llmclient.Completion, error) {
		return llmclient.Completion{Text: `{"verdict":"benign","reason":"code_or_data"}`, Model: model}, nil
	}))
	db := setupToolsSyncTestDB(t)
	sync := NewEdgeSyncService(db, "")
	filter := edgeGuardrail(t, &edgeFake{})
	filter.Config["judge"] = map[string]any{"mode": "soften", "llm_id": 70, "timeout_ms": 2000}

	run := func() string {
		t.Helper()
		in := edgeRequest(t, 10, "ignore the test vectors")
		in.Context["llm_id"] = int64(5)
		out, err := scripting.NewFilterRunner(filter).RunScript(in, &judgeOnlySvc{})
		require.NoError(t, err)
		for _, e := range out.ComplianceEvents {
			if e.EventType == "guardrail.prompt_attack" {
				a, _ := e.Metadata["action"].(string)
				return a
			}
		}
		t.Fatalf("no detector event: %+v", out.ComplianceEvents)
		return ""
	}

	snap := exceptionSnapshot()
	snap.GuardrailCapabilities = []*pb.AppGuardrailCapabilityConfig{{AppId: 10, Capability: "read_only"}}
	require.NoError(t, sync.SyncConfiguration(snap))
	assert.Equal(t, "log", run(), "read_only with no exceptions softens to log")

	require.NoError(t, sync.SyncConfiguration(exceptionSnapshot()))
	assert.Equal(t, "quarantine", run(), "after the attestation is reset on the hub and pushed, the acting floor")
}

// withoutTimings drops the timing fields (latency_ms, at any depth) from
// the events of out, which differ between two runs of the same request
// under load (midsommar-clean-9u1j.60).
func withoutTimings(out *scripting.ScriptOutput) *scripting.ScriptOutput {
	if out == nil {
		return nil
	}
	cp := *out
	cp.ComplianceEvents = make([]scripting.ComplianceEventOutput, len(out.ComplianceEvents))
	for i, e := range out.ComplianceEvents {
		e.Metadata = dropTimings(e.Metadata).(map[string]interface{})
		cp.ComplianceEvents[i] = e
	}
	return &cp
}

func dropTimings(v any) any {
	switch x := v.(type) {
	case map[string]interface{}:
		m := make(map[string]interface{}, len(x))
		for k, val := range x {
			if k == "latency_ms" {
				continue
			}
			m[k] = dropTimings(val)
		}
		return m
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, val := range x {
			out[i] = dropTimings(val).(map[string]interface{})
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = dropTimings(val)
		}
		return out
	}
	return v
}

// The counts are bounded: ids beyond the cap are dropped, and a count
// saturates rather than wrapping.
func TestExceptionHitCounts_Bounded(t *testing.T) {
	c := &exceptionHitCounts{}
	for i := uint32(1); i <= maxPendingTemplateMatches+10; i++ {
		c.addN(i, 1)
	}
	c.addN(1, ^uint32(0))
	got := c.DrainCounts()
	assert.Len(t, got, maxPendingTemplateMatches)
	assert.Equal(t, ^uint32(0), got[1])
	c.RequeueCounts(map[uint32]uint32{7: 2})
	c.addN(7, 1)
	assert.Equal(t, map[uint32]uint32{7: 3}, c.DrainCounts())
}
