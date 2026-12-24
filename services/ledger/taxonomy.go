package ledger

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Taxonomies are what coding agents' context is sorted into. A published
// version never changes. To change a taxonomy, an administrator edits its draft,
// of which there is at most one, and publishes it as the next version. The
// built-in taxonomy can only be forked.

// What the taxonomy functions refuse. The errors wrap one of these.
var (
	ErrInvalidTaxonomy  = errors.New("invalid taxonomy")
	ErrTaxonomyNotFound = errors.New("not found")
	ErrTaxonomyConflict = errors.New("conflict")

	errBuiltin = fmt.Errorf("%w: a built-in taxonomy cannot be changed, only forked", ErrTaxonomyConflict)
)

const (
	maxCategories          = decisions.MaxSystemOneChoices
	maxCategoryKey         = 128
	maxTaxonomyName        = 255
	maxTaxonomyDescription = 1000
	// maxCategoryDescription is short as the classifier is told all of them
	// with every block.
	maxCategoryDescription = 500
	maxCategoryID          = math.MaxInt16
)

var (
	taxonomySlug = regexp.MustCompile(`^[a-z0-9]+(?:[-_][a-z0-9]+)*$`)
	categoryKey  = regexp.MustCompile(`^[a-z0-9_]+(?:\.[a-z0-9_]+)*$`)
)

// TaxonomyCategory is a category of a version, in the version's order.
type TaxonomyCategory struct {
	// ID is the category's number in the ledger. It is the same in every
	// taxonomy that has the key.
	ID contextledger.CategoryID `json:"id"`
	// Key is the category's stable name.
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Parent is the key of the category it is part of, "" for none.
	Parent string `json:"parent"`
}

// TaxonomyVersion is a version with its categories.
type TaxonomyVersion struct {
	models.TaxonomyVersion
	Categories []TaxonomyCategory
}

// TaxonomyWithVersions is a taxonomy with its versions, newest first.
type TaxonomyWithVersions struct {
	models.Taxonomy
	Versions []models.TaxonomyVersion
}

func invalidTaxonomy(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidTaxonomy}, args...)...)
}

// Taxonomies lists them all, the built-in ones first.
func Taxonomies(db *gorm.DB) ([]TaxonomyWithVersions, error) {
	var all []models.Taxonomy
	if err := db.Order("builtin DESC, name, id").Find(&all).Error; err != nil {
		return nil, err
	}
	var versions []models.TaxonomyVersion
	if err := db.Order("version DESC").Find(&versions).Error; err != nil {
		return nil, err
	}
	of := map[uint][]models.TaxonomyVersion{}
	for _, v := range versions {
		of[v.TaxonomyID] = append(of[v.TaxonomyID], v)
	}
	out := make([]TaxonomyWithVersions, len(all))
	for i, t := range all {
		out[i] = TaxonomyWithVersions{Taxonomy: t, Versions: of[t.ID]}
	}
	return out, nil
}

// Version returns a version of a taxonomy by its number.
func Version(db *gorm.DB, taxonomyID uint, number int) (TaxonomyVersion, error) {
	return readVersion(db, db.Where("taxonomy_id = ? AND version = ?", taxonomyID, number))
}

// Draft returns the draft of a taxonomy.
func Draft(db *gorm.DB, taxonomyID uint) (TaxonomyVersion, error) {
	return readVersion(db, db.Where("taxonomy_id = ? AND published_at IS NULL", taxonomyID))
}

// readVersion returns the version that where selects.
func readVersion(db, where *gorm.DB) (out TaxonomyVersion, err error) {
	var found []models.TaxonomyVersion
	if err := where.Limit(1).Find(&found).Error; err != nil {
		return out, err
	}
	if len(found) == 0 {
		return out, fmt.Errorf("the taxonomy version was %w", ErrTaxonomyNotFound)
	}
	out.TaxonomyVersion = found[0]
	var rows []struct {
		models.TaxonomyCategory
		Key       string
		ParentKey string
	}
	err = db.Table("taxonomy_categories AS c").
		Select("c.*, k.key AS key, COALESCE(p.key, '') AS parent_key").
		Joins("JOIN ledger_categories AS k ON k.id = c.category_id").
		Joins("LEFT JOIN ledger_categories AS p ON p.id = c.parent_id").
		Where("c.taxonomy_version_id = ?", out.ID).Order("c.position").Scan(&rows).Error
	out.Categories = make([]TaxonomyCategory, len(rows))
	for i, r := range rows {
		out.Categories[i] = TaxonomyCategory{ID: r.CategoryID, Key: r.Key, Name: r.Name, Description: r.Description, Parent: r.ParentKey}
	}
	return out, err
}

// lockTaxonomy returns the taxonomy and makes other changes of it wait for tx.
func lockTaxonomy(tx *gorm.DB, id uint) (models.Taxonomy, error) {
	var found []models.Taxonomy
	if err := forUpdate(tx).Where("id = ?", id).Find(&found).Error; err != nil {
		return models.Taxonomy{}, err
	}
	if len(found) == 0 {
		return models.Taxonomy{}, fmt.Errorf("the taxonomy was %w", ErrTaxonomyNotFound)
	}
	return found[0], nil
}

// forUpdate locks the rows tx reads. SQLite has one writer.
func forUpdate(tx *gorm.DB) *gorm.DB {
	if isSQLite(tx) {
		return tx
	}
	return tx.Clauses(clause.Locking{Strength: "UPDATE"})
}

// Fork makes a new taxonomy whose draft has the categories of a published
// version.
func Fork(db *gorm.DB, fromVersionID uint, slug, name, description string) (out TaxonomyWithVersions, err error) {
	if len(slug) > 128 || !taxonomySlug.MatchString(slug) {
		return out, invalidTaxonomy("slug must be at most 128 lower-case letters, digits, and single dashes or underscores between them")
	}
	if name, description, err = checkTexts(name, description); err != nil {
		return out, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		from, err := readVersion(tx, tx.Where("id = ? AND published_at IS NOT NULL", fromVersionID))
		if err != nil {
			return err
		}
		t := models.Taxonomy{Slug: slug, Name: name, Description: description, ForkedFromVersionID: &from.ID}
		created := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "slug"}}, DoNothing: true}).Create(&t)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected == 0 {
			return fmt.Errorf("%w: there is a taxonomy with the slug %q already", ErrTaxonomyConflict, slug)
		}
		if err := addDraft(tx, t.ID, 1, from.ID); err != nil {
			return err
		}
		out.Taxonomy = t
		return tx.Where("taxonomy_id = ?", t.ID).Find(&out.Versions).Error
	})
	return out, err
}

// checkTexts returns the trimmed name and description of a taxonomy, or what is
// wrong with them.
func checkTexts(name, description string) (string, string, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	switch {
	case name == "" || utf8.RuneCountInString(name) > maxTaxonomyName:
		return "", "", invalidTaxonomy("name must have 1 to %d characters", maxTaxonomyName)
	case utf8.RuneCountInString(description) > maxTaxonomyDescription:
		return "", "", invalidTaxonomy("description must have at most %d characters", maxTaxonomyDescription)
	}
	return name, description, nil
}

// Rename sets the name and description of a taxonomy. It returns the taxonomy
// before and after.
func Rename(db *gorm.DB, taxonomyID uint, name, description string) (before models.Taxonomy, after TaxonomyWithVersions, err error) {
	if name, description, err = checkTexts(name, description); err != nil {
		return before, after, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if before, err = lockTaxonomy(tx, taxonomyID); err != nil {
			return err
		}
		if before.Builtin {
			return errBuiltin
		}
		after.Taxonomy = before
		if err := tx.Model(&after.Taxonomy).Updates(map[string]any{"name": name, "description": description}).Error; err != nil {
			return err
		}
		return tx.Where("taxonomy_id = ?", taxonomyID).Order("version DESC").Find(&after.Versions).Error
	})
	return before, after, err
}

// addDraft adds a draft with the categories of version from.
func addDraft(tx *gorm.DB, taxonomyID uint, number int, from uint) error {
	draft := models.TaxonomyVersion{TaxonomyID: taxonomyID, Version: number}
	if err := tx.Create(&draft).Error; err != nil {
		return err
	}
	var rows []models.TaxonomyCategory
	if err := tx.Where("taxonomy_version_id = ?", from).Find(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		rows[i].TaxonomyVersionID = draft.ID
	}
	return tx.Create(&rows).Error
}

// StartDraft adds a draft to a taxonomy, with the categories of its current
// version.
func StartDraft(db *gorm.DB, taxonomyID uint) (out TaxonomyVersion, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		t, err := lockTaxonomy(tx, taxonomyID)
		if err != nil {
			return err
		}
		if t.Builtin {
			return errBuiltin
		}
		var latest models.TaxonomyVersion
		if err := tx.Where("taxonomy_id = ?", t.ID).Order("version DESC").First(&latest).Error; err != nil {
			return err
		}
		if latest.PublishedAt == nil {
			return fmt.Errorf("%w: the taxonomy has a draft already", ErrTaxonomyConflict)
		}
		if err := addDraft(tx, t.ID, latest.Version+1, latest.ID); err != nil {
			return err
		}
		out, err = Draft(tx, t.ID)
		return err
	})
	return out, err
}

// lockDraft returns the taxonomy's draft for a change by someone who read it
// when it was last changed at read, and refuses when it was changed since.
func lockDraft(tx *gorm.DB, taxonomyID uint, read time.Time) (models.Taxonomy, TaxonomyVersion, error) {
	t, err := lockTaxonomy(tx, taxonomyID)
	if err != nil {
		return t, TaxonomyVersion{}, err
	}
	draft, err := Draft(tx, taxonomyID)
	if err == nil && !draft.UpdatedAt.Equal(read) {
		err = fmt.Errorf("%w: the draft was changed since it was read; read it again", ErrTaxonomyConflict)
	}
	return t, draft, err
}

// SaveDraft replaces the categories of the taxonomy's draft, in the order
// given. A category is known by its key; the ID is ignored. A key that no
// taxonomy has yet gets a number of its own, which it keeps for good. read is
// the draft's UpdatedAt when the caller read it.
func SaveDraft(db *gorm.DB, taxonomyID uint, read time.Time, categories []TaxonomyCategory) (out TaxonomyVersion, err error) {
	categories, err = checkCategories(categories)
	if err != nil {
		return out, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		_, draft, err := lockDraft(tx, taxonomyID, read)
		if err != nil {
			return err
		}
		ids, err := categoryIDs(tx, categories)
		if err != nil {
			return err
		}
		rows := make([]models.TaxonomyCategory, len(categories))
		for i, c := range categories {
			rows[i] = models.TaxonomyCategory{TaxonomyVersionID: draft.ID, CategoryID: ids[c.Key], Name: c.Name, Description: c.Description, Position: i}
			if c.Parent != "" {
				parent := ids[c.Parent]
				rows[i].ParentID = &parent
			}
		}
		if err := tx.Where("taxonomy_version_id = ?", draft.ID).Delete(&models.TaxonomyCategory{}).Error; err != nil {
			return err
		}
		if err := tx.Create(&rows).Error; err != nil {
			return err
		}
		if err := tx.Model(&draft.TaxonomyVersion).Update("updated_at", after(draft.UpdatedAt)).Error; err != nil {
			return err
		}
		out, err = Draft(tx, taxonomyID)
		return err
	})
	return out, err
}

// after is now, and always later than t in the microseconds Postgres keeps.
func after(t time.Time) time.Time {
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !now.After(t) {
		now = t.Add(time.Microsecond)
	}
	return now
}

// categoryIDs returns the numbers of the categories by key, and reserves one
// for each new key.
func categoryIDs(tx *gorm.DB, categories []TaxonomyCategory) (map[string]contextledger.CategoryID, error) {
	// Drafts of several taxonomies can be saved at once: one at a time adds.
	var first models.LedgerCategory
	if err := forUpdate(tx).Where("id = ?", contextledger.StarterCategories[0].ID).First(&first).Error; err != nil {
		return nil, err
	}
	var known []models.LedgerCategory
	if err := tx.Find(&known).Error; err != nil {
		return nil, err
	}
	ids, next := map[string]contextledger.CategoryID{}, int(contextledger.FirstCustomCategory)
	for _, k := range known {
		ids[k.Key] = k.ID
		next = max(next, int(k.ID)+1)
	}
	var added []models.LedgerCategory
	for _, c := range categories {
		if ids[c.Key] != 0 {
			continue
		}
		if next > maxCategoryID {
			return nil, fmt.Errorf("%w: there are no category numbers left", ErrTaxonomyConflict)
		}
		ids[c.Key] = contextledger.CategoryID(next)
		added = append(added, models.LedgerCategory{ID: ids[c.Key], Key: c.Key})
		next++
	}
	if len(added) == 0 {
		return ids, nil
	}
	return ids, tx.Create(&added).Error
}

// outcome reports whether key is one of the categories of content nothing
// placed. The edge sets them; they are not a choice of the classifier.
func outcome(key string) bool {
	return slices.ContainsFunc(contextledger.Unplaced, func(c contextledger.Category) bool { return c.Key == key })
}

// checkCategories returns the categories with trimmed texts, or what is wrong
// with them.
func checkCategories(in []TaxonomyCategory) ([]TaxonomyCategory, error) {
	if len(in) == 0 || len(in) > maxCategories {
		return nil, invalidTaxonomy("a taxonomy has 1 to %d categories, not %d", maxCategories, len(in))
	}
	out, parents := make([]TaxonomyCategory, len(in)), map[string]string{}
	for i, c := range in {
		c.Name, c.Description = strings.TrimSpace(c.Name), strings.TrimSpace(c.Description)
		_, twice := parents[c.Key]
		switch {
		case len(c.Key) > maxCategoryKey || !categoryKey.MatchString(c.Key):
			return nil, invalidTaxonomy("category %d: key must be at most %d lower-case letters, digits, underscores, and single dots between them", i+1, maxCategoryKey)
		case twice:
			return nil, invalidTaxonomy("category %q is there twice", c.Key)
		case c.Name == "" || utf8.RuneCountInString(c.Name) > maxTaxonomyName:
			return nil, invalidTaxonomy("category %q: name must have 1 to %d characters", c.Key, maxTaxonomyName)
		case utf8.RuneCountInString(c.Description) > maxCategoryDescription:
			return nil, invalidTaxonomy("category %q: description must have at most %d characters", c.Key, maxCategoryDescription)
		}
		out[i], parents[c.Key] = c, c.Parent
	}
	for _, c := range out {
		if c.Parent == "" {
			continue
		}
		if _, ok := parents[c.Parent]; !ok {
			return nil, invalidTaxonomy("category %q: its parent %q is not in the taxonomy", c.Key, c.Parent)
		}
		if outcome(c.Key) != outcome(c.Parent) {
			return nil, invalidTaxonomy("category %q cannot be a part of %q: the unclassified categories are for content that nothing placed", c.Key, c.Parent)
		}
		for p, steps := c.Parent, 0; p != ""; p, steps = parents[p], steps+1 {
			if p == c.Key || steps > len(out) {
				return nil, invalidTaxonomy("category %q is a part of itself", c.Key)
			}
		}
	}
	return out, nil
}

// Publish makes the taxonomy's draft its current version; it can't be changed
// afterwards. read is as in SaveDraft: nobody publishes a change they have not
// seen. The version edges classify by stays what LedgerSettings say.
func Publish(db *gorm.DB, taxonomyID uint, read time.Time, by uint) (out TaxonomyVersion, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		t, draft, err := lockDraft(tx, taxonomyID, read)
		if err != nil {
			return err
		}
		if err := checkPublish(draft.Categories); err != nil {
			return err
		}
		set := map[string]any{"published_at": time.Now().UTC()}
		if by != 0 {
			set["published_by"] = by
		}
		if err := tx.Model(&draft.TaxonomyVersion).Updates(set).Error; err != nil {
			return err
		}
		if err := tx.Model(&t).Update("current_version_id", draft.ID).Error; err != nil {
			return err
		}
		out, err = Version(tx, t.ID, draft.Version)
		return err
	})
	return out, err
}

// checkPublish refuses a version that edges or the classifier can't work with.
func checkPublish(categories []TaxonomyCategory) error {
	// The edge's rules (contextledger.Rule) place content in the starter
	// categories, whatever the version.
	has := map[string]bool{}
	for _, c := range categories {
		has[c.Key] = true
	}
	var missing []string
	for _, c := range contextledger.StarterCategories {
		if !has[c.Key] {
			missing = append(missing, c.Key)
		}
	}
	if len(missing) > 0 {
		return invalidTaxonomy("the edges' rules need these categories; they can be renamed, but not left out: %s", strings.Join(missing, ", "))
	}
	question := &decisions.Request{Model: "m", Input: []byte(`"x"`), Questions: []decisions.Question{question(categories)}}
	for _, format := range []decisions.Format{decisions.FormatOpenAI, decisions.FormatSystemOne} {
		if err := decisions.Validate(question, format); err != nil {
			return invalidTaxonomy("%v", err)
		}
	}
	return nil
}

// DiscardDraft removes the taxonomy's draft, and with it a taxonomy that was
// never published. read is as in SaveDraft.
func DiscardDraft(db *gorm.DB, taxonomyID uint, read time.Time) error {
	return db.Transaction(func(tx *gorm.DB) error {
		t, draft, err := lockDraft(tx, taxonomyID, read)
		if err != nil {
			return err
		}
		if err := tx.Where("taxonomy_version_id = ?", draft.ID).Delete(&models.TaxonomyCategory{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&draft.TaxonomyVersion).Error; err != nil {
			return err
		}
		if t.CurrentVersionID != nil {
			return nil
		}
		return tx.Delete(&t).Error
	})
}

// Choice is a category a classifier can choose.
type Choice struct {
	models.TaxonomyCategory
	Key string
}

// Choices are the categories of a taxonomy version that a classifier can
// choose, in their order: all but those of content nothing placed.
func Choices(db *gorm.DB, version uint) ([]Choice, error) {
	var all []Choice
	if err := db.Table("taxonomy_categories AS c").Select("c.*, k.key AS key").
		Joins("JOIN ledger_categories AS k ON k.id = c.category_id").
		Where("c.taxonomy_version_id = ?", version).Order("c.position").Scan(&all).Error; err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(c Choice) bool { return outcome(c.Key) }), nil
}

// question is what a decision model is asked about a block of content with these
// categories. Those of content nothing placed are no choices.
func question(categories []TaxonomyCategory) decisions.Question {
	ids := map[string]contextledger.CategoryID{}
	for i, c := range categories {
		ids[c.Key] = contextledger.CategoryID(i + 1) // new ones have no number yet
	}
	var choices []contextledger.Category
	for _, c := range categories {
		if !outcome(c.Key) {
			choices = append(choices, contextledger.Category{ID: ids[c.Key], Key: c.Key, Name: c.Name, Description: c.Description, Parent: ids[c.Parent]})
		}
	}
	return classify.Question(choices)
}
