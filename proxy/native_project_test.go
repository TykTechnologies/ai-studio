package proxy

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	anthropicVendor "github.com/TykTechnologies/midsommar/v2/vendors/anthropic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A batch is charged to the project its creating request was charged to:
// the ledger row keeps it, and the usage recorded when the batch settles
// carries it (with its budget code) even after the App is re-pinned.
func TestNativeBatch_ChargedToCreatingProject(t *testing.T) {
	t.Parallel()
	h := newNativeHarness(t, nativeHarnessOpts{mutateLLM: func(l *models.LLM) { l.AllowedModels = []string{"^claude-luna$"} }})
	h.addPrice("claude-luna", 0.00001, 0.000002)
	p1 := &models.Project{Name: "P1", BudgetCode: "NB-1"}
	p2 := &models.Project{Name: "P2", BudgetCode: "NB-2"}
	require.NoError(t, h.db.Create(p1).Error)
	require.NoError(t, h.db.Create(p2).Error)
	require.NoError(t, models.SetAppProject(h.db, h.appA.ID, &p1.ID))

	resp, out := h.do(h.keyA, http.MethodPost, batchesPath, batchCreateBody("claude-luna"), "anthropic-version", "2023-06-01")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	row, err := h.service.NativeResourceStore().GetByOwner(context.Background(), h.llm.ID, h.appA.ID, anthropicVendor.ResourceMessageBatch, "msgbatch_N1")
	require.NoError(t, err)
	require.NotNil(t, row.ProjectID, "the ledger row keeps the creating request's project")
	assert.Equal(t, p1.ID, *row.ProjectID)

	// The App moves to another project before the batch settles.
	require.NoError(t, models.SetAppProject(h.db, h.appA.ID, &p2.ID))
	h.vendor.addBatch("msgbatch_P1", "ended")
	h.vendor.setResults("msgbatch_P1", succeededLine("a", "claude-luna", 1000, 200))
	seeded := h.seedBatchRow(h.llm, h.appA, "msgbatch_P1")
	require.NoError(t, h.db.Model(seeded).Update("project_id", p1.ID).Error)
	id := h.wrap(h.llm, h.appA, "msgbatch_P1")
	resp, body := h.do(h.keyA, http.MethodGet, resultsPath(id), "")
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = h.chatRecords(h.appA)
		return len(recs) == 1
	}, 5*time.Second, 50*time.Millisecond)
	require.NotNil(t, recs[0].ProjectID)
	assert.Equal(t, p1.ID, *recs[0].ProjectID, "charged to the creating request's project")
	assert.Equal(t, "NB-1", recs[0].BudgetCode)

	// The settlement's record and proxy log share one gateway-shaped id.
	assert.True(t, requestid.Valid(recs[0].RequestID), recs[0].RequestID)
	assert.Equal(t, models.RecordSourceStudio, recs[0].Source)
	var settleLogs int64
	require.NoError(t, h.db.Model(&models.ProxyLog{}).Where("request_id = ? AND app_id = ?", recs[0].RequestID, h.appA.ID).Count(&settleLogs).Error)
	assert.Equal(t, int64(1), settleLogs)
}
