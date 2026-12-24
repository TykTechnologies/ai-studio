package grpc

import (
	"encoding/base64"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
)

// snapshotContextLedger is what edges need to write the context ledger
// (Enterprise): nil while it is off, so the default leaves the checksum as it
// was. The fingerprint key is encrypted with the microgateway key like LLM API
// keys. Without a usable key or a published taxonomy the ledger is left out, and
// edges record nothing; the rest of their configuration still goes out. llms are
// the snapshot's.
func (s *ControlServer) snapshotContextLedger(llms []models.LLM) (*pb.ContextLedgerConfig, error) {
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
	out := &pb.ContextLedgerConfig{FpVersion: contextledger.FPVersion, KeyId: id, KeyEncrypted: sealed, TaxonomyVersionId: uint32(version)}
	out.Classifier, err = s.snapshotLedgerClassifier(&settings[0], version, llms)
	return out, err
}

// snapshotLedgerClassifier is the decision model edges ask about blocks, nil
// for none. One that can no longer be used is left out, and the blocks stay
// unclassified. llms are the snapshot's.
func (s *ControlServer) snapshotLedgerClassifier(settings *models.LedgerSettings, version uint, llms []models.LLM) (*pb.LedgerClassifierConfig, error) {
	if settings.ClassifierLLMID == nil || settings.ClassifierSample <= 0 {
		return nil, nil
	}
	llm, err := ledger.Classifier(s.db, *settings.ClassifierLLMID)
	if err != nil {
		return nil, err
	}
	if llm == nil {
		logger.Log.Warn().Uint("llm_id", *settings.ClassifierLLMID).
			Msg("Context ledger: the classifier LLM is gone, inactive, in a namespace or has no decision model as its default; edges don't ask it")
		return nil, nil
	}
	categories, err := ledger.Choices(s.db, version)
	if err != nil {
		return nil, err
	}
	out := &pb.LedgerClassifierConfig{LlmId: uint32(llm.ID), Model: llm.DefaultModel, Sample: settings.ClassifierSample}
	for _, l := range llms { // sorted by id
		if l.PrivacyScore <= llm.PrivacyScore {
			out.ReadableLlmIds = append(out.ReadableLlmIds, uint32(l.ID))
		}
	}
	for _, c := range categories {
		category := &pb.LedgerCategoryConfig{Id: uint32(c.CategoryID), Key: c.Key, Name: c.Name, Description: c.Description}
		if c.ParentID != nil {
			category.ParentId = uint32(*c.ParentID)
		}
		out.Categories = append(out.Categories, category)
	}
	return out, nil
}
