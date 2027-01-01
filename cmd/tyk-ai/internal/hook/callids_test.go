package hook

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCallIDs: a decision has the ids that the client gave the call and its
// turn, as it sent them.
func TestCallIDs(t *testing.T) {
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed()
		w.rules()
		seen := 0
		for _, r := range recordings(t, agent) {
			d := w.check(string(r.Payload)).Decision
			if d == nil {
				continue
			}
			seen++
			var p struct {
				ToolUse string `json:"tool_use_id"`
				Prompt  string `json:"prompt_id"`
				Turn    string `json:"turn_id"`
			}
			require.NoError(t, json.Unmarshal(r.Payload, &p))
			assert.NotEmpty(t, p.ToolUse)
			assert.Equal(t, p.ToolUse, d.ToolCallID, "%s %s", agent, r.Payload)
			want := map[string]string{ClaudeCode: p.Prompt, Codex: p.Turn}[agent] // grok says none with a tool
			assert.Equal(t, agent == GrokBuild, want == "", "%s %s", agent, r.Payload)
			assert.Equal(t, want, d.TurnID, "%s %s", agent, r.Payload)
		}
		assert.NotZero(t, seen, agent)
	}
}

// TestCallIDs_InTraffic: the ids of a session are those of its model traffic,
// where agent tracing finds them. Codex gives its hook other ids of calls.
func TestCallIDs_InTraffic(t *testing.T) {
	for agent, calls := range map[string]bool{ClaudeCode: true, Codex: false} {
		traffic, err := os.ReadFile("../../../../testdata/agent_tracing/harness/" + clients[agent] + "/sessions.jsonl")
		require.NoError(t, err)
		f, err := os.Open(fixtures + clients[agent] + "/linux-x64/session.jsonl")
		require.NoError(t, err)
		defer f.Close()
		w := newWorld(t, agent)
		w.seed()
		w.rules()
		lines, seen := bufio.NewScanner(f), 0
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var r recorded
			require.NoError(t, json.Unmarshal(lines.Bytes(), &r))
			d := w.check(string(r.Payload)).Decision
			if d == nil {
				continue
			}
			seen++
			require.NotEmpty(t, d.TurnID)
			require.NotEmpty(t, d.ToolCallID)
			assert.Contains(t, string(traffic), d.TurnID)
			assert.Equal(t, calls, strings.Contains(string(traffic), d.ToolCallID), "%s %s", agent, d.ToolCallID)
		}
		require.NoError(t, lines.Err())
		assert.NotZero(t, seen, agent)
	}
}

// TestCallIDs_Unfit: an id that is missing or that Studio would not store is
// left out. The decision is the same, and so is what tells a repeated call.
func TestCallIDs_Unfit(t *testing.T) {
	const turn = "0199c0de-1111-7222-8333-abcdefabcdef"
	w := newWorld(t, ClaudeCode)
	w.seed()
	w.rules(deny("x", "shell:x *"))
	check := func(ids string) *Decision {
		t.Helper()
		r := w.check(`{"hook_event_name":"PreToolUse","session_id":"s",` + ids + `"cwd":"/w","tool_name":"Bash","tool_input":{"command":"x y"}}`)
		require.NotNil(t, r.Decision, ids)
		assert.Equal(t, "deny", r.Decision.Outcome, ids)
		return r.Decision
	}
	long := strings.Repeat("a", 256)
	for ids, want := range map[string][2]string{
		``: {},
		`"tool_use_id":"toolu_1","prompt_id":"` + turn + `",`:                  {"toolu_1", turn},
		`"tool_use_id":"` + long[:255] + `","prompt_id":"turn-1",`:             {long[:255], ""},
		`"tool_use_id":"` + long + `","prompt_id":"` + long + `",`:             {},
		`"tool_use_id":"cat /secret","prompt_id":"` + turn + `\n",`:            {},
		`"tool_use_id":7,"prompt_id":{"id":"` + turn + `"},`:                   {},
		`"tool_use_id":"toolu_1","prompt_id":"` + strings.ToUpper(turn) + `",`: {"toolu_1", strings.ToUpper(turn)},
		`"tool_use_id":"toolu_1","prompt_id":"{` + turn[1:len(turn)-1] + `}",`: {"toolu_1", ""},
	} {
		d := check(ids)
		assert.Equal(t, want, [2]string{d.ToolCallID, d.TurnID}, ids)
	}

	// The key of a call is that of an older tyk-ai, whose queue can be on the disk.
	assert.Equal(t, "3ed4454df8b26a40c30148aa", check(`"tool_use_id":"toolu_1","prompt_id":"`+turn+`",`).call)
	assert.NotEmpty(t, check(`"tool_use_id":"`+long+`",`).call)

	raw, err := json.Marshal(check(`"tool_use_id":"toolu_1","prompt_id":"` + turn + `",`))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"tool_call_id":"toolu_1","turn_id":"`+turn+`"`, "the names in toolrules.Decision")
	raw, err = json.Marshal(check(``))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "tool_call_id")
	assert.NotContains(t, string(raw), "turn_id")
}

// TestQueue_OlderLines: what an older tyk-ai left in the queue is sent, and an
// id waits in the queue with its decision.
func TestQueue_OlderLines(t *testing.T) {
	q := Queue{Dir: t.TempDir()}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	require.NoError(t, os.WriteFile(filepath.Join(q.Dir, "queue.jsonl"), []byte(`{"id":"old","decided_at":"`+at+`","session_id":"s","tool_kind":"shell","call":"k"}`+"\n"), 0o600))
	require.NoError(t, q.Add(t.Context(), decision("new", func(d *Decision) { d.ToolCallID, d.TurnID = "toolu_1", "t" })))
	got := map[string][2]string{}
	require.NoError(t, q.Send(t.Context(), func(_ context.Context, batch []Decision) error {
		for _, d := range batch {
			got[d.ID] = [2]string{d.ToolCallID, d.TurnID}
		}
		return nil
	}))
	assert.Equal(t, map[string][2]string{"old": {}, "new": {"toolu_1", "t"}}, got)
}

// TestQueue_FullCallIDs: when a full queue is trimmed, each decision that is kept
// has its own ids still, however long they are, and the rest is counted for its user.
func TestQueue_FullCallIDs(t *testing.T) {
	const each = 60
	dir := t.TempDir()
	as := func(user string) Queue { return Queue{Dir: dir, Login: "of " + user, User: user, limit: 20_000} }
	idsOf := func(id string) [2]string {
		return [2]string{id + strings.Repeat("-", 255-len(id)), "0199c0de-0000-7000-8000-000000000" + id[1:]}
	}
	trimmed := false
	for i := range 2 * each {
		q := as([]string{"ann", "bob"}[i%2])
		id := fmt.Sprintf("%s%03d", q.User[:1], i)
		require.NoError(t, q.Add(t.Context(), decision(id, func(d *Decision) {
			d.ToolCallID, d.TurnID = idsOf(id)[0], idsOf(id)[1]
			if i < 10 {
				d.Outcome = "deny"
			}
		})))
		require.NoError(t, q.MakeRoom(t.Context()))
		info, err := os.Stat(q.path("queue.jsonl"))
		require.NoError(t, err)
		require.LessOrEqual(t, info.Size(), q.limit)
		trimmed = trimmed || len(q.dropped("dropped.json")) > 0
	}
	require.True(t, trimmed)

	denied := 0
	for _, user := range []string{"bob", "ann"} {
		kept, q := 0, as(user)
		require.NoError(t, q.Send(t.Context(), func(_ context.Context, batch []Decision) error {
			for _, d := range batch {
				kept++
				assert.Equal(t, user[:1], d.ID[:1])
				assert.Equal(t, idsOf(d.ID), [2]string{d.ToolCallID, d.TurnID}, d.ID)
				if d.Outcome == "deny" {
					denied++
				}
			}
			return nil
		}))
		assert.Positive(t, kept, user)
		assert.Equal(t, each, kept+q.dropped("dropped.json")[user].Count, user)
	}
	assert.Equal(t, 10, denied, "the ones that are worth most")
}
