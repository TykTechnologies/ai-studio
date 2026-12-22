package models_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ledgerEdge stores calls as an edge sends them: a call has rows only for the
// blocks its thread's last call did not have.
type ledgerEdge struct {
	t       *testing.T
	db      *gorm.DB
	key     *contextledger.Key
	session string
	at      time.Time
	calls   int
	threads map[string][]contextledger.Hash
}

func newLedgerEdge(t *testing.T, db *gorm.DB, session string) *ledgerEdge {
	e := &ledgerEdge{t: t, db: db, session: session, at: time.Now().UTC().Truncate(time.Microsecond)}
	e.restart(1)
	return e
}

// restart forgets every thread; another key id is another key.
func (e *ledgerEdge) restart(keyID uint32) {
	key, err := contextledger.NewKey(keyID, []byte(strings.Repeat(string(rune('a'+keyID)), contextledger.KeySize)))
	require.NoError(e.t, err)
	e.key, e.threads = key, map[string][]contextledger.Hash{}
}

// send stores a call with these user texts as its messages.
func (e *ledgerEdge) send(thread string, texts ...string) {
	e.t.Helper()
	var elems []map[string]string
	for _, text := range texts {
		elems = append(elems, map[string]string{"type": "text", "text": text})
	}
	body, err := json.Marshal(map[string]any{"system": "You are an agent.", "messages": []any{map[string]any{"role": "user", "content": elems}}})
	require.NoError(e.t, err)
	req, err := contextledger.ReadRequest(contextledger.FormatAnthropic, body)
	require.NoError(e.t, err)

	e.calls++
	call := ledgerCall(e.at.Add(time.Duration(e.calls) * time.Millisecond))
	call.SessionID, call.ThreadID, call.KeyID = e.session, thread, int32(e.key.ID())
	call.RequestID, call.MessageBlocks = uuid.NewString(), len(req.Messages)
	row := func(part contextledger.Part, i int, b contextledger.Block, chain []byte) models.LedgerBlock {
		fp := e.key.Fingerprint(b)
		return models.LedgerBlock{CallID: call.CallID, CalledAt: call.CalledAt, Part: part, Ordinal: i, Kind: b.Kind, Role: b.Role,
			Fingerprint: fp[:], ChainHash: chain, Bytes: len(b.Body), CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceRule}
	}
	var rows []models.LedgerBlock
	last, known := e.threads[thread]
	if !known {
		for i, b := range req.Static {
			rows = append(rows, row(contextledger.PartStatic, i, b, nil))
		}
	}
	var chain contextledger.Hash
	var chains []contextledger.Hash
	for i, b := range req.Messages {
		chain = e.key.Chain(chain, e.key.Fingerprint(b))
		chains = append(chains, chain)
		if i >= len(last) || last[i] != chain {
			sum := chain
			rows = append(rows, row(contextledger.PartInput, i, b, sum[:]))
		}
	}
	e.threads[thread] = chains
	rows = append(rows, row(contextledger.PartOutput, 0, contextledger.Block{Kind: contextledger.KindText, Role: contextledger.RoleAssistant, Body: "ok"}, nil))
	require.NoError(e.t, e.db.Create(call).Error)
	require.NoError(e.t, e.db.Create(&rows).Error)
}

func TestSessionLedgerBlocks_Postgres(t *testing.T) {
	cases := []struct {
		name  string
		calls func(e *ledgerEdge)
		// The stored rows of message blocks, and those that count.
		rows, messages, static int
	}{
		{"every call adds to the last", func(e *ledgerEdge) {
			e.send("", "a", "b")
			e.send("", "a", "b", "c")
		}, 3, 3, 1},
		{"a restart in between", func(e *ledgerEdge) {
			e.send("", "a", "b")
			e.restart(1)
			e.send("", "a", "b", "c")
		}, 5, 3, 1},
		{"the same file read twice, with a restart in between", func(e *ledgerEdge) {
			e.send("", "read f", "contents of f")
			e.restart(1)
			e.send("", "read f", "contents of f", "read f", "contents of f")
		}, 6, 4, 1},
		// The two kept blocks are sent again behind the summary: new context,
		// which the vendor's cache does not have.
		{"a compaction", func(e *ledgerEdge) {
			e.send("", "a", "b", "c", "d")
			e.send("", "summary", "c", "d")
		}, 7, 7, 1},
		{"a retry of a compacted call after a restart", func(e *ledgerEdge) {
			e.send("", "a", "b", "c", "d")
			e.send("", "summary", "c", "d")
			e.restart(1)
			e.send("", "summary", "c", "d")
		}, 10, 7, 1},
		// The copied history is context of the sub-agent's own.
		{"a sub-agent that starts with its parent's history", func(e *ledgerEdge) {
			e.send("", "a", "b")
			e.send("agent-1", "a", "b", "task")
			e.send("", "a", "b", "report")
		}, 6, 6, 1},
		{"a new key", func(e *ledgerEdge) {
			e.send("", "a")
			e.restart(2)
			e.send("", "a", "b")
		}, 3, 3, 2},
	}
	pgtest.ForEachEngine(t, func(t *testing.T, engine pgtest.Engine, db *gorm.DB) {
		if engine == pgtest.Postgres {
			ledgerPartitions(t, db)
		}
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				e := newLedgerEdge(t, db, fmt.Sprint("s", i))
				c.calls(e)
				var rows int64
				require.NoError(t, db.Raw(`SELECT COUNT(*) FROM ledger_blocks b JOIN ledger_calls c ON c.call_id = b.call_id
					WHERE c.session_id = ? AND b.part = ?`, e.session, contextledger.PartInput).Scan(&rows).Error)
				assert.EqualValues(t, c.rows, rows, "stored")

				blocks, err := models.SessionLedgerBlocks(db, 1, 2, e.session)
				require.NoError(t, err)
				counted := map[contextledger.Part]int{}
				for i, b := range blocks {
					counted[b.Part]++
					assert.Positive(t, b.Bytes)
					if i > 0 {
						assert.False(t, b.CalledAt.Before(blocks[i-1].CalledAt), "in the order sent")
					}
				}
				assert.Equal(t, map[contextledger.Part]int{contextledger.PartStatic: c.static, contextledger.PartInput: c.messages}, counted)

				other, err := models.SessionLedgerBlocks(db, 1, 3, e.session)
				require.NoError(t, err)
				assert.Empty(t, other, "another user's session with the same id")
			})
		}
	})
}

// Of a block with several rows, the first counts.
func TestSessionLedgerBlocks_FirstRow_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, engine pgtest.Engine, db *gorm.DB) {
		if engine == pgtest.Postgres {
			ledgerPartitions(t, db)
		}
		e := newLedgerEdge(t, db, "s")
		e.send("", "a")
		first, err := models.SessionLedgerBlocks(db, 1, 2, "s")
		require.NoError(t, err)
		require.Len(t, first, 2)
		e.restart(1)
		e.send("", "a")
		again, err := models.SessionLedgerBlocks(db, 1, 2, "s")
		require.NoError(t, err)
		assert.Equal(t, first, again)
	})
}
