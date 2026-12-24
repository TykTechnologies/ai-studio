package grpc

import (
	"encoding/base64"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// snapshotContextLedger is what edges need to write the context ledger
// (Enterprise): nil while it is off, so the default leaves the checksum as it
// was. The fingerprint key is encrypted with the microgateway key like LLM API
// keys. Without a usable key or a published taxonomy the ledger is left out, and
// edges record nothing; the rest of their configuration still goes out.
func (s *ControlServer) snapshotContextLedger() (*pb.ContextLedgerConfig, error) {
	if !config.IsEnterprise() {
		return nil, nil
	}
	var settings []models.LedgerSettings
	if err := s.db.Where("id = ? AND enabled = ?", 1, true).Find(&settings).Error; err != nil || len(settings) == 0 {
		return nil, err
	}
	leaveOut := func(err error) (*pb.ContextLedgerConfig, error) {
		logger.Log.Error().Err(err).Msg("Context ledger: leaving it out of the snapshot; edges record nothing")
		return nil, nil
	}
	version := settings[0].TaxonomyVersionID
	if version == 0 {
		var starter []models.Taxonomy
		if err := s.db.Where("slug = ?", contextledger.StarterTaxonomy).Limit(1).Find(&starter).Error; err != nil {
			return nil, err
		}
		if len(starter) == 0 || starter[0].CurrentVersionID == nil {
			return leaveOut(errors.New("the starter taxonomy has no published version"))
		}
		version = *starter[0].CurrentVersionID
	}
	id, key, err := models.CurrentLedgerKey(s.db)
	if err != nil && !errors.Is(err, models.ErrLedgerKeyUnusable) {
		return nil, err
	}
	var sealed string
	if err == nil {
		sealed, err = s.encryptForMicrogateway(base64.StdEncoding.EncodeToString(key))
	}
	if err != nil {
		return leaveOut(err)
	}
	// KnownFingerprints stays empty: the hub sends no pairs of its dictionary yet.
	return &pb.ContextLedgerConfig{FpVersion: contextledger.FPVersion, KeyId: id, KeyEncrypted: sealed, TaxonomyVersionId: uint32(version)}, nil
}
