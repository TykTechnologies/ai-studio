package ledger

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// starter is the built-in taxonomy, which every Enterprise install has.
func starter(t *testing.T, db *gorm.DB) (TaxonomyWithVersions, TaxonomyVersion) {
	t.Helper()
	require.NoError(t, models.EnsureStarterTaxonomy(db))
	all, err := Taxonomies(db)
	require.NoError(t, err)
	require.NotEmpty(t, all)
	v, err := Version(db, all[0].ID, 1)
	require.NoError(t, err)
	return all[0], v
}

func fork(t *testing.T, db *gorm.DB, slug string) (TaxonomyWithVersions, TaxonomyVersion) {
	t.Helper()
	_, from := starter(t, db)
	f, err := Fork(db, from.ID, slug, "Ours", "")
	require.NoError(t, err)
	draft, err := Draft(db, f.ID)
	require.NoError(t, err)
	return f, draft
}

func byKey(categories []TaxonomyCategory) map[string]TaxonomyCategory {
	out := map[string]TaxonomyCategory{}
	for _, c := range categories {
		out[c.Key] = c
	}
	return out
}

func TestStarterTaxonomy_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, v := starter(t, db)
		assert.True(t, s.Builtin)
		assert.Equal(t, contextledger.StarterTaxonomy, s.Slug)
		require.NotNil(t, s.CurrentVersionID)
		assert.Equal(t, v.ID, *s.CurrentVersionID)
		assert.NotNil(t, v.PublishedAt)
		require.Len(t, v.Categories, len(contextledger.StarterCategories))
		keys := map[contextledger.CategoryID]string{}
		for i, want := range contextledger.StarterCategories {
			keys[want.ID] = want.Key
			assert.Equal(t, TaxonomyCategory{ID: want.ID, Key: want.Key, Name: want.Name, Description: want.Description, Parent: keys[want.Parent]}, v.Categories[i])
		}
		require.NoError(t, checkPublish(v.Categories))

		_, err := StartDraft(db, s.ID)
		require.ErrorIs(t, err, ErrTaxonomyConflict, "built in")
	})
}

func TestTaxonomyVersions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		_, from := starter(t, db)
		f, draft := fork(t, db, "ours")
		assert.Equal(t, from.ID, *f.ForkedFromVersionID)
		assert.Nil(t, f.CurrentVersionID)
		require.Len(t, f.Versions, 1)
		assert.Equal(t, from.Categories, draft.Categories)
		_, err := Fork(db, from.ID, "ours", "Again", "")
		require.ErrorIs(t, err, ErrTaxonomyConflict, "the slug is taken")
		_, err = Fork(db, draft.ID, "of-a-draft", "Draft", "")
		require.ErrorIs(t, err, ErrTaxonomyNotFound, "only published versions are forked")
		_, err = StartDraft(db, f.ID)
		require.ErrorIs(t, err, ErrTaxonomyConflict, "one draft at a time")

		// Rename one, move one to the front, add two.
		first := append([]TaxonomyCategory{draft.Categories[3]}, append(append([]TaxonomyCategory{}, draft.Categories[:3]...), draft.Categories[4:]...)...)
		first[1].Name = " Prompt "
		first = append(first, TaxonomyCategory{Key: "legal", Name: "Legal"}, TaxonomyCategory{Key: "legal.contracts", Name: "Contracts", Parent: "legal"})
		saved, err := SaveDraft(db, f.ID, draft.UpdatedAt, first)
		require.NoError(t, err)
		got := byKey(saved.Categories)
		assert.Equal(t, first[0].Key, saved.Categories[0].Key, "the order given")
		assert.Equal(t, "Prompt", got[first[1].Key].Name)
		assert.Equal(t, contextledger.FirstCustomCategory, got["legal"].ID)
		assert.Equal(t, contextledger.FirstCustomCategory+1, got["legal.contracts"].ID)
		assert.Equal(t, "legal", got["legal.contracts"].Parent)

		// Whoever read the draft before that change neither overwrites nor
		// publishes nor discards it.
		_, err = SaveDraft(db, f.ID, draft.UpdatedAt, draft.Categories)
		require.ErrorIs(t, err, ErrTaxonomyConflict)
		_, err = Publish(db, f.ID, draft.UpdatedAt, 1)
		require.ErrorIs(t, err, ErrTaxonomyConflict)
		require.ErrorIs(t, DiscardDraft(db, f.ID, draft.UpdatedAt), ErrTaxonomyConflict)

		v1, err := Publish(db, f.ID, saved.UpdatedAt, 5)
		require.NoError(t, err)
		assert.Equal(t, saved.Categories, v1.Categories)
		require.NotNil(t, v1.PublishedAt)
		assert.Equal(t, uint(5), *v1.PublishedBy)
		for _, read := range []time.Time{saved.UpdatedAt, v1.UpdatedAt} {
			_, err = SaveDraft(db, f.ID, read, first)
			require.ErrorIs(t, err, ErrTaxonomyNotFound, "a published version is not a draft")
			require.ErrorIs(t, DiscardDraft(db, f.ID, read), ErrTaxonomyNotFound)
		}

		// The next version drops a category, which keeps its number: another
		// one does not get it, and it is the same category when it comes back.
		d2, err := StartDraft(db, f.ID)
		require.NoError(t, err)
		assert.Equal(t, 2, d2.Version)
		assert.Equal(t, v1.Categories, d2.Categories)
		without := append(append([]TaxonomyCategory{}, d2.Categories[:len(d2.Categories)-2]...), TaxonomyCategory{Key: "design", Name: "Design"})
		d2, err = SaveDraft(db, f.ID, d2.UpdatedAt, without)
		require.NoError(t, err)
		assert.Equal(t, contextledger.FirstCustomCategory+2, byKey(d2.Categories)["design"].ID)
		v2, err := Publish(db, f.ID, d2.UpdatedAt, 0)
		require.NoError(t, err)
		assert.Nil(t, v2.PublishedBy)
		other, d := fork(t, db, "theirs")
		d, err = SaveDraft(db, other.ID, d.UpdatedAt, append(d.Categories, TaxonomyCategory{Key: "legal", Name: "Law"}))
		require.NoError(t, err)
		assert.Equal(t, contextledger.FirstCustomCategory, byKey(d.Categories)["legal"].ID)

		again, err := Version(db, f.ID, 1)
		require.NoError(t, err)
		assert.Equal(t, v1, again, "a published version stays as it is")
		all, err := Taxonomies(db)
		require.NoError(t, err)
		require.Len(t, all, 3)
		for _, x := range all {
			if x.ID == f.ID {
				assert.Equal(t, v2.ID, *x.CurrentVersionID)
				require.Len(t, x.Versions, 2)
				assert.Equal(t, 2, x.Versions[0].Version, "newest first")
			}
		}

		// Discarding: a taxonomy that was never published goes with its draft.
		require.NoError(t, DiscardDraft(db, other.ID, d.UpdatedAt))
		_, err = StartDraft(db, other.ID)
		require.ErrorIs(t, err, ErrTaxonomyNotFound)
		d3, err := StartDraft(db, f.ID)
		require.NoError(t, err)
		require.NoError(t, DiscardDraft(db, f.ID, d3.UpdatedAt))
		_, err = Draft(db, f.ID)
		require.ErrorIs(t, err, ErrTaxonomyNotFound)
		var left int64
		require.NoError(t, db.Model(&models.TaxonomyCategory{}).Where("taxonomy_version_id IN ?", []uint{d.ID, d3.ID}).Count(&left).Error)
		assert.Zero(t, left)
		_, err = Version(db, f.ID, 2)
		require.NoError(t, err)
	})
}

func TestTaxonomyChecks(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	f, draft := fork(t, db, "ours")
	with := func(c ...TaxonomyCategory) []TaxonomyCategory {
		return append(append([]TaxonomyCategory{}, draft.Categories...), c...)
	}
	many := make([]TaxonomyCategory, maxCategories+1)
	for i := range many {
		many[i] = TaxonomyCategory{Key: "k" + strings.Repeat("x", i%100) + strings.Repeat("y", i/100), Name: "n"}
	}
	for name, c := range map[string]struct {
		categories []TaxonomyCategory
		says       string
	}{
		"none":             {nil, "1 to 255 categories"},
		"too many":         {many, "not 256"},
		"no key":           {with(TaxonomyCategory{Name: "x"}), "key must"},
		"key with spaces":  {with(TaxonomyCategory{Key: "a b", Name: "x"}), "key must"},
		"long key":         {with(TaxonomyCategory{Key: strings.Repeat("k", 129), Name: "x"}), "key must"},
		"same key":         {with(TaxonomyCategory{Key: "answer", Name: "x"}), "twice"},
		"no name":          {with(TaxonomyCategory{Key: "a", Name: "  "}), "name must"},
		"long description": {with(TaxonomyCategory{Key: "a", Name: "x", Description: strings.Repeat("é", 501)}), "description must"},
		"unknown parent":   {with(TaxonomyCategory{Key: "a", Name: "x", Parent: "nope"}), "not in the taxonomy"},
		"loop":             {with(TaxonomyCategory{Key: "a", Name: "x", Parent: "b"}, TaxonomyCategory{Key: "b", Name: "x", Parent: "a"}), "part of itself"},
		"way into a loop": {with(TaxonomyCategory{Key: "c", Name: "x", Parent: "a"}, TaxonomyCategory{Key: "a", Name: "x", Parent: "b"},
			TaxonomyCategory{Key: "b", Name: "x", Parent: "a"}), "part of itself"},
		"part of unclassified": {with(TaxonomyCategory{Key: "a", Name: "x", Parent: "unclassified"}), "nothing placed"},
	} {
		_, err := SaveDraft(db, f.ID, draft.UpdatedAt, c.categories)
		require.ErrorIs(t, err, ErrInvalidTaxonomy, name)
		assert.ErrorContains(t, err, c.says, name)
	}
	after, err := Draft(db, f.ID)
	require.NoError(t, err)
	assert.Equal(t, draft, after, "a refused save changes nothing")

	// A draft may lack one of the categories the edges' rules use, a
	// published version may not.
	d, err := SaveDraft(db, f.ID, draft.UpdatedAt, draft.Categories[1:])
	require.NoError(t, err)
	_, err = Publish(db, f.ID, d.UpdatedAt, 1)
	require.ErrorIs(t, err, ErrInvalidTaxonomy)
	assert.ErrorContains(t, err, "left out: "+draft.Categories[0].Key)
	_, err = Version(db, f.ID, 1)
	require.NoError(t, err)

	_, from := starter(t, db)
	for _, slug := range []string{"", "Ours", "a b", "-a", strings.Repeat("a", 129)} {
		_, err := Fork(db, from.ID, slug, "x", "")
		require.ErrorIs(t, err, ErrInvalidTaxonomy, slug)
	}
	_, err = Fork(db, from.ID, "x", " ", "")
	require.ErrorIs(t, err, ErrInvalidTaxonomy)
}

// Of several people who change one draft at once, one succeeds; the others are
// told to read it again.
func TestDraftAtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	f, draft := fork(t, db, "ours")
	won := 0
	for _, err := range pgtest.Concurrently(8, func(i int) error {
		if i%2 == 0 {
			_, err := Publish(db, f.ID, draft.UpdatedAt, uint(i))
			return err
		}
		_, err := SaveDraft(db, f.ID, draft.UpdatedAt, draft.Categories)
		return err
	}) {
		if err == nil {
			won++
		} else if assert.Error(t, err) {
			assert.True(t, strings.Contains(err.Error(), "read it again") || strings.Contains(err.Error(), "not found"), "%v", err)
		}
	}
	assert.Equal(t, 1, won)
}

// New categories of several taxonomies saved at once all get their own number.
func TestCategoryNumbersAtOnce_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	const n = 6
	forks, drafts := make([]TaxonomyWithVersions, n), make([]TaxonomyVersion, n)
	for i := range n {
		forks[i], drafts[i] = fork(t, db, string(rune('a'+i)))
	}
	for _, err := range pgtest.Concurrently(n, func(i int) error {
		_, err := SaveDraft(db, forks[i].ID, drafts[i].UpdatedAt, append(drafts[i].Categories, TaxonomyCategory{Key: "own_" + forks[i].Slug, Name: "x"}))
		return err
	}) {
		require.NoError(t, err)
	}
	var custom []models.LedgerCategory
	require.NoError(t, db.Where("id >= ?", contextledger.FirstCustomCategory).Find(&custom).Error)
	assert.Len(t, custom, n)
}

func TestQuestion(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	_, v := starter(t, db)
	q := question(append(v.Categories, TaxonomyCategory{Key: "legal", Name: "Legal"}, TaxonomyCategory{Key: "legal.nda", Name: "NDAs", Description: "Signed ones.", Parent: "legal"}))
	assert.Equal(t, []string{decisions.TypeChoice, classify.QuestionName}, []string{q.Type, q.Name})
	choices := map[string]string{}
	for _, c := range q.Choices {
		choices[c.Value] = c.Description
	}
	assert.Len(t, choices, len(contextledger.StarterCategories)-3+2)
	for _, outcome := range []string{"unclassified", "unclassified.privacy", "unclassified.not_attempted"} {
		assert.NotContains(t, choices, outcome)
	}
	assert.Equal(t, "Legal", choices["legal"])
	assert.Equal(t, "NDAs (part of Legal): Signed ones.", choices["legal.nda"])
}

func TestSettingsTaxonomyVersion_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f, draft := fork(t, db, "ours")
		missing := draft.ID + 1000
		for _, id := range []uint{draft.ID, missing} {
			_, _, err := Save(db, true, 1, Optional{TaxonomyVersionID: &id})
			require.ErrorIs(t, err, ErrInvalidSettings)
			assert.ErrorContains(t, err, "not a published version")
		}
		s, err := Settings(db)
		require.NoError(t, err)
		assert.False(t, s.Enabled, "a refused save changes nothing")

		v, err := Publish(db, f.ID, draft.UpdatedAt, 1)
		require.NoError(t, err)
		s, err = Settings(db)
		require.NoError(t, err)
		assert.Zero(t, s.TaxonomyVersionID, "publishing does not put a version in use")
		_, after, err := Save(db, true, 1, Optional{TaxonomyVersionID: &v.ID})
		require.NoError(t, err)
		assert.Equal(t, v.ID, after.TaxonomyVersionID)
		_, after, err = Save(db, true, 1, Optional{})
		require.NoError(t, err)
		assert.Equal(t, v.ID, after.TaxonomyVersionID, "kept when not named")
		var zero uint
		before, after, err := Save(db, true, 1, Optional{TaxonomyVersionID: &zero})
		require.NoError(t, err)
		assert.Equal(t, []uint{v.ID, 0}, []uint{before.TaxonomyVersionID, after.TaxonomyVersionID})
	})
}
