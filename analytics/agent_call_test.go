package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

func agentCtx(session string, call *agentident.Call) context.Context {
	id := &authidentity.Identity{IdentityContext: authidentity.IdentityContext{
		AppID: 1, UserID: 2, SessionID: session,
		AgentType:     &authidentity.AgentType{ID: "opencode", Version: "2.6.6", Source: authidentity.AgentTypeDetected},
		ManagedPolicy: &authidentity.ManagedPolicy{ID: "eng", Checksum: "sha256:ab", Verification: authidentity.VerificationDeclared},
	}}
	ctx := authidentity.With(context.Background(), id)
	if call != nil {
		ctx = agentident.WithCall(ctx, call)
	}
	return ctx
}

func TestStampAgentCall(t *testing.T) {
	call := &agentident.Call{Agent: "opencode", SessionID: "s1", TurnID: "t1", ParentSessionID: "p1",
		RequestClass: agentident.ClassSubagent, Autonomy: agentident.AutonomyUnknown}
	stamp := func(ctx context.Context, log *models.ProxyLog) models.AgentCall {
		rec := &models.LLMChatRecord{}
		stampIdentity(ctx, log, rec)
		return rec.AgentCall
	}

	assert.Equal(t, models.AgentCall{TurnID: "t1", ParentSessionID: "p1", RequestClass: models.RequestClassSubagent,
		Autonomy: models.AutonomyUnknown, ManagedPolicyChecksum: "sha256:ab", SessionBinding: models.WorkUnitInferred},
		stamp(agentCtx("s1", call), &models.ProxyLog{}))
	assert.Equal(t, models.WorkUnitAsserted, stamp(agentCtx("mine", call), &models.ProxyLog{}).SessionBinding,
		"X-Tyk-Session-Id, the agent sent no usable id")
	assert.Equal(t, models.AgentCall{ManagedPolicyChecksum: "sha256:ab", SessionBinding: models.WorkUnitAsserted},
		stamp(agentCtx("mine", nil), &models.ProxyLog{}), "a client that is no known agent")
	assert.Empty(t, stamp(agentCtx("", nil), &models.ProxyLog{}).SessionBinding)
	assert.Equal(t, models.AgentCall{}, stamp(agentCtx("s1", call), nil), "a guardrail judge's call")
	assert.Equal(t, models.AgentCall{}, stamp(context.Background(), &models.ProxyLog{}))
}

// Studio's own gateway records the call and its session like an edge's; a
// second user with the same session id has a session of their own.
func TestRecordExchange_Sessions(t *testing.T) {
	db := edgeBatchSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.WorkUnit{}))
	h := edgeBatchHandler(t, db)
	SetHandler(h)
	t.Cleanup(ResetHandler)

	call := &agentident.Call{Agent: "goose", SessionID: "20261222_1", Autonomy: agentident.AutonomyUnknown}
	for _, user := range []uint{2, 3, 3} {
		ctx := agentCtx("20261222_1", call)
		authidentity.From(ctx).UserID = user
		RecordExchange(ctx, &models.ProxyLog{AppID: 1, TimeStamp: time.Now()},
			&models.LLMChatRecord{AppID: 1, Name: "m", Cost: 10000, Currency: "USD", TimeStamp: time.Now()})
	}
	var units []models.WorkUnit
	calls := map[uint]int64{}
	require.Eventually(t, func() bool {
		units = nil
		if db.Order("user_id").Find(&units).Error != nil || len(units) != 2 {
			return false
		}
		rows, err := models.SessionUsages(db, []uint{units[0].ID, units[1].ID})
		for _, r := range rows {
			calls[r.WorkUnitID] = r.Calls
		}
		return err == nil && calls[units[0].ID] == 1 && calls[units[1].ID] == 2
	}, 5*time.Second, 20*time.Millisecond)
	assert.EqualValues(t, 2, units[0].UserID)
	assert.EqualValues(t, 3, units[1].UserID)
	assert.Equal(t, models.WorkUnitInferred, units[0].BindingSource)
}
