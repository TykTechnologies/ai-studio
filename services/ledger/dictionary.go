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

// The dictionary (models.LedgerFingerprint) is made from the raw rows. Each
// namespace has its own, made only from what edges with its credentials
// reported. The numbers are estimates, not measured on real use.
const (
	dictionaryInterval = time.Hour
	// dictionaryWindow is how far back a pass looks for sessions.
	dictionaryWindow = 24 * time.Hour
	// sharedSessions is in how many sessions of the window a block has to be
	// to get in.
	sharedSessions = 5
	// A namespace has at most maxDictionary entries, those seen last, and none
	// that was not seen for dictionaryAge.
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
		w := window{
			"from": d.now().UTC().Add(-dictionaryWindow), "version": contextledger.FPVersion, "key": keys[0].ID,
			"static": contextledger.PartStatic, "meta": contextledger.KindClientMeta,
			"sessions": sharedSessions, "max": maxDictionary,
			"model": contextledger.SourceModel, "llm": settings.ClassifierLLMID,
		}
		if err := w.addShared(db); err != nil {
			return fmt.Errorf("adding shared blocks: %w", err)
		}
		if settings.ClassifierLLMID != nil {
			if err := w.addCategories(db); err != nil {
				return fmt.Errorf("adding categories: %w", err)
			}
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
	AND c.edge_namespace IS NOT NULL
	AND c.fp_version = @version AND c.key_id = @key AND b.part = @static AND b.kind <> @meta`

// addShared writes the entries of the blocks that many sessions of a namespace
// have, and of those that are in its dictionary already.
func (w window) addShared(db *gorm.DB) error {
	var found []struct {
		Namespace           string
		Fingerprint         []byte
		Kind                contextledger.Kind
		Name                string
		Bytes               int
		Sessions            int64
		FirstSeen, LastSeen analytics.ScanTime
	}
	if err := db.Raw(`SELECT * FROM (
		SELECT s.namespace, s.fingerprint, MIN(s.kind) AS kind, MIN(s.name) AS name, MAX(s.bytes) AS bytes,
			COUNT(*) AS sessions, MIN(s.first_at) AS first_seen, MAX(s.last_at) AS last_seen,
			ROW_NUMBER() OVER (PARTITION BY s.namespace ORDER BY MAX(s.last_at) DESC, s.fingerprint) AS place
		FROM (SELECT c.edge_namespace AS namespace, b.fingerprint, c.app_id, c.user_id, c.session_id, MIN(b.kind) AS kind, MIN(b.name) AS name,
				MAX(b.bytes) AS bytes, MIN(b.called_at) AS first_at, MAX(b.called_at) AS last_at
				FROM ledger_blocks b`+staticJoin+`
			GROUP BY c.edge_namespace, b.fingerprint, c.app_id, c.user_id, c.session_id) s
		GROUP BY s.namespace, s.fingerprint
		HAVING COUNT(*) >= @sessions OR EXISTS (SELECT 1 FROM ledger_fingerprints f
			WHERE f.namespace = s.namespace AND f.fp_version = @version AND f.key_id = @key AND f.fingerprint = s.fingerprint)
		) shared WHERE place <= @max`, map[string]any(w)).Scan(&found).Error; err != nil || len(found) == 0 {
		return err
	}
	entries := make([]models.LedgerFingerprint, len(found))
	for i, f := range found {
		entries[i] = models.LedgerFingerprint{
			Namespace: f.Namespace,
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
		Columns: []clause.Column{{Name: "namespace"}, {Name: "fp_version"}, {Name: "key_id"}, {Name: "fingerprint"}},
		DoUpdates: clause.Assignments(map[string]any{
			"sessions": keep("sessions", ">"), "first_seen_at": keep("first_seen_at", "<"), "last_seen_at": keep("last_seen_at", ">"),
		}),
	}).CreateInBatches(&entries, 500).Error
}

// addCategories writes the categories the classifier gave the entries, per
// taxonomy version: the most confident answer, and once there is one, that. A
// rule's category says nothing new, as every edge has the rules.
func (w window) addCategories(db *gorm.DB) error {
	var found []struct {
		models.LedgerFingerprintCategory
		Kind contextledger.Kind
		Name string
	}
	// The entry is looked up per group and not joined: with a join, Postgres can
	// choose to read the blocks again for every entry.
	const entry = ` FROM ledger_fingerprints f
			WHERE f.namespace = c.edge_namespace AND f.fp_version = @version AND f.key_id = @key AND f.fingerprint = b.fingerprint)`
	if err := db.Raw(`SELECT (SELECT f.id`+entry+` AS fingerprint_id, MIN(b.kind) AS kind, MIN(b.name) AS name,
			c.taxonomy_version_id, b.category_id, b.source, b.classifier_llm_id, MAX(b.confidence) AS confidence
		FROM ledger_blocks b`+staticJoin+` AND b.source = @model AND b.classifier_llm_id = @llm
		GROUP BY c.edge_namespace, b.fingerprint, c.taxonomy_version_id, b.category_id, b.source, b.classifier_llm_id
		HAVING EXISTS (SELECT 1`+entry+`
		ORDER BY fingerprint_id, c.taxonomy_version_id, COALESCE(MAX(b.confidence), 0) DESC, b.category_id`, map[string]any(w)).Scan(&found).Error; err != nil {
		return err
	}
	versions := map[uint]parents{}
	var pairs []models.LedgerFingerprintCategory
	for _, f := range found {
		if n := len(pairs); n > 0 && pairs[n-1].FingerprintID == f.FingerprintID && pairs[n-1].TaxonomyVersionID == f.TaxonomyVersionID {
			continue // the first of an entry and version counts
		}
		tree, ok := versions[f.TaxonomyVersionID]
		if !ok {
			var err error
			if tree, err = parentsOf(db, f.TaxonomyVersionID); err != nil {
				return err
			}
			versions[f.TaxonomyVersionID] = tree
		}
		if tree.allow(f.Kind, f.Name, f.CategoryID) {
			pairs = append(pairs, f.LedgerFingerprintCategory)
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "fingerprint_id"}, {Name: "taxonomy_version_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"category_id", "source", "classifier_llm_id", "confidence", "updated_at"}),
		Where: clause.Where{Exprs: []clause.Expression{ // of an earlier classifier
			gorm.Expr("ledger_fingerprint_categories.classifier_llm_id <> excluded.classifier_llm_id")}},
	}).CreateInBatches(&pairs, 500).Error
}

// parents are the categories of a taxonomy version that a classifier can
// choose, each with the one it is part of, 0 for none.
type parents map[contextledger.CategoryID]contextledger.CategoryID

func parentsOf(db *gorm.DB, version uint) (parents, error) {
	choices, err := Choices(db, version)
	if err != nil {
		return nil, err
	}
	out := parents{}
	for _, c := range choices {
		out[c.CategoryID] = 0
		if c.ParentID != nil {
			out[c.CategoryID] = *c.ParentID
		}
	}
	return out, nil
}

// allow reports whether an edge can have a row with this category from a model
// for a static block, as far as its kind and name tell. The rule's own category
// is none: when the model confirms it, the row stays the rule's
// (classify.Placement), so the hub does not learn of it.
func (p parents) allow(kind contextledger.Kind, name string, category contextledger.CategoryID) bool {
	if _, ok := p[category]; !ok {
		return false
	}
	if kind == contextledger.KindText {
		return true // the rules go by the text
	}
	if kind != contextledger.KindToolDef {
		return false
	}
	placed, _ := contextledger.Rule(contextledger.PartStatic, contextledger.Block{Kind: kind, Name: name}, "")
	for range p { // from the parent on, as the category itself is not allowed
		if category = p[category]; category == 0 || category == placed {
			break
		}
	}
	return category == placed
}

func (d *dictionary) prune(db *gorm.DB, key int32) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("fp_version <> ? OR key_id <> ? OR last_seen_at < ?", contextledger.FPVersion, key, d.now().UTC().Add(-dictionaryAge)).
			Delete(&models.LedgerFingerprint{}).Error; err != nil {
			return err
		}
		places := tx.Model(&models.LedgerFingerprint{}).
			Select("id, ROW_NUMBER() OVER (PARTITION BY namespace ORDER BY last_seen_at DESC, fingerprint) AS place")
		if err := tx.Where("id IN (?)", tx.Table("(?) AS places", places).Select("id").Where("place > ?", maxDictionary)).Delete(&models.LedgerFingerprint{}).Error; err != nil {
			return err
		}
		return tx.Where("fingerprint_id NOT IN (?)", tx.Model(&models.LedgerFingerprint{}).Select("id")).
			Delete(&models.LedgerFingerprintCategory{}).Error
	})
}

// KnownFor says whose pairs KnownCategories returns: those for edges of a
// namespace (canonical), by the classifier in use.
type KnownFor struct {
	Namespace         string
	KeyID             uint32
	TaxonomyVersionID uint
	ClassifierLLMID   uint
}

// Known is a category the dictionary has for a block.
type Known struct {
	Fingerprint []byte
	CategoryID  contextledger.CategoryID
}

// KnownCategories are the pairs of a namespace, sorted by fingerprint.
func KnownCategories(db *gorm.DB, of KnownFor) ([]Known, error) {
	var out []Known
	err := db.Table("ledger_fingerprints f").Select("f.fingerprint, p.category_id").
		Joins("JOIN ledger_fingerprint_categories p ON p.fingerprint_id = f.id").
		Where("f.namespace = ? AND f.fp_version = ? AND f.key_id = ? AND p.taxonomy_version_id = ? AND p.classifier_llm_id = ?",
			of.Namespace, contextledger.FPVersion, int32(of.KeyID), of.TaxonomyVersionID, of.ClassifierLLMID).
		Order("f.fingerprint").Scan(&out).Error
	return out, err
}
