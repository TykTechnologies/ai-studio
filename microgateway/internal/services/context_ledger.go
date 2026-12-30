package services

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"sync"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

var (
	contextLedgerMu sync.Mutex
	// appliedContextLedger is the ledger settings of the latest applied
	// snapshot, which can arrive before the decryption key or the recorder is
	// there. It is used only under contextLedgerMu, so that nothing older
	// replaces it.
	appliedContextLedger *pb.ContextLedgerConfig
	// ledgerClassifier is behind the recorder; nil without one.
	ledgerClassifier *classify.Classifier
)

// StartContextLedger makes r this edge's ledger recorder and gives it the key
// the hub has sent, now or later. classifier is what r hands its calls to, nil
// for none.
func StartContextLedger(r *capture.Recorder, classifier *classify.Classifier) {
	capture.Install(r)
	contextLedgerMu.Lock()
	defer contextLedgerMu.Unlock()
	ledgerClassifier = classifier
	applyContextLedger()
}

// CloseContextLedger stops recording and waits, until ctx is done, for the calls
// that were handed over. Their rows are then queued for the hub.
func CloseContextLedger(ctx context.Context) error {
	r := capture.Installed()
	if r == nil {
		return nil
	}
	err := r.Close(ctx)
	contextLedgerMu.Lock()
	classifier := ledgerClassifier
	contextLedgerMu.Unlock()
	if classifier != nil {
		err = errors.Join(err, classifier.Close(ctx))
	}
	return err
}

// installContextLedger applies the context ledger settings of an applied
// snapshot. The key is decrypted into memory only, never written to the edge
// database or logged. Without the settings (the ledger is off on the hub), a
// usable key or rules this edge knows, nothing is recorded.
func installContextLedger(c *pb.ContextLedgerConfig) {
	contextLedgerMu.Lock()
	defer contextLedgerMu.Unlock()
	appliedContextLedger = c
	applyContextLedger()
}

// refreshContextLedger applies the latest settings again, once the recorder or
// the decryption key is there.
func refreshContextLedger() {
	contextLedgerMu.Lock()
	defer contextLedgerMu.Unlock()
	applyContextLedger()
}

func applyContextLedger() {
	if ledgerClassifier != nil {
		ledgerClassifier.SetConfig(ledgerClassifierConfig(appliedContextLedger))
	}
	if r := capture.Installed(); r != nil {
		r.SetToolPins(appliedContextLedger.GetToolPinVersion() == contextledger.PinVersion)
		r.SetInstructionFiles(appliedContextLedger.GetInstructionFileVersion() == contextledger.FilesVersion)
		r.SetKey(contextLedgerKey(appliedContextLedger), uint(appliedContextLedger.GetTaxonomyVersionId()))
	}
}

// knownCategories are the categories the hub knows of blocks, without those
// this edge cannot use.
func knownCategories(known []*pb.KnownFingerprintConfig) map[contextledger.Hash]contextledger.CategoryID {
	out := make(map[contextledger.Hash]contextledger.CategoryID, len(known))
	for _, k := range known {
		if len(k.Fingerprint) == len(contextledger.Hash{}) && k.CategoryId > 0 && k.CategoryId <= math.MaxInt16 {
			out[contextledger.Hash(k.Fingerprint)] = contextledger.CategoryID(k.CategoryId)
		}
	}
	return out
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
