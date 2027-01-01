package toolrules

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const turn = "0199c0de-1111-7222-8333-abcdefabcdef"

func TestOptionalID(t *testing.T) {
	long := strings.Repeat("a", 256)
	for raw, want := range map[string][2]string{ // as a tool call, as a turn
		`"toolu_01AbC"`:                               {"toolu_01AbC", ""},
		`"exec-1.2:3"`:                                {"exec-1.2:3", ""},
		`"` + long[:255] + `"`:                        {long[:255], ""},
		`"` + long + `"`:                              {"", ""},
		`"` + turn + `"`:                              {turn, turn},
		`"` + strings.ToUpper(turn) + `"`:             {strings.ToUpper(turn), turn},
		`"{` + turn + `}"`:                            {"", ""},
		`"urn:uuid:` + turn + `"`:                     {"urn:uuid:" + turn, ""},
		`"` + strings.ReplaceAll(turn, "-", "") + `"`: {strings.ReplaceAll(turn, "-", ""), ""},
		`"cat /secret"`:                               {"", ""},
		`"a\u0000b"`:                                  {"", ""},
		`"a\n"`:                                       {"", ""},
		`""`:                                          {"", ""},
		`null`:                                        {"", ""},
		`5`:                                           {"", ""},
		`true`:                                        {"", ""},
		`["toolu_01AbC"]`:                             {"", ""},
		`{"id":"toolu_01AbC"}`:                        {"", ""},
	} {
		var d Decision
		require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"tool_call_id":%s,"turn_id":%s,"tool_kind":"shell"}`, raw, raw)), &d), raw)
		assert.Equal(t, want, [2]string{d.ToolCallID.toolCallID(), d.TurnID.turnID()}, raw)
		assert.Equal(t, "shell", d.ToolKind, raw)
	}
}

// The ids are stored with the decision and change nothing else: not what is
// stored, not the events, and not which decision was sent before.
func TestSave_CallIDs_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		from := Client{UserID: 7, AgentType: models.AgentTypeCodex}
		with := func(id, call, turn string) *Decision {
			d := report(id, now)
			d.ToolCallID, d.TurnID = OptionalID(call), OptionalID(turn)
			return d
		}
		got, err := Save(db, from, []*Decision{
			with("a-00000000000000", "toolu_1", strings.ToUpper(turn)),
			with("b-00000000000000", "cat /secret", strings.Repeat("a", 5000)),
			with("c-00000000000000", "toolu_1", turn), // the same call again is another decision
			report("d-00000000000000", now),
		}, now)
		require.NoError(t, err)
		assert.Equal(t, Result{Stored: 4}, got)
		got, err = Save(db, from, []*Decision{with("a-00000000000000", "toolu_2", ""), with("d-00000000000000", "toolu_3", turn)}, now.Add(time.Second))
		require.NoError(t, err)
		assert.Equal(t, Result{}, got, "sent before, whatever the ids")

		var rows []models.ToolDecision
		require.NoError(t, db.Order("decision_id").Find(&rows).Error)
		var ids [][2]string
		for _, r := range rows {
			ids = append(ids, [2]string{r.ToolCallID, r.TurnID})
		}
		assert.Equal(t, [][2]string{{"toolu_1", turn}, {}, {"toolu_1", turn}, {}}, ids)

		var events []models.ComplianceEvent
		require.NoError(t, db.Find(&events).Error)
		require.Len(t, events, 1, "one rule, one event")
		assert.Contains(t, events[0].Metadata, `"count":4`)
		assert.NotContains(t, events[0].Metadata, "toolu_1")
		assert.NotContains(t, events[0].Metadata, turn)
	})
}
