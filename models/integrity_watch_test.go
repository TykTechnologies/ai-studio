package models_test

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// alerted counts the versions that have an open alert, by tool.
func (i integrity) alerted() map[string]int {
	i.t.Helper()
	var pins []models.ToolDefinitionPin
	require.NoError(i.t, i.db.Where("id IN (?)", i.db.Model(&models.IntegrityAlert{}).Select("version_id").Where("status = ?", models.IntegrityAlertOpen)).Find(&pins).Error)
	out := map[string]int{}
	for _, p := range pins {
		out[p.Namespace+" "+p.AgentType+" "+p.Server+" "+p.Tool]++
	}
	return out
}

// A tool that is not watched has no alert for a change, only for what its
// definition hides. That holds for this tool of this server, agent type and
// namespace only, and until it is watched again.
func TestSetIntegrityToolWatch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		// calls has version v of the same tool in every way that it can be another one.
		calls := func(v byte, flags ...string) (out []*models.LedgerCallRows) {
			for _, change := range []func(c *models.LedgerCallRows){
				func(*models.LedgerCallRows) {},
				func(c *models.LedgerCallRows) { edge := "edge"; c.Call.EdgeNamespace = &edge },
				func(c *models.LedgerCallRows) { c.AgentType = "codex" },
				func(c *models.LedgerCallRows) { c.Tools[0].Server = "other" },
				func(c *models.LedgerCallRows) { c.Tools[0].Server = "" },
				func(c *models.LedgerCallRows) { c.Tools[0].Tool = "find" },
			} {
				c := toolCall("s", v, now, flags...)
				change(c)
				out = append(out, c)
			}
			return out
		}
		i.see(now, calls(1)...)
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Where("1 = 1").Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)

		var pin models.ToolDefinitionPin
		require.NoError(t, db.Where("namespace = ? AND agent_type = ? AND server = ? AND tool = ?", models.DefaultNamespace, "claude_code", "docs", "search").First(&pin).Error)
		watch, changed, err := models.SetIntegrityToolWatch(db, pin.ID, false, admin, now)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.Equal(t, models.IntegrityToolWatch{Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Tool: "search", ChangedBy: admin, ChangedAt: now}, watch)
		_, changed, err = models.SetIntegrityToolWatch(db, pin.ID, false, admin+1, now.Add(time.Hour))
		require.NoError(t, err)
		assert.False(t, changed, "it says who did it first, and since when")

		const its = "default claude_code docs search"
		assert.EqualValues(t, 5, i.see(now, calls(2)...))
		assert.NotContains(t, i.alerted(), its)
		assert.EqualValues(t, 12, count(t, db, "tool_definition_pins"), "the versions are recorded")
		assert.EqualValues(t, 6, i.see(now, calls(3, contextledger.FlagTags)...), "what hides something has an alert")
		assert.Equal(t, 1, i.alerted()[its])

		watch, changed, err = models.SetIntegrityToolWatch(db, pin.ID, true, admin+1, now)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.True(t, watch.Watched)
		assert.Equal(t, admin+1, watch.ChangedBy)
		assert.Equal(t, 1, i.alerted()[its], "not before the next sighting")
		assert.EqualValues(t, 1, i.see(now, calls(2)...))
		assert.Equal(t, 2, i.alerted()[its])

		_, _, err = models.SetIntegrityToolWatch(db, 12345, false, admin, now)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})
}

// Of administrators who say the same about a tool at once, one is told that it
// is a change, and the row has that one's name.
func TestSetIntegrityToolWatch_AtOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.see(now, toolCall("s", 1, now))
		var pin models.ToolDefinitionPin
		require.NoError(t, db.First(&pin).Error)

		for round := range 20 { // the first one has no row yet
			var changes [8]bool
			var rows [8]models.IntegrityToolWatch
			var g errgroup.Group
			for n := range changes {
				g.Go(func() (err error) {
					rows[n], changes[n], err = models.SetIntegrityToolWatch(db, pin.ID, round%2 == 1, uint(n+1), now)
					return err
				})
			}
			require.NoError(t, g.Wait())
			var by []uint
			for n, changed := range changes {
				if changed {
					by = append(by, uint(n+1))
				}
			}
			require.Len(t, by, 1, "round %d", round)
			for _, row := range rows {
				require.Equal(t, by[0], row.ChangedBy, "round %d", round)
				require.Equal(t, round%2 == 1, row.Watched)
			}
		}
	})
}

// recorded are the calls of a client's instruction recordings: other
// directories, files, skills and sub-agents.
func recorded(t *testing.T, dir, format, agentType string, now time.Time) (calls []*models.LedgerCallRows) {
	t.Helper()
	key, err := contextledger.NewKey(1, make([]byte, contextledger.KeySize))
	require.NoError(t, err)
	f, err := os.Open("../testdata/agent_tracing/harness/" + dir + "/instructions.jsonl")
	require.NoError(t, err)
	defer f.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var line struct {
			Run  string
			Body json.RawMessage
		}
		require.NoError(t, json.Unmarshal(lines.Bytes(), &line))
		req, err := contextledger.ReadRequest(format, line.Body)
		require.NoError(t, err)
		defs, err := contextledger.Definitions(append(req.Static, req.Messages...), contextledger.MaxBlocks)
		require.NoError(t, err)
		c := toolCall(line.Run, 0, now)
		c.Call.WireFormat, c.AgentType, c.Tools = format, agentType, nil
		for _, d := range defs {
			h := key.Pin(d)
			c.Tools = append(c.Tools, models.ToolSighting{Server: d.Server, Tool: d.Tool, HashVersion: 1, Hash: h[:], Flags: d.Flags})
		}
		calls = append(calls, c)
	}
	require.NoError(t, lines.Err())
	require.NotEmpty(t, calls)
	return calls
}

// Codex describes its exec tool in another way to a sub-agent. No tool of the
// recordings has an alert once the first version of each is approved, and exec
// has one when it is watched.
func TestIntegrityToolWatch_Recorded(t *testing.T) {
	const exec = "default codex  functions/exec"
	for _, client := range []struct {
		dir, format, agentType string
		tools                  int64
		watched                map[string]int
	}{
		{"claude-code-2.1.358", contextledger.FormatAnthropic, agentident.ClaudeCode, 12, map[string]int{}},
		{"codex-cli-0.180.0", contextledger.FormatOpenAIResponses, agentident.Codex, 3, map[string]int{exec: 1}},
	} {
		t.Run(client.dir, func(t *testing.T) {
			db := pgtest.OpenSQLite(t)
			migrateFiles(t, db)
			i := integrity{t, db}
			now := time.Now().UTC()
			calls := recorded(t, client.dir, client.format, client.agentType, now)
			require.Zero(t, i.see(now, calls[:1]...))
			require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Where("1 = 1").Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)
			assert.Zero(t, i.see(now, calls...))
			assert.Empty(t, i.alerted())
			var tools int64
			require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Distinct("tool").Count(&tools).Error)
			assert.Equal(t, client.tools, tools)

			var pins []models.ToolDefinitionPin
			require.NoError(t, db.Find(&pins).Error)
			for _, p := range pins {
				_, _, err := models.SetIntegrityToolWatch(db, p.ID, true, admin, now)
				require.NoError(t, err)
			}
			i.see(now, calls...)
			assert.Equal(t, client.watched, i.alerted())
		})
	}
}

// Only the client's own tool is not watched by default: not one of an MCP server
// with that name, however the server is called, and not another agent's.
func TestIntegrityToolWatch_OwnToolsOnly(t *testing.T) {
	assert.False(t, models.WatchedByDefault(agentident.Codex, "", "functions/exec"))
	for _, other := range [][3]string{
		{agentident.Codex, "functions", "exec"}, {agentident.Codex, "docs", "functions/exec"}, {agentident.Codex, "docs", "exec"},
		{agentident.Codex, "", "exec"}, {agentident.Codex, "", "functions/wait"}, {agentident.ClaudeCode, "", "functions/exec"}, {"", "", "functions/exec"},
	} {
		assert.True(t, models.WatchedByDefault(other[0], other[1], other[2]), other)
	}

	// As the requests have them: the server is in the name.
	body := `{"input":[],"tools":[{"type":"namespace","name":"functions","tools":[{"type":"function","name":"exec","parameters":{}}]},
		{"type":"namespace","name":"mcp__functions","tools":[{"type":"function","name":"exec","parameters":{}}]},
		{"type":"namespace","name":"mcp__docs__functions","tools":[{"type":"function","name":"exec","parameters":{}}]}]}`
	req, err := contextledger.ReadRequest(contextledger.FormatOpenAIResponses, []byte(body))
	require.NoError(t, err)
	defs, err := contextledger.Definitions(append(req.Static, req.Messages...), contextledger.MaxBlocks)
	require.NoError(t, err)
	var not []string
	for _, d := range defs {
		if !models.WatchedByDefault(agentident.Codex, d.Server, d.Tool) {
			not = append(not, d.Server+":"+d.Tool)
		}
	}
	assert.Equal(t, []string{":functions/exec"}, not)
	assert.GreaterOrEqual(t, len(defs), 3)
}
