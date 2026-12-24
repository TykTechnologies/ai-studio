package models_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Every record is one of exactly the request it makes, and of none when it makes
// none.
func TestLedgerRollRequest_Records_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		zero, two := uint(0), uint(2)
		var records []*models.LLMChatRecord
		for _, app := range []uint{0, 1, 2} {
			for _, user := range []*uint{nil, &zero, &two} {
				for _, session := range []string{"", "s", "t"} {
					for _, agent := range []string{"", "claude_code"} {
						for _, kind := range []models.InteractionType{"", models.ProxyInteraction, models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
							r := &models.LLMChatRecord{AppID: app, InteractionType: kind, TimeStamp: time.Now().UTC()}
							r.IdentityUserID, r.SessionID, r.AgentTypeID = user, session, agent
							records = append(records, r)
						}
					}
				}
			}
		}
		require.NoError(t, db.Create(records).Error)
		require.NoError(t, models.RequestLedgerRolls(db, records, nil, time.Now()))
		var all []models.LedgerRollRequest
		require.NoError(t, db.Find(&all).Error)
		assert.Len(t, all, 2*2*3)
		of := map[uint]string{}
		for _, req := range all {
			var ids []uint
			require.NoError(t, req.Records(db).Pluck("id", &ids).Error)
			for _, id := range ids {
				assert.Empty(t, of[id], "in two requests")
				of[id] = fmt.Sprint(req.AppID, req.UserID, req.SessionID)
			}
		}
		for _, r := range records {
			want := ""
			if r.AppID != 0 && r.InteractionType != models.GuardrailJudgeInteraction && r.InteractionType != models.ContextClassifierInteraction && r.SessionID+r.AgentTypeID != "" {
				user := uint(0)
				if r.IdentityUserID != nil {
					user = *r.IdentityUserID
				}
				want = fmt.Sprint(r.AppID, user, r.SessionID)
			}
			assert.Equal(t, want, of[r.ID])
		}
	})
}
