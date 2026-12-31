package models_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The list has what each alert is about, whichever kind it is, and finds alerts
// by all of it.
func TestListIntegrityAlerts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		edge := "edge"
		at := func(minutes int) time.Time { return now.Add(time.Duration(minutes-60) * time.Minute) }

		i.see(at(0), toolCall("a", 1, at(0)))
		first := i.approve(1, now)
		changed := toolCall("b", 2, at(1)) // alert 1
		i.see(now, changed)
		i.see(now, toolCall("c", 2, at(1)))
		flagged := toolCall("a", 3, at(2), contextledger.FlagTags) // alert 2
		flagged.Tools[0].Server, flagged.Tools[0].Tool, flagged.AgentType, flagged.Call.EdgeNamespace = "", "find", "goose", &edge
		i.see(now, flagged)
		file := fileCall("f", 1, at(3), contextledger.FlagBidi) // alert 3
		i.files(now, file)
		file = fileCall("g", 1, at(3), contextledger.FlagPath)
		file.AgentType = "codex"
		i.files(now, file)
		_, err := models.ApproveIntegrityVersion(db, models.IntegrityToolDefinition, i.pin(3).ID, admin, now)
		require.NoError(t, err)

		all, total, err := models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 3, total)
		require.Len(t, all, 3)
		alerts := map[string]models.IntegrityAlertView{}
		for _, a := range all {
			alerts[a.Name] = a
		}
		assert.Equal(t, []string{"CLAUDE.md", "find", "search"}, []string{all[0].Name, all[1].Name, all[2].Name}, "the last seen first")
		a := alerts["search"]
		assert.Equal(t, []any{models.DefaultNamespace, []string{"claude_code"}, "docs", contextledger.FormatAnthropic, int64(2), models.IntegrityPending, &first},
			[]any{a.Namespace, a.AgentTypes, a.Server, a.WireFormat, a.Sessions, a.VersionStatus, a.PreviousVersionID})
		assert.True(t, a.FirstSeenAt.Equal(at(1)), a.FirstSeenAt)
		a = alerts["find"]
		assert.Equal(t, []any{edge, []string{"goose"}, "", models.IntegrityAlertApproved, models.IntegrityApproved, admin, []string{contextledger.FlagTags}},
			[]any{a.Namespace, a.AgentTypes, a.Server, a.Status, a.VersionStatus, a.ClosedBy, a.Flags})
		a = alerts["CLAUDE.md"]
		assert.Equal(t, []any{models.DefaultNamespace, []string{"claude_code", "codex"}, "", "", int64(2)}, []any{a.Namespace, a.AgentTypes, a.Server, a.WireFormat, a.Sessions})

		for name, c := range map[string]struct {
			f    models.IntegrityAlertFilter
			want []string
		}{
			"open":            {models.IntegrityAlertFilter{Status: models.IntegrityAlertOpen}, []string{"CLAUDE.md", "search"}},
			"approved":        {models.IntegrityAlertFilter{Status: models.IntegrityAlertApproved}, []string{"find"}},
			"kind":            {models.IntegrityAlertFilter{Kind: models.IntegrityInstructionFile}, []string{"CLAUDE.md"}},
			"namespace":       {models.IntegrityAlertFilter{Namespace: edge}, []string{"find"}},
			"default":         {models.IntegrityAlertFilter{Namespace: models.DefaultNamespace}, []string{"CLAUDE.md", "search"}},
			"agent of a tool": {models.IntegrityAlertFilter{AgentType: "goose"}, []string{"find"}},
			"agent of a file": {models.IntegrityAlertFilter{AgentType: "codex"}, []string{"CLAUDE.md"}},
			"server":          {models.IntegrityAlertFilter{Server: "docs"}, []string{"search"}},
			"name":            {models.IntegrityAlertFilter{Name: "CLAUDE.md"}, []string{"CLAUDE.md"}},
			"part of a name":  {models.IntegrityAlertFilter{Name: "CLAUDE"}, nil},
			"id":              {models.IntegrityAlertFilter{IDs: []uint{alerts["find"].ID}}, []string{"find"}},
			"all of it":       {models.IntegrityAlertFilter{Status: models.IntegrityAlertOpen, Kind: models.IntegrityToolDefinition, Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Name: "search"}, []string{"search"}},
			"nothing":         {models.IntegrityAlertFilter{Namespace: "other"}, nil},
		} {
			found, total, err := models.ListIntegrityAlerts(db, c.f, 0, 50)
			require.NoError(t, err, name)
			var names []string
			for _, a := range found {
				names = append(names, a.Name)
			}
			assert.Equal(t, c.want, names, name)
			assert.EqualValues(t, len(c.want), total, name)
		}
		page, total, err := models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{}, 1, 1)
		require.NoError(t, err)
		assert.EqualValues(t, 3, total)
		require.Len(t, page, 1)
		assert.Equal(t, "find", page[0].Name)
	})
}

// The list leaves out exactly the open alerts that a sighting would not open now:
// whether a tool is watched is said once in Go and once in SQL.
func TestListIntegrityAlerts_WatchedAsStored_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		now := time.Now().UTC().Truncate(time.Microsecond)
		check := func(namespace, agentType, server, tool string, watch *bool, flags []string) {
			tx := db.Begin()
			defer tx.Rollback()
			see := func(v byte, flags []string) int {
				c := toolCall("s", v, now, flags...)
				c.Call.EdgeNamespace, c.AgentType, c.Tools[0].Server, c.Tools[0].Tool = &namespace, agentType, server, tool
				opened, err := models.StoreToolDefinitions(tx, []*models.LedgerCallRows{c}, now)
				require.NoError(t, err)
				return len(opened.Alerts)
			}
			see(1, nil)
			require.NoError(t, tx.Exec("UPDATE tool_definition_pins SET status = ?, approved_at = ?", models.IntegrityApproved, now).Error)
			if watch != nil {
				require.NoError(t, tx.Create(&models.IntegrityToolWatch{Namespace: namespace, AgentType: agentType, Server: server, Tool: tool, Watched: *watch, ChangedAt: now}).Error)
			}
			opens := see(2, flags)
			if opens == 0 { // as if it had been watched until now
				var p models.ToolDefinitionPin
				require.NoError(t, tx.Where("status = ?", models.IntegrityPending).Take(&p).Error)
				require.NoError(t, tx.Create(&models.IntegrityAlert{Kind: models.IntegrityToolDefinition, VersionID: p.ID, Status: models.IntegrityAlertOpen, Flags: p.Flags, OpenedAt: now, LastSeenAt: now}).Error)
			}
			_, listed, err := models.ListIntegrityAlerts(tx, models.IntegrityAlertFilter{}, 0, 5)
			require.NoError(t, err)
			_, all, err := models.ListIntegrityAlerts(tx, models.IntegrityAlertFilter{NotWatched: true}, 0, 5)
			require.NoError(t, err)
			assert.EqualValues(t, opens, listed, "%q %q %q %q %v %v", namespace, agentType, server, tool, watch, flags)
			assert.EqualValues(t, 1, all)
		}
		yes, no := true, false
		for _, namespace := range []string{models.DefaultNamespace, "edge"} {
			for _, agentType := range []string{agentident.Codex, agentident.ClaudeCode, "Codex", ""} {
				for _, server := range []string{"", "docs"} {
					for _, tool := range []string{"functions/exec", "exec", "functions/Exec", ""} {
						for _, watch := range []*bool{nil, &yes, &no} {
							for _, flags := range [][]string{nil, {}, {contextledger.FlagTags}} {
								check(namespace, agentType, server, tool, watch, flags)
							}
						}
					}
				}
			}
		}
	})
}

// The open alerts of a tool that is not watched any more leave the list, except
// those for what a definition hides. They are there when they are asked for,
// and when the tool is watched again.
func TestListIntegrityAlerts_NotWatched_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		exec := func(v byte, server string) *models.LedgerCallRows {
			c := toolCall("x", v, now)
			c.AgentType, c.Tools[0].Server, c.Tools[0].Tool = agentident.Codex, server, "functions/exec"
			return c
		}
		i.see(now, toolCall("a", 1, now), exec(5, ""), exec(6, "docs"))
		for _, v := range []byte{1, 5, 6} {
			i.approve(v, now)
		}
		i.see(now, toolCall("a", 2, now), toolCall("a", 3, now, contextledger.FlagTags), exec(7, ""), exec(8, "docs"))
		names := func(f models.IntegrityAlertFilter) (out []uint) {
			t.Helper()
			f.Status = models.IntegrityAlertOpen
			found, total, err := models.ListIntegrityAlerts(db, f, 0, 50)
			require.NoError(t, err)
			for _, a := range found {
				out = append(out, a.VersionID)
			}
			assert.EqualValues(t, len(out), total)
			return out
		}
		plain, hides, server := i.pin(2).ID, i.pin(3).ID, i.pin(8).ID
		assert.ElementsMatch(t, []uint{plain, hides, server}, names(models.IntegrityAlertFilter{}))

		_, _, err := models.SetIntegrityToolWatch(db, plain, false, admin, now)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{hides, server}, names(models.IntegrityAlertFilter{}))
		assert.ElementsMatch(t, []uint{plain, hides, server}, names(models.IntegrityAlertFilter{NotWatched: true}))
		found, _, err := models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{NotWatched: true}, 0, 50)
		require.NoError(t, err)
		for _, a := range found {
			if a.VersionID == server {
				assert.True(t, a.Watch.Watched)
				continue
			}
			assert.True(t, a.Watch.ChangedAt.Equal(now))
			a.Watch.ChangedAt = now
			assert.Equal(t, models.IntegrityToolWatch{Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Tool: "search", ChangedBy: admin, ChangedAt: now}, *a.Watch)
		}

		// The default can be changed too, in both directions.
		_, _, err = models.SetIntegrityToolWatch(db, i.pin(5).ID, true, admin, now)
		require.NoError(t, err)
		i.see(now, exec(7, ""))
		assert.Contains(t, names(models.IntegrityAlertFilter{}), i.pin(7).ID)
		_, _, err = models.SetIntegrityToolWatch(db, i.pin(5).ID, false, admin, now)
		require.NoError(t, err)
		_, _, err = models.SetIntegrityToolWatch(db, plain, true, admin, now)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{plain, hides, server}, names(models.IntegrityAlertFilter{}))
	})
}

// The versions show what is recorded without an alert: whether it is approved
// and watched, and whether an agent of another type has another, approved
// definition of the same tool, as the type is only what the client says.
func TestListIntegrityVersions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		as := func(agentType string, v byte, format string) *models.LedgerCallRows {
			c := toolCall("s", v, now)
			c.AgentType, c.Call.WireFormat = agentType, format
			return c
		}
		const anthropic, openai = contextledger.FormatAnthropic, contextledger.FormatOpenAI
		i.see(now, as("claude_code", 1, anthropic), as("opencode", 1, anthropic), as("goose", 2, anthropic), as("copilot", 3, openai))
		edge := "edge"
		other := as("goose", 4, anthropic)
		other.Call.EdgeNamespace = &edge
		tool := as("goose", 5, anthropic)
		tool.Tools[0].Tool = "find"
		i.see(now, other, tool)
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Where("agent_type = ?", "claude_code").Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now, "approved_by": admin}).Error)

		found, total, err := models.ListIntegrityVersions(db, models.IntegrityVersionFilter{Kind: models.IntegrityToolDefinition}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 6, total)
		assert.Zero(t, count(t, db, "integrity_alerts"), "none of them has an alert of its own")
		others := map[string][]string{}
		for _, v := range found {
			others[v.Namespace+" "+v.AgentType+" "+v.Name] = v.OtherAgentTypes
			assert.NotNil(t, v.Watch)
			assert.Equal(t, v.AgentType == "claude_code", v.Status == models.IntegrityApproved)
		}
		assert.Equal(t, map[string][]string{
			"default claude_code search": nil,
			"default opencode search":    nil, // the same definition
			"default goose search":       {"claude_code"},
			"default copilot search":     {"claude_code"}, // another API, so another definition
			"edge goose search":          nil,
			"default goose find":         nil,
		}, others)

		names := func(f models.IntegrityVersionFilter) (out []string) {
			t.Helper()
			found, total, err := models.ListIntegrityVersions(db, f, 0, 50)
			require.NoError(t, err)
			assert.EqualValues(t, len(found), total)
			for _, v := range found {
				out = append(out, v.Namespace+" "+v.AgentType+" "+v.Name)
			}
			return out
		}
		tools := models.IntegrityVersionFilter{Kind: models.IntegrityToolDefinition}
		tools.Status = models.IntegrityApproved
		assert.Equal(t, []string{"default claude_code search"}, names(tools))
		tools.Status, tools.Namespace = models.IntegrityPending, edge
		assert.Equal(t, []string{"edge goose search"}, names(tools))
		tools.Namespace, tools.AgentType, tools.Name = models.DefaultNamespace, "goose", "find"
		assert.Equal(t, []string{"default goose find"}, names(tools))
		tools.Server = "other"
		assert.Empty(t, names(tools))

		i.files(now, fileCall("a", 1, now), fileCall("a", 2, now))
		assert.Equal(t, []string{"default  CLAUDE.md", "default  CLAUDE.md"}, names(models.IntegrityVersionFilter{Kind: models.IntegrityInstructionFile, Name: "CLAUDE.md"}))
		_, _, err = models.ListIntegrityVersions(db, models.IntegrityVersionFilter{Kind: "other"}, 0, 50)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

// The sessions of an alert come the last seen first, those with a path that hides
// something before all others.
func TestListIntegrityAlertSessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.files(now, fileCall("old", 1, now.Add(-time.Hour), contextledger.FlagTags), fileCall("new", 1, now, contextledger.FlagTags),
			fileCall("path", 1, now.Add(-2*time.Hour), contextledger.FlagPath), fileCall("other", 2, now, contextledger.FlagTags))
		var id uint
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Where("session_id = ?", "old").Pluck("alert_id", &id).Error)
		ids := func(offset, limit int) (out []string) {
			rows, err := models.ListIntegrityAlertSessions(db, id, offset, limit)
			require.NoError(t, err)
			for _, s := range rows {
				out = append(out, s.SessionID)
			}
			return out
		}
		assert.Equal(t, []string{"path", "new", "old"}, ids(0, 10))
		assert.Equal(t, []string{"new"}, ids(1, 1))
	})
}
