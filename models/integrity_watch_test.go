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
		before, watch, err := models.SetIntegrityToolWatch(db, pin.ID, false, admin, now)
		require.NoError(t, err)
		assert.Equal(t, models.IntegrityToolWatch{Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Tool: "search", Watched: true}, before)
		assert.Equal(t, models.IntegrityToolWatch{Namespace: models.DefaultNamespace, AgentType: "claude_code", Server: "docs", Tool: "search", ChangedBy: admin, ChangedAt: now}, watch)
		before, again, err := models.SetIntegrityToolWatch(db, pin.ID, false, admin+1, now.Add(time.Hour))
		require.NoError(t, err)
		assert.Equal(t, before, again)
		assert.Equal(t, admin, again.ChangedBy, "it says who did it first")
		assert.True(t, again.ChangedAt.Equal(now), "and since when")

		const its = "default claude_code docs search"
		assert.EqualValues(t, 5, i.see(now, calls(2)...))
		assert.NotContains(t, i.alerted(), its)
		assert.EqualValues(t, 12, count(t, db, "tool_definition_pins"), "the versions are recorded")
		assert.EqualValues(t, 6, i.see(now, calls(3, contextledger.FlagTags)...), "what hides something has an alert")
		assert.Equal(t, 1, i.alerted()[its])

		before, watch, err = models.SetIntegrityToolWatch(db, pin.ID, true, admin+1, now)
		require.NoError(t, err)
		assert.Equal(t, []any{false, admin}, []any{before.Watched, before.ChangedBy})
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
				g.Go(func() error {
					before, after, err := models.SetIntegrityToolWatch(db, pin.ID, round%2 == 1, uint(n+1), now)
					rows[n], changes[n] = after, before.Watched != after.Watched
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

// Codex describes its exec tool in another way to a sub-agent: once the first
// version of each tool is approved, that other version has one alert, in however
// many sessions it is. No other tool of the recordings has one. Once that is
// approved too, nothing has one, whichever version comes next.
func TestIntegrityAlerts_Recorded_Postgres(t *testing.T) {
	for _, client := range []struct {
		dir, format, agentType string
		tools                  int64
		alerts                 map[string]int
	}{
		{"claude-code-2.1.358", contextledger.FormatAnthropic, agentident.ClaudeCode, 12, map[string]int{}},
		{"codex-cli-0.180.0", contextledger.FormatOpenAIResponses, agentident.Codex, 3, map[string]int{"default codex  functions/exec": 1}},
	} {
		t.Run(client.dir, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				migrateFiles(t, db)
				i := integrity{t, db}
				now := time.Now().UTC().Truncate(time.Microsecond)
				calls := recorded(t, client.dir, client.format, client.agentType, now)
				require.Zero(t, i.see(now, calls[:1]...))
				require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Where("1 = 1").Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)
				for range 2 {
					for _, c := range calls {
						i.see(now, c)
					}
					assert.Equal(t, client.alerts, i.alerted())
				}
				var tools int64
				require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Distinct("tool").Count(&tools).Error)
				assert.Equal(t, client.tools, tools)

				for _, a := range i.alerts() {
					_, err := models.ApproveIntegrityVersion(db, models.IntegrityToolDefinition, a.VersionID, nil, admin, now)
					require.NoError(t, err)
				}
				for range 2 {
					for _, c := range calls {
						assert.Zero(t, i.see(now, c))
					}
				}
				for _, a := range i.alerts() {
					assert.Equal(t, models.IntegrityAlertApproved, a.Status)
				}
			})
		})
	}
}
