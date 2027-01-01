package agenttracing_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// running is the Enterprise service with tracing on.
type running struct{ agenttracing.Service }

func (running) IsEnterpriseAvailable() bool { return true }
func (running) Running() bool               { return true }

// An integrity alert and the recorded call lead to each other, only within the
// Apps that the viewer may see.
func TestLinks_IntegrityAlerts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(append(models.AgentTraceModels(), &models.ToolDefinitionPin{}, &models.InstructionFileVersion{},
			&models.IntegrityAlert{}, &models.IntegrityAlertSession{}, &models.IntegrityToolWatch{})...))
		now := time.Now().UTC().Truncate(time.Microsecond)
		file := models.IntegrityInstructionFile
		for id := uint(1); id <= 3; id++ {
			require.NoError(t, db.Create(&models.IntegrityAlert{ID: id, Kind: file, VersionID: id, Status: models.IntegrityAlertOpen, OpenedAt: now, LastSeenAt: now.Add(time.Duration(id) * time.Second)}).Error)
		}
		span, gone := []byte{7: 0xab}, []byte{7: 0xcd}
		for _, app := range []uint{3, 4} {
			require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: app, SpanID: span, TraceID: make([]byte, 16), SessionID: map[uint]string{3: "trace", 4: "other"}[app],
				Kind: "llm_inference", Name: "chat", StartTime: now, Status: "ok", ContentState: "off"}).Error)
		}
		sessions := []models.IntegrityAlertSession{
			{AlertID: 1, AppID: 3, SessionID: "a", SpanID: span, SeenAt: now},
			{AlertID: 2, AppID: 3, SessionID: "a", SpanID: span, SeenAt: now},
			{AlertID: 3, AppID: 4, SessionID: "a", SpanID: span, SeenAt: now},
			{AlertID: 1, AppID: 3, SessionID: "untraced", SeenAt: now},
			{AlertID: 1, AppID: 3, SessionID: "gone", SpanID: gone, SeenAt: now},
			{AlertID: 1, AppID: 3, SessionID: "old", SpanID: gone, SeenAt: now.Add(-25 * time.Hour)},
			{AlertID: 1, AppID: 4, SessionID: "untraced", SeenAt: now},
		}
		require.NoError(t, db.Create(&sessions).Error)

		ctx, links := context.Background(), agenttracing.Links{DB: db, Service: running{}, Retention: 24 * time.Hour}
		app3 := map[int]agenttracing.CallTrace{
			0: {SessionID: "trace", SpanID: "00000000000000ab"}, 1: {SessionID: "trace", SpanID: "00000000000000ab"},
			3: {Missing: agenttracing.TraceNotTraced}, 4: {Missing: agenttracing.TraceUnavailable}, 5: {Missing: agenttracing.TraceExpired},
		}
		got, err := links.AlertTraces(ctx, agenttracing.Viewer{AppIDs: []uint{3}}, sessions)
		require.NoError(t, err)
		assert.Equal(t, app3, got, "nothing about another App, not even a reason")
		app3[2], app3[6] = agenttracing.CallTrace{SessionID: "other", SpanID: "00000000000000ab"}, agenttracing.CallTrace{Missing: agenttracing.TraceNotTraced}
		got, err = links.AlertTraces(ctx, agenttracing.Viewer{AllApps: true}, sessions)
		require.NoError(t, err)
		assert.Equal(t, app3, got)
		got, err = links.AlertTraces(ctx, agenttracing.Viewer{}, sessions)
		require.NoError(t, err)
		assert.Empty(t, got)

		ids := func(rows []models.IntegrityAlertView) (out []uint) {
			for _, r := range rows {
				out = append(out, r.ID)
			}
			return out
		}
		alerts, total, err := links.SpanAlerts(ctx, agenttracing.Viewer{AppIDs: []uint{3}}, 3, span, 10)
		require.NoError(t, err)
		assert.Equal(t, []uint{2, 1}, ids(alerts))
		assert.EqualValues(t, 2, total)
		alerts, total, err = links.SpanAlerts(ctx, agenttracing.Viewer{AllApps: true}, 3, span, 1)
		require.NoError(t, err)
		assert.Equal(t, []uint{2}, ids(alerts))
		assert.EqualValues(t, 2, total)
		for name, c := range map[string]struct {
			apps []uint
			app  uint
			span []byte
		}{"another App": {[]uint{4}, 3, span}, "no App": {nil, 3, span}, "no span": {[]uint{3}, 3, gone}} {
			_, _, err = links.SpanAlerts(ctx, agenttracing.Viewer{AppIDs: c.apps}, c.app, c.span, 10)
			assert.ErrorIs(t, err, agenttracing.ErrNotFound, name)
		}
	})
}
