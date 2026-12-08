package analytics

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A chat turn of a session charged to a project carries the project, and
// the writer's stamper adds its budget code (DESIGN D14); a session without
// one records as before.
func TestRecordProjectContentMessage_ChargesTheProject(t *testing.T) {
	db := setupStatsTest(t)
	require.NoError(t, db.AutoMigrate(&models.Project{}))
	p := models.Project{Name: "Apollo", BudgetCode: "APL-7", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(&p).Error)

	var rec *models.LLMChatRecord
	withHandler(t, &mockHandler{onRecordChatRecord: func(r *models.LLMChatRecord) { rec = r }})
	mc := llms.TextParts(llms.ChatMessageTypeHuman, "hi")
	cr := &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: "hello",
		GenerationInfo: map[string]any{"PromptTokens": 10, "CompletionTokens": 5}}}}

	pid := p.ID
	RecordProjectContentMessage(&mc, cr, models.OPENAI, "gpt-x", "chat-1", 10, 3, 0, 9, time.Now(), &services.Service{DB: db}, true, &pid)
	require.NotNil(t, rec)
	require.NotNil(t, rec.ProjectID)
	assert.Equal(t, p.ID, *rec.ProjectID)
	assert.Equal(t, models.ChatInteraction, rec.InteractionType)
	pid = 0
	assert.Equal(t, p.ID, *rec.ProjectID, "the record keeps its own copy")

	newTeamStamper(db).stamp(rec)
	assert.Equal(t, "APL-7", rec.BudgetCode, "the stamper adds the project's budget code")

	rec = nil
	RecordContentMessage(&mc, cr, models.OPENAI, "gpt-x", "chat-1", 10, 3, 0, 9, time.Now(), &services.Service{DB: db}, true)
	require.NotNil(t, rec)
	assert.Nil(t, rec.ProjectID)
}
