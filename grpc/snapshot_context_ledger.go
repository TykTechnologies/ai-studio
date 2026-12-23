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
// keys. Without a usable key the ledger is left out, and edges record nothing.
func (s *ControlServer) snapshotContextLedger() (*pb.ContextLedgerConfig, error) {
	if !config.IsEnterprise() {
		return nil, nil
	}
	var settings []models.LedgerSettings
	if err := s.db.Where("id = ? AND enabled = ?", 1, true).Find(&settings).Error; err != nil || len(settings) == 0 {
		return nil, err
	}
	version := settings[0].TaxonomyVersionID
	if version == 0 {
		var starter models.Taxonomy
		if err := s.db.Where("slug = ?", contextledger.StarterTaxonomy).First(&starter).Error; err != nil {
			return nil, err
		}
		if starter.CurrentVersionID == nil {
			return nil, errors.New("the starter taxonomy has no published version")
		}
		version = *starter.CurrentVersionID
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
		logger.Log.Error().Err(err).Msg("Context ledger: leaving it out of the snapshot; edges record nothing")
		return nil, nil
	}
	return &pb.ContextLedgerConfig{FpVersion: contextledger.FPVersion, KeyId: id, KeyEncrypted: sealed, TaxonomyVersionId: uint32(version)}, nil
}
