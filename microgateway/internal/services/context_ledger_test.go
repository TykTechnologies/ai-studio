package services

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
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
	StartContextLedger(r)
	require.False(t, r.On())
	sync := NewEdgeSyncService(setupEdgeSyncTestDB(t), "ns")
	apply := func(version string, c *pb.ContextLedgerConfig) {
		t.Helper()
		require.NoError(t, sync.SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, EdgeNamespace: "ns", SnapshotTime: timestamppb.Now(), ContextLedger: c}))
	}
	hub, err := contextledger.NewKey(7, bytes.Repeat([]byte{0x3C}, contextledger.KeySize))
	require.NoError(t, err)
	unknown := hub.Fingerprint(contextledger.Block{Kind: contextledger.KindOther, Role: contextledger.RoleAssistant, Form: contextledger.FormJSON, Name: "new_kind", Body: "{}"})
	cfg := ledgerConfig(t)
	cfg.KnownFingerprints = []*pb.KnownFingerprintConfig{
		{Fingerprint: unknown[:], CategoryId: 1000}, {Fingerprint: unknown[:4], CategoryId: 1001}, {Fingerprint: unknown[:], CategoryId: 1 << 15}, {},
	}
	apply("1", cfg)
	require.True(t, r.On())
	block := contextledger.Block{Kind: contextledger.KindText, Role: contextledger.RoleAssistant, Form: contextledger.FormText, Body: "ok"}
	r.Record(&capture.Call{
		Row:     models.LedgerCall{SessionID: "s", WireFormat: contextledger.FormatAnthropic},
		Request: []byte(`{"messages":[{"role":"user","content":"hi"}]}`),
		Response: func() ([]contextledger.Block, error) {
			return []contextledger.Block{
				{Kind: contextledger.KindOther, Role: contextledger.RoleAssistant, Form: contextledger.FormJSON, Name: "new_kind", Body: "{}"}, block}, nil
		},
	})
	select {
	case e := <-entries:
		assert.EqualValues(t, 7, e.Call.KeyID)
		assert.EqualValues(t, 5, e.Call.TaxonomyVersionID)
		known := e.Blocks[len(e.Blocks)-2]
		assert.Equal(t, []any{contextledger.CategoryID(1000), contextledger.SourceCache}, []any{known.CategoryID, known.Source}, "the hub's dictionary")
		fp := hub.Fingerprint(block)
		assert.Equal(t, fp[:], e.Blocks[len(e.Blocks)-1].Fingerprint)
	case <-time.After(10 * time.Second):
		t.Fatal("no rows")
	}
	apply("2", nil)
	assert.False(t, r.On())
}

// The settings, the recorder and the decryption key come in any order.
func TestContextLedger_StartOrder(t *testing.T) {
	type step struct {
		name string
		do   func(t *testing.T, r *capture.Recorder)
	}
	settings := step{"settings", func(t *testing.T, _ *capture.Recorder) { installContextLedger(ledgerConfig(t)) }}
	recorder := step{"recorder", func(_ *testing.T, r *capture.Recorder) { StartContextLedger(r) }}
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
	StartContextLedger(r)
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
