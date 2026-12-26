package services

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/go-mail/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// mailedTo is a mail server that keeps the recipients.
type mailedTo []string

func (to *mailedTo) DialAndSend(messages ...*mail.Message) error {
	for _, m := range messages {
		*to = append(*to, m.GetHeader("To")...)
	}
	return nil
}

func TestNotifyUnexpectedAgentTypes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
		create := func(v any) { t.Helper(); require.NoError(t, db.Create(v).Error) }
		user := func(name string, admin, notified, disabled bool) *models.User {
			u := &models.User{Name: name, Email: name + "@example.com", IsAdmin: admin, NotificationsEnabled: notified, Disabled: disabled}
			create(u)
			return u
		}
		admin, lead := user("admin", true, true, false), user("lead", false, false, false)
		quiet := user("quiet admin", true, false, false)
		coordinator, gone := user("coordinator", false, false, false), user("gone", false, false, true)

		project := func(code string, expected ...string) uint {
			p := &models.Project{Name: "Team *" + code + "*", BudgetCode: code, ExpectedAgentTypes: expected}
			create(p)
			return p.ID
		}
		eng, other, open := project("eng", "claude_code"), project("other", "claude_code"), project("open")
		for u, role := range map[uint]string{admin.ID: models.ProjectRoleLead, lead.ID: models.ProjectRoleLead,
			coordinator.ID: models.ProjectRoleCoordinator, gone.ID: models.ProjectRoleLead} {
			create(&models.ProjectRole{ProjectID: eng, UserID: u, Role: role})
		}
		// A Lead is told although they switched the administrators' notifications off.
		create(&models.ProjectRole{ProjectID: other, UserID: quiet.ID, Role: models.ProjectRoleLead})
		credential := &models.Credential{KeyID: "bot"}
		create(credential)
		app := &models.App{Name: "Bot", UserID: lead.ID, CredentialID: credential.ID}
		create(app)

		call := func(project uint, at time.Time, agentType, source string, flag models.AgentTypeMismatch) *models.LLMChatRecord {
			r := &models.LLMChatRecord{ProjectID: &project, AppID: app.ID, TimeStamp: at, InteractionType: models.ProxyInteraction,
				AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: agentType, AgentTypeSource: source},
				AgentCall:         models.AgentCall{AgentTypeMismatch: flag}}
			create(r)
			return r
		}
		const unexpected = models.AgentTypeMismatchUnexpected
		ago := func(h float64) time.Time { return now.Add(-time.Duration(h * float64(time.Hour))) }
		call(eng, ago(0.5), "codex", "detected", unexpected)
		call(eng, ago(0.4), "codex", "detected", unexpected)
		call(eng, ago(0.3), "", "", models.AgentTypeMismatchUnknown)
		call(eng, ago(0.3), "claude_code", "detected", "")
		call(eng, ago(0.3), "claude-code", "declared", unexpected) // on the list since
		call(eng, ago(30), "old_one", "token", unexpected)         // before the window
		call(open, ago(0.3), "codex", "token", unexpected)         // the list was emptied
		judge := call(eng, ago(0.3), "judge", "token", unexpected)
		require.NoError(t, db.Model(judge).Update("interaction_type", models.GuardrailJudgeInteraction).Error)
		// Spelled in two ways, seen verified yesterday.
		call(other, ago(3), "acme_bot", "token", unexpected)
		call(other, ago(2), "Acme-Bot", "declared", unexpected)

		type sent struct {
			user        uint
			title, link string
		}
		mailed := &mailedTo{}
		// The service's own notifications have no mail server, as in Studio.
		s := &Service{DB: db, NotificationService: NewNotificationService(db, "", "", 0, "", "", nil)}
		notifier := NewNotificationService(db, "from@example.com", "smtp.example.com", 587, "user", "pass", mailed)
		run := func(at time.Time) (out []sent, content []string) {
			t.Helper()
			var before int64
			require.NoError(t, db.Model(&models.Notification{}).Count(&before).Error)
			require.NoError(t, s.NotifyUnexpectedAgentTypes(context.Background(), notifier, at))
			var rows []models.Notification
			require.NoError(t, db.Order("id").Offset(int(before)).Limit(1000).Find(&rows).Error)
			for _, n := range rows {
				out, content = append(out, sent{n.UserID, n.Title, n.Link}), append(content, n.Content)
			}
			return out, content
		}
		adminLink, leadLink := fmt.Sprintf("/admin/projects/%d", eng), fmt.Sprintf("/portal/projects/%d", eng)
		codex := "Unexpected agent type in project Team *eng*: codex"
		got, content := run(now)
		assert.Equal(t, []sent{
			{admin.ID, codex, adminLink}, {lead.ID, codex, leadLink},
			{admin.ID, "Unexpected agent type in project Team *other*: acme_bot", fmt.Sprintf("/admin/projects/%d", other)},
			{quiet.ID, "Unexpected agent type in project Team *other*: acme_bot", fmt.Sprintf("/admin/projects/%d", other)},
		}, got)
		assert.Equal(t, "Project Team *eng* received LLM calls from the agent type codex, which is not one of its expected agent types (claude_code). "+
			"The agent type was detected from the request; it is not verified.\n\nLatest call: 2026-12-26 00:36 UTC, App Bot.\n\n"+
			"If this agent type may be used, add it to the project's expected agent types.", content[0])
		assert.Contains(t, content[2], "The agent type is verified.")

		assert.Equal(t, mailedTo{admin.Email, lead.Email, admin.Email, quiet.Email}, *mailed)
		*mailed = nil
		require.NoError(t, models.SetEmailNotificationsEnabled(db, admin.ID, false))

		// Not again: neither for more calls of the day, nor the next day for
		// yesterday's.
		call(eng, ago(0), "codex", "detected", unexpected)
		reads, writes := map[string]int{}, 0
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("count_reads", func(tx *gorm.DB) { reads[tx.Statement.Table]++ }))
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("count_writes", func(*gorm.DB) { writes++ }))
		require.NoError(t, s.NotifyUnexpectedAgentTypes(context.Background(), notifier, now.Add(10*time.Minute)))
		assert.Zero(t, writes)
		assert.Zero(t, reads["apps"])
		assert.Equal(t, 1, reads["notifications"])
		assert.Empty(t, *mailed)
		// A Lead added during the day still gets theirs.
		late := user("late lead", false, false, false)
		create(&models.ProjectRole{ProjectID: eng, UserID: late.ID, Role: models.ProjectRoleLead})
		got, _ = run(now.Add(10 * time.Minute))
		assert.Equal(t, []sent{{late.ID, codex, leadLink}}, got)
		assert.Equal(t, mailedTo{late.Email}, *mailed)
		*mailed = nil
		got, _ = run(now.Add(23*time.Hour + 30*time.Minute))
		assert.Empty(t, got)
		// A call of the next day is reported.
		call(eng, now.Add(23*time.Hour+10*time.Minute), "codex", "declared", unexpected)
		got, content = run(now.Add(23*time.Hour + 30*time.Minute))
		assert.Equal(t, []sent{{admin.ID, codex, adminLink}, {lead.ID, codex, leadLink}, {late.ID, codex, leadLink}}, got)
		assert.Contains(t, content[0], "The client named this agent type itself; it is not verified.")

		assert.Equal(t, mailedTo{lead.Email, late.Email}, *mailed, "the administrator switched emails off")

		// Any name can be declared: at most ten a day, the verified one first.
		later := now.Add(72 * time.Hour)
		for i := range 15 {
			call(other, later.Add(time.Duration(i-30)*time.Minute), fmt.Sprintf("made-up-%02d", i), "declared", unexpected)
		}
		call(other, later.Add(-time.Minute), "real", "registry", unexpected)
		got, _ = run(later)
		require.Len(t, got, 2*10) // two recipients
		assert.Equal(t, "Unexpected agent type in project Team *other*: real", got[0].title)
		assert.Contains(t, got[19].title, "08", "then those seen first")
		got, _ = run(later.Add(10 * time.Minute))
		assert.Empty(t, got)

		// One agent type in very many Apps does not hide another.
		later = later.Add(72 * time.Hour)
		var many []models.LLMChatRecord
		for i := range 1001 {
			many = append(many, models.LLMChatRecord{ProjectID: &other, AppID: uint(1000 + i), TimeStamp: later.Add(-time.Hour), InteractionType: models.ProxyInteraction,
				AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: "codex", AgentTypeSource: "detected"},
				AgentCall:         models.AgentCall{AgentTypeMismatch: unexpected}})
		}
		require.NoError(t, db.CreateInBatches(many, 100).Error)
		call(other, later.Add(-time.Minute), "cursor", "detected", unexpected)
		got, content = run(later)
		require.Len(t, got, 2*2)
		assert.Contains(t, got[2].title, "cursor")
		assert.Contains(t, content[2], "App Bot.")
	})
}
