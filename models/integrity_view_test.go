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
		_, err := models.ApproveIntegrityVersion(db, models.IntegrityToolDefinition, i.pin(3).ID, flagged.Tools[0].Flags, admin, now)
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

// The open alerts of a tool that is not watched any more leave the list, except
// those for what a definition hides. They are there when they are asked for,
// and when the tool is watched again. Closed ones stay in the list.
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
		// A client's own tool, of no server, is watched as any other.
		assert.ElementsMatch(t, []uint{plain, hides, i.pin(7).ID, server}, names(models.IntegrityAlertFilter{}))
		_, _, err := models.SetIntegrityToolWatch(db, i.pin(5).ID, false, admin, now)
		require.NoError(t, err)

		_, _, err = models.SetIntegrityToolWatch(db, plain, false, admin, now)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{hides, server}, names(models.IntegrityAlertFilter{}))
		assert.ElementsMatch(t, []uint{plain, hides, i.pin(7).ID, server}, names(models.IntegrityAlertFilter{NotWatched: true}))
		found, _, err := models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{NotWatched: true}, 0, 50)
		require.NoError(t, err)
		for _, a := range found {
			if a.VersionID == server {
				assert.True(t, a.Watch.Watched)
				continue
			}
			if a.VersionID == i.pin(7).ID {
				assert.False(t, a.Watch.Watched)
				continue
			}
			assert.True(t, a.Watch.ChangedAt.Equal(now))
			a.Watch.ChangedAt = now
			assert.Equal(t, models.IntegrityToolWatch{Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Tool: "search", ChangedBy: admin, ChangedAt: now}, *a.Watch)
		}

		_, _, err = models.SetIntegrityToolWatch(db, plain, true, admin, now)
		require.NoError(t, err)
		assert.ElementsMatch(t, []uint{plain, hides, server}, names(models.IntegrityAlertFilter{}))

		_, err = models.ApproveIntegrityVersion(db, models.IntegrityToolDefinition, plain, nil, admin, now)
		require.NoError(t, err)
		_, _, err = models.SetIntegrityToolWatch(db, plain, false, admin, now)
		require.NoError(t, err)
		closed, total, err := models.ListIntegrityAlerts(db, models.IntegrityAlertFilter{Status: models.IntegrityAlertApproved}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
		require.Len(t, closed, 1)
		assert.Equal(t, plain, closed[0].VersionID)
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
			fileCall("path", 1, now.Add(-30*time.Minute), contextledger.FlagPath), fileCall("other", 2, now, contextledger.FlagTags))
		var id uint
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Where("session_id = ?", "old").Pluck("alert_id", &id).Error)
		ids := func(offset, limit int) (out []string) {
			rows, err := models.ListIntegrityAlertSessions(db, id, offset, limit)
			require.NoError(t, err)
			for _, s := range rows {
				out = append(out, s.SessionID)
				assert.Empty(t, s.EndUser+s.OnBehalfOf, "personal data is only for an erasure")
				assert.NotZero(t, s.SeenAt)
			}
			return out
		}
		require.NoError(t, db.Exec("UPDATE integrity_alert_sessions SET end_user = 'bob', on_behalf_of = 'bob', trace_session = 'trace'").Error)
		opened, err := models.ListOpenedIntegrityAlerts(db, []uint{id})
		require.NoError(t, err)
		require.Len(t, opened, 1)
		assert.Equal(t, "path", opened[0].SessionID, "the one with a path that hides something, though it is not the earliest")
		// All other columns are there.
		var want models.IntegrityAlertSession
		require.NoError(t, db.Where("alert_id = ? AND session_id = ?", id, "path").Take(&want).Error)
		want.EndUser, want.OnBehalfOf = "", ""
		rows, err := models.ListIntegrityAlertSessions(db, id, 0, 1)
		require.NoError(t, err)
		assert.Equal(t, []models.IntegrityAlertSession{want}, rows)
		assert.Equal(t, []string{"path", "new", "old"}, ids(0, 10))
		assert.Equal(t, []string{"new"}, ids(1, 1))
	})
}

// What an instruction file's version is compared with: the sessions whose call is
// captured, and what is known of other versions of the file.
func TestInstructionFileComparison_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		require.NoError(t, db.AutoMigrate(&models.AgentTracePayload{}))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		other := "other"
		for n, session := range []string{"late", "early", "response", "none"} {
			call := fileCall(session, 2, now.Add(-time.Duration(n+1)*time.Minute), contextledger.FlagChanged)
			call.SpanID = []byte(session)
			i.files(now, call)
			part := map[string]string{"late": "request", "early": "request", "response": "response"}[session]
			if part != "" {
				require.NoError(t, db.Create(&models.AgentTracePayload{ID: session, AppID: call.Call.AppID, SpanID: call.SpanID, Part: part, CreatedAt: now, ExpiresAt: now}).Error)
			}
		}
		sessions, err := models.ListCapturedAlertSessions(db, 1, 5)
		require.NoError(t, err)
		require.Len(t, sessions, 2)
		assert.Equal(t, []string{"early", "late"}, []string{sessions[0].SessionID, sessions[1].SessionID})
		sessions, err = models.ListCapturedAlertSessions(db, 1, 1)
		require.NoError(t, err)
		assert.Len(t, sessions, 1)
		sessions, err = models.ListCapturedAlertSessions(db, 2, 5)
		require.NoError(t, err)
		assert.Empty(t, sessions)

		old := fileCall("late", 1, now)
		i.files(now, old)
		elsewhere := fileCall("late", 3, now)
		elsewhere.Call.EdgeNamespace = &other
		i.files(now, elsewhere)
		versions, _, err := models.ListIntegrityVersions(db, models.IntegrityVersionFilter{Kind: models.IntegrityInstructionFile}, 0, 10)
		require.NoError(t, err)
		require.Len(t, versions, 3)
		var changed models.IntegrityVersionView
		hashes := [][]byte{old.Files[0].Hash, elsewhere.Files[0].Hash, []byte("unknown")}
		for _, v := range versions {
			if string(v.Hash) != string(hashes[0]) && v.Namespace != other {
				changed = v
				continue
			}
			_, err = models.ApproveIntegrityVersion(db, models.IntegrityInstructionFile, v.ID, nil, admin, now)
			require.NoError(t, err)
		}
		hashes = append(hashes, changed.Hash)
		got, err := models.InstructionFileStatuses(db, changed, hashes)
		require.NoError(t, err)
		assert.Equal(t, map[string]models.IntegrityStatus{string(hashes[0]): models.IntegrityApproved, string(changed.Hash): models.IntegrityPending}, got)
		for name, v := range map[string]models.IntegrityVersionView{
			"name": {Namespace: changed.Namespace, Name: "AGENTS.md", HashVersion: changed.HashVersion, KeyID: changed.KeyID},
			"key":  {Namespace: changed.Namespace, Name: changed.Name, HashVersion: changed.HashVersion, KeyID: changed.KeyID + 1},
			"rule": {Namespace: changed.Namespace, Name: changed.Name, HashVersion: changed.HashVersion + 1, KeyID: changed.KeyID},
		} {
			got, err := models.InstructionFileStatuses(db, v, hashes)
			require.NoError(t, err)
			assert.Empty(t, got, name)
		}
	})
}
