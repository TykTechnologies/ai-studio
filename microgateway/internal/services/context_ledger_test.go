package services

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// ledgerRecorder is a recorder that is not the edge's yet, on an edge that has
// no key from the hub.
func ledgerRecorder(t *testing.T) (*capture.Recorder, <-chan *capture.Entry) {
	t.Helper()
	entries := make(chan *capture.Entry, 1)
	r := capture.New(func(e *capture.Entry) bool { entries <- e; return true }, capture.Options{})
	reset := func() {
		capture.Install(nil)
		installContextLedger(nil)
	}
	reset()
	setAgentTracingKeyCrypto(NewCryptoService(agentTracingTestEncKey))
	t.Cleanup(func() { reset(); _ = r.Close(context.Background()) })
	return r, entries
}

func ledgerConfig(t *testing.T) *pb.ContextLedgerConfig {
	return &pb.ContextLedgerConfig{KeyId: 7, KeyEncrypted: encryptedTracingKey(t, bytes.Repeat([]byte{0x3C}, contextledger.KeySize)),
		FpVersion: contextledger.FPVersion, TaxonomyVersionId: 5}
}

// The hub's snapshot turns the ledger on, with the key the hub's fingerprints
// have, and one without the settings turns it off.
func TestEdgeSync_ContextLedger(t *testing.T) {
	r, entries := ledgerRecorder(t)
	StartContextLedger(r, nil)
	require.False(t, r.On())
	sync := NewEdgeSyncService(setupEdgeSyncTestDB(t), "ns")
	apply := func(version string, c *pb.ContextLedgerConfig) {
		t.Helper()
		require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, EdgeNamespace: "ns", SnapshotTime: timestamppb.Now(), ContextLedger: c}))
	}
	hub, err := contextledger.NewKey(7, bytes.Repeat([]byte{0x3C}, contextledger.KeySize))
	require.NoError(t, err)
	apply("1", ledgerConfig(t))
	require.True(t, r.On())
	block := contextledger.Block{Kind: contextledger.KindText, Role: contextledger.RoleAssistant, Form: contextledger.FormText, Body: "ok"}
	r.Record(&capture.Call{
		Row:     models.LedgerCall{SessionID: "s", WireFormat: contextledger.FormatAnthropic},
		Request: []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		Response: func() ([]contextledger.Block, error) {
			return []contextledger.Block{block}, nil
		},
	})
	select {
	case e := <-entries:
		assert.EqualValues(t, 7, e.Call.KeyID)
		assert.EqualValues(t, 5, e.Call.TaxonomyVersionID)
		fp := hub.Fingerprint(block)
		assert.Equal(t, fp[:], e.Blocks[len(e.Blocks)-1].Fingerprint)
	case <-time.After(10 * time.Second):
		t.Fatal("no rows")
	}
	apply("2", nil)
	assert.False(t, r.On())
}

// Instruction files are too, apart from tool definitions.
func TestEdgeSync_InstructionFiles(t *testing.T) {
	r, entries := ledgerRecorder(t)
	StartContextLedger(r, nil)
	for i, c := range []struct {
		version uint32
		want    int
	}{{0, 0}, {contextledger.FilesVersion, 1}, {contextledger.FilesVersion + 1, 0}} {
		config := ledgerConfig(t)
		config.InstructionFileVersion = c.version
		installContextLedger(config)
		r.Record(&capture.Call{
			Row: models.LedgerCall{SessionID: string(rune('a' + i)), WireFormat: contextledger.FormatAnthropic},
			Request: []byte(`{"tools":[{"name":"mcp__docs__search"}],"messages":[{"role":"user","content":"<system-reminder>\nCodebase and user instructions ` +
				`are shown below.\n\nContents of /w/CLAUDE.md (project instructions):\n\nx\n</system-reminder>"}]}`),
			Response:  func() ([]contextledger.Block, error) { return nil, nil },
			AgentType: "claude_code",
		})
		select {
		case e := <-entries:
			assert.Len(t, e.Files, c.want, c.version)
			assert.Equal(t, c.want > 0, e.AgentType != "", c.version)
			assert.Empty(t, e.Tools, c.version)
			assert.Len(t, e.Blocks, 2, c.version)
		case <-time.After(10 * time.Second):
			t.Fatal("no rows")
		}
	}
}

// Tool definitions are sent only to a hub that asks for them by rules this edge
// has: an older one gets the rows it knows.
func TestEdgeSync_ToolPins(t *testing.T) {
	r, entries := ledgerRecorder(t)
	StartContextLedger(r, nil)
	for i, c := range []struct {
		version uint32
		want    int
	}{{0, 0}, {contextledger.PinVersion, 1}, {contextledger.PinVersion + 1, 0}} {
		config := ledgerConfig(t)
		config.ToolPinVersion = c.version
		installContextLedger(config)
		r.Record(&capture.Call{
			Row:       models.LedgerCall{SessionID: string(rune('a' + i)), WireFormat: contextledger.FormatAnthropic},
			Request:   []byte(`{"tools":[{"name":"mcp__docs__search"}],"messages":[{"role":"user","content":"hi"}]}`),
			Response:  func() ([]contextledger.Block, error) { return nil, nil },
			AgentType: "claude_code",
		})
		select {
		case e := <-entries:
			assert.Len(t, e.Tools, c.want, c.version)
			assert.Equal(t, c.want > 0, e.AgentType != "", c.version)
			assert.Len(t, e.Blocks, 2, c.version)
		case <-time.After(10 * time.Second):
			t.Fatal("no rows")
		}
	}
}

// ledgerOutbox takes calls as the pulse plugin does.
type ledgerOutbox chan *capture.Entry

func (o ledgerOutbox) BufferLedgerEntry(e *capture.Entry) bool { o <- e; return true }
func (o ledgerOutbox) HoldLedgerEntry(e *capture.Entry) (func([]classify.Placement), bool) {
	return func([]classify.Placement) { o <- e }, true
}

// The classifier gets its settings with the ledger's, whichever of the recorder
// and the snapshot is first, and is asked nothing once they have none. Closing
// the ledger waits for what it is asked.
func TestContextLedger_Classifier(t *testing.T) {
	for name, first := range map[string]bool{"settings first": true, "recorder first": false} {
		t.Run(name, func(t *testing.T) {
			_, _ = ledgerRecorder(t)
			out := make(ledgerOutbox, 4)
			var asked atomic.Int32
			classifier := classify.New(out, func(_ context.Context, id uint, _ *decisions.Request) (*decisions.Response, error) {
				assert.EqualValues(t, 5, id)
				asked.Add(1)
				time.Sleep(50 * time.Millisecond)
				return nil, nil
			})
			r := capture.New(classifier.Take, capture.Options{})
			cfg := ledgerConfig(t)
			cfg.Classifier = &pb.LedgerClassifierConfig{LlmId: 5, Model: "m", Sample: 1, ReadableLlmIds: []uint32{1},
				Categories: []*pb.LedgerCategoryConfig{{Id: 1, Key: "a", Name: "A"}, {Id: 2, Key: "b", Name: "B"}}}
			hub, err := contextledger.NewKey(7, bytes.Repeat([]byte{0x3C}, contextledger.KeySize))
			require.NoError(t, err)
			known := hub.Fingerprint(contextledger.Block{Kind: contextledger.KindToolResult, Role: contextledger.RoleUser, Form: contextledger.FormText, Body: "known"})
			cfg.KnownFingerprints = []*pb.KnownFingerprintConfig{
				{Fingerprint: known[:], CategoryId: 2}, {Fingerprint: known[:4], CategoryId: 1}, {Fingerprint: known[:], CategoryId: 1 << 15}, {},
			}
			if first {
				installContextLedger(cfg)
				StartContextLedger(r, classifier)
			} else {
				StartContextLedger(r, classifier)
				installContextLedger(cfg)
			}
			t.Cleanup(func() { StartContextLedger(nil, nil) })
			call := func(session string) {
				r.Record(&capture.Call{
					Row:      models.LedgerCall{SessionID: session, LLMID: 1, WireFormat: contextledger.FormatAnthropic},
					Request:  []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"` + session + `"}]}]}`),
					Response: func() ([]contextledger.Block, error) { return nil, nil },
				})
			}
			call("1")
			<-out
			assert.EqualValues(t, 1, asked.Load())
			call("known")
			e := <-out
			assert.EqualValues(t, 1, asked.Load(), "the hub knows it")
			require.Len(t, e.Blocks, 1)
			assert.Equal(t, []any{contextledger.CategoryID(2), contextledger.SourceCache}, []any{e.Blocks[0].CategoryID, e.Blocks[0].Source})
			installContextLedger(ledgerConfig(t))
			call("2")
			<-out
			assert.EqualValues(t, 1, asked.Load(), "no classifier any more")
			installContextLedger(cfg)
			call("3")
			require.NoError(t, CloseContextLedger(context.Background()))
			assert.Len(t, out, 1)
			assert.NoError(t, CloseContextLedger(context.Background()), "again")
		})
	}
}

// The settings, the recorder and the decryption key come in any order.
func TestContextLedger_StartOrder(t *testing.T) {
	type step struct {
		name string
		do   func(t *testing.T, r *capture.Recorder)
	}
	settings := step{"settings", func(t *testing.T, _ *capture.Recorder) { installContextLedger(ledgerConfig(t)) }}
	recorder := step{"recorder", func(_ *testing.T, r *capture.Recorder) { StartContextLedger(r, nil) }}
	crypto := step{"key", func(*testing.T, *capture.Recorder) {
		setAgentTracingKeyCrypto(NewCryptoService(agentTracingTestEncKey))
	}}
	for _, order := range [][]step{{settings, recorder, crypto}, {settings, crypto, recorder}, {recorder, settings, crypto},
		{recorder, crypto, settings}, {crypto, settings, recorder}, {crypto, recorder, settings}} {
		t.Run(order[0].name+" "+order[1].name+" "+order[2].name, func(t *testing.T) {
			r, _ := ledgerRecorder(t)
			agentTracingKeyCrypto.Store(cryptoHolder{})
			for _, s := range order {
				assert.False(t, r.On(), "before %s", s.name)
				s.do(t, r)
			}
			assert.True(t, r.On())
		})
	}
}

// Settings the edge cannot use turn the ledger off. It never keeps an older key.
func TestContextLedger_Rejects(t *testing.T) {
	r, _ := ledgerRecorder(t)
	StartContextLedger(r, nil)
	for name, change := range map[string]func(*pb.ContextLedgerConfig){
		"zero id":     func(c *pb.ContextLedgerConfig) { c.KeyId = 0 },
		"not base64":  func(c *pb.ContextLedgerConfig) { c.KeyEncrypted = "%%%" },
		"no key":      func(c *pb.ContextLedgerConfig) { c.KeyEncrypted = "" },
		"tampered":    func(c *pb.ContextLedgerConfig) { c.KeyEncrypted = c.KeyEncrypted[:len(c.KeyEncrypted)-4] + "AAAA" },
		"short key":   func(c *pb.ContextLedgerConfig) { c.KeyEncrypted = encryptedTracingKey(t, []byte("short")) },
		"other rules": func(c *pb.ContextLedgerConfig) { c.FpVersion++ },
		"no version":  func(c *pb.ContextLedgerConfig) { c.FpVersion = 0 },
	} {
		installContextLedger(ledgerConfig(t))
		require.True(t, r.On(), name)
		c := ledgerConfig(t)
		change(c)
		installContextLedger(c)
		assert.False(t, r.On(), name)
	}
}
