package services

import (
	"encoding/base64"
	"sync"
	"sync/atomic"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

var (
	// appliedContextLedger is the ledger settings of the latest applied
	// snapshot, which can arrive before the decryption key or the recorder is
	// there.
	appliedContextLedger atomic.Pointer[pb.ContextLedgerConfig]
	contextLedgerMu      sync.Mutex
)

// StartContextLedger makes r this edge's ledger recorder and gives it the key
// the hub has sent, now or later.
func StartContextLedger(r *capture.Recorder) {
	capture.Install(r)
	installContextLedger(appliedContextLedger.Load())
}

// installContextLedger applies the context ledger settings of an applied
// snapshot. The key is decrypted into memory only, never written to the edge
// database or logged. Without the settings (the ledger is off on the hub), a
// usable key or rules this edge knows, nothing is recorded.
func installContextLedger(c *pb.ContextLedgerConfig) {
	contextLedgerMu.Lock()
	defer contextLedgerMu.Unlock()
	appliedContextLedger.Store(c)
	r := capture.Installed()
	if r == nil {
		return
	}
	r.SetKey(contextLedgerKey(c), uint(c.GetTaxonomyVersionId()))
}

func contextLedgerKey(c *pb.ContextLedgerConfig) *contextledger.Key {
	if c == nil {
		return nil
	}
	if c.FpVersion != contextledger.FPVersion {
		log.Warn().Uint32("fp_version", c.FpVersion).Msg("Context ledger: the hub asks for fingerprint rules this edge does not have; it records nothing until it is upgraded")
		return nil
	}
	h, _ := agentTracingKeyCrypto.Load().(cryptoHolder)
	if h.c == nil {
		return nil // setAgentTracingKeyCrypto installs it
	}
	encoded, err := h.c.Decrypt(c.KeyEncrypted)
	if err != nil {
		log.Error().Err(err).Msg("Context ledger: cannot decrypt the fingerprint key in the configuration snapshot; this edge records nothing")
		return nil
	}
	secret, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		log.Error().Msg("Context ledger: the fingerprint key in the configuration snapshot is malformed; this edge records nothing")
		return nil
	}
	key, err := contextledger.NewKey(c.KeyId, secret)
	if err != nil {
		log.Error().Err(err).Msg("Context ledger: the fingerprint key in the configuration snapshot is not usable; this edge records nothing")
		return nil
	}
	return key
}
