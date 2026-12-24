package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The dictionary (models.LedgerFingerprint) is made from the raw rows. The
// numbers are estimates, not measured on real use.
const (
	dictionaryInterval = time.Hour
	// dictionaryWindow is how far back a pass looks for sessions.
	dictionaryWindow = 24 * time.Hour
	// sharedSessions is in how many sessions of the window a block has to be
	// to get in.
	sharedSessions = 5
	// The dictionary has at most maxDictionary entries, those seen last, and
	// none that was not seen for dictionaryAge.
	maxDictionary = 5000
	dictionaryAge = 30 * 24 * time.Hour
)

// StartDictionary keeps the dictionary of shared static blocks, on the leading
// replica, until stop. In Community Edition it does nothing.
//
// stop has to be called before the lease is released.
func StartDictionary(db *gorm.DB, leader partition.Leader) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	d := &dictionary{db: dbhold.Unheld(db), leader: leader, now: time.Now}
	return repeat(leader, "context ledger dictionary", dictionaryInterval, d.update)
}

type dictionary struct {
	db     *gorm.DB
	leader partition.Leader
	now    func() time.Time // time.Now, except in tests
}

// update adds the blocks that have become shared, and removes what has not been
// seen for long, is too much or has hashes of another key. Repeating it changes
// nothing. While the ledger is off it only removes.
func (d *dictionary) update(ctx context.Context) error {
	if !d.leader.IsLeader() {
		return nil
	}
	db := d.db.WithContext(ctx)
	settings, err := Settings(db)
	if err != nil {
		return err
	}
	var keys []models.LedgerKey
	if err := db.Order("id DESC").Limit(1).Find(&keys).Error; err != nil || len(keys) == 0 {
		return err // without a key there are no rows yet
	}
	if settings.Enabled {
		var unplaced []contextledger.CategoryID
		for _, c := range contextledger.Unplaced {
			unplaced = append(unplaced, c.ID)
		}
		w := window{
			"from": d.now().UTC().Add(-dictionaryWindow), "version": contextledger.FPVersion, "key": keys[0].ID,
			"static": contextledger.PartStatic, "meta": contextledger.KindClientMeta,
			"sessions": sharedSessions, "max": maxDictionary,
			"rule": contextledger.SourceRule, "model": contextledger.SourceModel, "unplaced": unplaced,
		}
		if err := w.addShared(db); err != nil {
			return fmt.Errorf("adding shared blocks: %w", err)
		}
		if err := w.addCategories(db); err != nil {
			return fmt.Errorf("adding categories: %w", err)
		}
	}
	return d.prune(db, keys[0].ID)
}

// window are the parameters of the statements that read the raw rows.
type window map[string]any

// staticJoin limits ledger_blocks b to the static blocks of the window. A
// session has them once for each set of static blocks it had: on the call that
// brought it.
const staticJoin = ` JOIN ledger_calls c ON b.call_id = c.call_id AND b.called_at = c.called_at
	WHERE c.called_at >= @from AND b.called_at >= @from AND c.static_call_id = c.call_id
	AND c.fp_version = @version AND c.key_id = @key AND b.part = @static AND b.kind <> @meta`

// addShared writes the entries of the blocks that many sessions have, and of
// those that are in the dictionary already.
func (w window) addShared(db *gorm.DB) error {
	var found []struct {
		Fingerprint         []byte
		Kind                contextledger.Kind
		Name                string
		Bytes               int
		Sessions            int64
		FirstSeen, LastSeen analytics.ScanTime
	}
	if err := db.Raw(`SELECT s.fingerprint, MIN(s.kind) AS kind, MIN(s.name) AS name, MAX(s.bytes) AS bytes,
			COUNT(*) AS sessions, MIN(s.first_at) AS first_seen, MAX(s.last_at) AS last_seen
		FROM (SELECT b.fingerprint, c.app_id, c.user_id, c.session_id, MIN(b.kind) AS kind, MIN(b.name) AS name,
				MAX(b.bytes) AS bytes, MIN(b.called_at) AS first_at, MAX(b.called_at) AS last_at
				FROM ledger_blocks b`+staticJoin+`
			GROUP BY b.fingerprint, c.app_id, c.user_id, c.session_id) s
		GROUP BY s.fingerprint
		HAVING COUNT(*) >= @sessions OR s.fingerprint IN
			(SELECT fingerprint FROM ledger_fingerprints WHERE fp_version = @version AND key_id = @key)
		ORDER BY last_seen DESC, s.fingerprint LIMIT @max`, map[string]any(w)).Scan(&found).Error; err != nil || len(found) == 0 {
		return err
	}
	entries := make([]models.LedgerFingerprint, len(found))
	for i, f := range found {
		entries[i] = models.LedgerFingerprint{
			FPVersion: contextledger.FPVersion, KeyID: w["key"].(int32), Fingerprint: f.Fingerprint,
			Kind: f.Kind, Name: f.Name, Bytes: f.Bytes, Sessions: f.Sessions,
			FirstSeenAt: f.FirstSeen.UTC(), LastSeenAt: f.LastSeen.UTC(),
		}
	}
	keep := func(column, op string) clause.Expr {
		return gorm.Expr("CASE WHEN excluded." + column + " " + op + " ledger_fingerprints." + column +
			" THEN excluded." + column + " ELSE ledger_fingerprints." + column + " END")
	}
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "fp_version"}, {Name: "key_id"}, {Name: "fingerprint"}},
		DoUpdates: clause.Assignments(map[string]any{
			"sessions": keep("sessions", ">"), "first_seen_at": keep("first_seen_at", "<"), "last_seen_at": keep("last_seen_at", ">"),
		}),
	}).CreateInBatches(&entries, 500).Error
}

// addCategories writes the categories the window's rows give the entries, per
// taxonomy version. A rule's always counts, the latest first. A model's counts
// when there is no other yet, the most confident first, so that an entry does
// not change from pass to pass. Rows an edge placed with the dictionary say
// nothing new.
func (w window) addCategories(db *gorm.DB) error {
	var found []models.LedgerFingerprintCategory
	if err := db.Raw(`SELECT f.id AS fingerprint_id, c.taxonomy_version_id, b.category_id, b.source, b.classifier_llm_id,
			MAX(b.confidence) AS confidence
		FROM ledger_fingerprints f JOIN ledger_blocks b ON b.fingerprint = f.fingerprint`+staticJoin+`
			AND f.fp_version = c.fp_version AND f.key_id = c.key_id AND b.source IN (@rule, @model) AND b.category_id NOT IN @unplaced
		GROUP BY f.id, c.taxonomy_version_id, b.category_id, b.source, b.classifier_llm_id
		ORDER BY f.id, c.taxonomy_version_id, b.source, CASE WHEN b.source = @rule THEN MAX(b.called_at) END DESC,
			COALESCE(MAX(b.confidence), 0) DESC, b.category_id, b.classifier_llm_id`, map[string]any(w)).Scan(&found).Error; err != nil {
		return err
	}
	var pairs []models.LedgerFingerprintCategory
	for _, f := range found {
		if n := len(pairs); n > 0 && pairs[n-1].FingerprintID == f.FingerprintID && pairs[n-1].TaxonomyVersionID == f.TaxonomyVersionID {
			continue // the first of an entry and version counts
		}
		pairs = append(pairs, f)
	}
	if len(pairs) == 0 {
		return nil
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "fingerprint_id"}, {Name: "taxonomy_version_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"category_id", "source", "classifier_llm_id", "confidence", "updated_at"}),
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("excluded.source = ? AND (ledger_fingerprint_categories.source <> ? "+
			"OR ledger_fingerprint_categories.category_id <> excluded.category_id)", contextledger.SourceRule, contextledger.SourceRule)}},
	}).CreateInBatches(&pairs, 500).Error
}

func (d *dictionary) prune(db *gorm.DB, key int32) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("fp_version <> ? OR key_id <> ? OR last_seen_at < ?", contextledger.FPVersion, key, d.now().UTC().Add(-dictionaryAge)).
			Delete(&models.LedgerFingerprint{}).Error; err != nil {
			return err
		}
		last := tx.Model(&models.LedgerFingerprint{}).Select("id").Order("last_seen_at DESC, fingerprint").Limit(maxDictionary)
		if err := tx.Where("id NOT IN (?)", last).Delete(&models.LedgerFingerprint{}).Error; err != nil {
			return err
		}
		return tx.Where("fingerprint_id NOT IN (?)", tx.Model(&models.LedgerFingerprint{}).Select("id")).
			Delete(&models.LedgerFingerprintCategory{}).Error
	})
}
