package ledger

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// hashOf is a fingerprint that sorts by n.
func hashOf(n int) []byte {
	return binary.BigEndian.AppendUint64(make([]byte, 8), uint64(n))
}

// static is a block of a call's static part, as the rules place it.
func static(fp int, change ...func(*models.LedgerBlock)) *models.LedgerBlock {
	b := &models.LedgerBlock{Part: contextledger.PartStatic, Kind: contextledger.KindToolDef, Role: contextledger.RoleNone,
		Name: fmt.Sprint("tool", fp), Fingerprint: hashOf(fp), Bytes: 10 * fp, CategoryID: contextledger.CategoryToolDefs, Source: contextledger.SourceRule}
	for _, c := range change {
		c(b)
	}
	return b
}

// testClassifier is the decision model whose answers by makes.
const testClassifier = 7

func by(source contextledger.Source, category contextledger.CategoryID, confidence float32) func(*models.LedgerBlock) {
	return func(b *models.LedgerBlock) {
		b.Source, b.CategoryID = source, category
		if source == contextledger.SourceModel {
			id := uint(testClassifier)
			b.Confidence, b.ClassifierLLMID = &confidence, &id
		}
	}
}

// session is a session's first call, with these static blocks, for the default
// dictionary.
func session(name string, at time.Time, blocks ...*models.LedgerBlock) *models.LedgerCallRows {
	c := callAt(at, 0)
	c.Call.SessionID, c.Call.StaticBlocks, c.Call.EdgeNamespace = name, len(blocks), new(models.DefaultNamespace)
	for i, b := range blocks {
		b.CallID, b.CalledAt, b.Ordinal = c.Call.CallID, at, i
		c.Blocks = append(c.Blocks, b)
	}
	return c
}

// dictionaryAt is a dictionary of an enabled ledger with key 1 and somewhere to
// store its rows, at noon.
func dictionaryAt(t *testing.T, db *gorm.DB) *dictionary {
	t.Helper()
	noon := today().Add(12 * time.Hour)
	require.NoError(t, db.Create(&models.LedgerKey{ID: 1, SecretEncrypted: "x", CreatedAt: noon}).Error)
	_, _, err := Save(db, true, 3, Optional{})
	require.NoError(t, err)
	if !isSQLite(db) {
		for _, table := range rawTables {
			require.NoError(t, db.Exec(fmt.Sprintf("CREATE TABLE %s_test PARTITION OF %s DEFAULT", table, table)).Error)
		}
	}
	return &dictionary{db: db, leader: leading(), now: func() time.Time { return noon }}
}

func entries(t *testing.T, db *gorm.DB) (out []models.LedgerFingerprint) {
	t.Helper()
	require.NoError(t, db.Order("fingerprint").Find(&out).Error)
	return out
}

func fingerprints(t *testing.T, db *gorm.DB) (out []int) {
	t.Helper()
	for _, e := range entries(t, db) {
		out = append(out, int(binary.BigEndian.Uint64(e.Fingerprint[8:])))
	}
	return out
}

func TestDictionary_SharedBlocks_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		d := dictionaryAt(t, db)
		at := func(hours int) time.Time { return d.now().Add(-time.Duration(hours) * time.Hour) }
		meta := func(b *models.LedgerBlock) { b.Kind = contextledger.KindClientMeta }
		input := func(b *models.LedgerBlock) { b.Part, b.ChainHash = contextledger.PartInput, hashOf(1) }
		for i := range sharedSessions {
			name := fmt.Sprint("s", i)
			// 1 is shared. 2 is in one session less, and in one of them twice. 3 is
			// metadata, 4 a message, 5 was shared the day before.
			blocks := []*models.LedgerBlock{static(1), static(3, meta), static(4, input)}
			if i > 0 {
				blocks = append(blocks, static(2))
			}
			store(t, db, session(name, at(i+1), blocks...), session(name, at(25+i), static(5)))
		}
		store(t, db, session("s1", at(1), static(2)))
		// Another user's session of the same name is another session, another key's
		// call is not comparable.
		other := session("s1", at(3), static(6))
		other.Call.UserID = 9
		store(t, db, other)
		for i := range sharedSessions - 1 {
			store(t, db, session(fmt.Sprint("s", i), at(3), static(6)))
		}
		for i := range sharedSessions {
			c := session(fmt.Sprint("k", i), at(3), static(7))
			c.Call.KeyID = 2
			store(t, db, c)
		}

		require.NoError(t, d.update(t.Context()))
		require.Equal(t, []int{1, 6}, fingerprints(t, db))
		first := entries(t, db)
		e := first[0]
		assert.Equal(t, []any{contextledger.KindToolDef, "tool1", 10, int64(sharedSessions), int32(1), int16(contextledger.FPVersion)},
			[]any{e.Kind, e.Name, e.Bytes, e.Sessions, e.KeyID, e.FPVersion})
		assert.True(t, e.FirstSeenAt.Equal(at(sharedSessions)), e.FirstSeenAt)
		assert.True(t, e.LastSeenAt.Equal(at(1)), e.LastSeenAt)

		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, first, entries(t, db), "a repeated pass changes nothing")

		// A day later one session has 1 again: too few to get in, enough to stay seen.
		later := at(-24)
		d.now = func() time.Time { return later }
		store(t, db, session("new", later.Add(-time.Hour), static(1)))
		require.NoError(t, d.update(t.Context()))
		e = entries(t, db)[0]
		assert.Equal(t, int64(sharedSessions), e.Sessions, "the most in 24 hours")
		assert.True(t, e.LastSeenAt.Equal(later.Add(-time.Hour)), e.LastSeenAt)
		assert.True(t, e.FirstSeenAt.Equal(first[0].FirstSeenAt), e.FirstSeenAt)
	})
}

// categories adds categories to taxonomy version 1, below one of the starter's.
func categories(t *testing.T, db *gorm.DB, below map[contextledger.CategoryID]contextledger.CategoryID) {
	t.Helper()
	for id, parent := range below {
		require.NoError(t, db.Create(&models.LedgerCategory{ID: id, Key: fmt.Sprint("own.", id)}).Error)
		require.NoError(t, db.Create(&models.TaxonomyCategory{TaxonomyVersionID: 1, CategoryID: id, ParentID: &parent, Name: "Own", Position: int(id)}).Error)
	}
}

// known are the pairs edges of a namespace get, "block: category".
func known(t *testing.T, db *gorm.DB, namespace string, classifier uint) (out []string) {
	t.Helper()
	pairs, err := KnownCategories(db, KnownFor{Namespace: namespace, KeyID: 1, TaxonomyVersionID: 1, ClassifierLLMID: classifier})
	require.NoError(t, err)
	for _, p := range pairs {
		out = append(out, fmt.Sprintf("%d: %d", binary.BigEndian.Uint64(p.Fingerprint[8:]), p.CategoryID))
	}
	return out
}

// inSessions stores as many sessions as a shared block needs, in a namespace.
func inSessions(t *testing.T, db *gorm.DB, namespace *string, at time.Time, block func(i int) *models.LedgerBlock) {
	t.Helper()
	for i := range sharedSessions {
		c := session(fmt.Sprint("s", i), at.Add(time.Duration(i)*time.Second), block(i))
		c.Call.EdgeNamespace = namespace
		store(t, db, c)
	}
}

// Pairs are the answers of the classifier in use, as far as it can have given
// them.
func TestDictionary_Categories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		// 1002 is below 1000, 1004 can't have been the answer about a definition.
		categories(t, db, map[contextledger.CategoryID]contextledger.CategoryID{1000: contextledger.CategoryToolDefs,
			1001: contextledger.CategoryToolDefs, 1002: 1000, 1003: contextledger.CategoryMCPToolDefs, 1004: contextledger.CategorySystemPrompt})
		d := dictionaryAt(t, db)
		classifier := func(id any) {
			require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("classifier_llm_id", id).Error)
		}
		at := d.now().Add(-time.Hour)
		const rule, cache, model = contextledger.SourceRule, contextledger.SourceCache, contextledger.SourceModel
		text := func(b *models.LedgerBlock) {
			b.Kind, b.Role, b.Name = contextledger.KindText, contextledger.RoleSystem, ""
		}
		other := func(b *models.LedgerBlock) { b.Kind = contextledger.KindOther }
		mcp := func(b *models.LedgerBlock) { b.Name = "mcp__a__b" }
		llm := func(id uint) func(*models.LedgerBlock) {
			return func(b *models.LedgerBlock) { b.ClassifierLLMID = &id }
		}
		// The most confident answer counts, and a later one changes nothing.
		inSessions(t, db, new(models.DefaultNamespace), at, func(i int) *models.LedgerBlock {
			return static(1, by(model, 1000+contextledger.CategoryID(i%2), 0.5+float32(i%2)/4))
		})
		for fp, change := range map[int][]func(*models.LedgerBlock){
			2:  {by(model, 1002, 1)},
			3:  {by(model, 1003, 1), mcp},
			4:  {by(model, 1004, 1), text},
			10: {},
			11: {by(rule, 1000, 0)},
			12: {by(cache, 1000, 0)},
			13: {by(model, 1000, 1), llm(8)},
			14: {by(model, 1999, 1)},
			15: {by(model, contextledger.CategoryPrivacy, 1), text},
			16: {by(model, 1004, 1)},
			17: {by(model, 1000, 1), mcp},
			18: {by(model, contextledger.CategoryToolDefs, 1)}, // the rule's own; an edge leaves such a row the rule's
			19: {by(model, 1000, 1), other},
			20: {by(model, 1000, 1), func(b *models.LedgerBlock) { b.Source = cache }},
		} {
			inSessions(t, db, new(models.DefaultNamespace), at, func(int) *models.LedgerBlock { return static(fp, change...) })
		}
		require.NoError(t, d.update(t.Context()))
		assert.Len(t, entries(t, db), 15)
		assert.Empty(t, known(t, db, models.DefaultNamespace, 0), "none without a classifier")

		classifier(testClassifier)
		want := []string{"1: 1001", "2: 1002", "3: 1003", "4: 1004"}
		for range 2 {
			require.NoError(t, d.update(t.Context()))
			require.Equal(t, want, known(t, db, models.DefaultNamespace, testClassifier))
		}
		surer := session("later", at.Add(time.Minute), static(1, by(model, 1002, 1)))
		store(t, db, surer)
		require.NoError(t, d.update(t.Context()))
		require.Equal(t, want, known(t, db, models.DefaultNamespace, testClassifier))

		// Another classifier's answers replace them, and are not used before.
		classifier(8)
		assert.Empty(t, known(t, db, models.DefaultNamespace, 8))
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []string{"13: 1000"}, known(t, db, models.DefaultNamespace, 8))
		store(t, db, session("new", at.Add(time.Minute), static(1, by(model, 1000, 0.1), llm(8))))
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []string{"1: 1000", "13: 1000"}, known(t, db, models.DefaultNamespace, 8))
		assert.Equal(t, want[1:], known(t, db, models.DefaultNamespace, testClassifier))

		// Another key's or version's pairs are none of these.
		for _, of := range []KnownFor{{models.DefaultNamespace, 2, 1, 8}, {models.DefaultNamespace, 1, 2, 8}} {
			pairs, err := KnownCategories(db, of)
			require.NoError(t, err)
			assert.Empty(t, pairs)
		}

		// A new version starts over: it has the answers given under it, next to
		// those of the version before.
		published, below := d.now(), contextledger.CategoryToolDefs
		require.NoError(t, db.Create(&models.TaxonomyVersion{ID: 2, TaxonomyID: 1, Version: 2, PublishedAt: &published}).Error)
		require.NoError(t, db.Create(&models.TaxonomyCategory{TaxonomyVersionID: 2, CategoryID: 1001, ParentID: &below, Name: "Own", Position: 1}).Error)
		v2 := session("v2", at.Add(time.Minute), static(1, by(model, 1001, 0.1), llm(8)))
		v2.Call.TaxonomyVersionID = 2
		store(t, db, v2)
		require.NoError(t, d.update(t.Context()))
		pairs, err := KnownCategories(db, KnownFor{models.DefaultNamespace, 1, 2, 8})
		require.NoError(t, err)
		assert.Equal(t, []Known{{hashOf(1), 1001}}, pairs)
		assert.Equal(t, []string{"1: 1000", "13: 1000"}, known(t, db, models.DefaultNamespace, 8))
	})
}

// Each namespace has its own dictionary: what edges of one report is not in, and
// has no effect on, what those of another get. That goes for the default one too,
// in both directions.
func TestDictionary_Namespaces_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.EnsureStarterTaxonomy(db))
		categories(t, db, map[contextledger.CategoryID]contextledger.CategoryID{1000: contextledger.CategoryToolDefs,
			1001: contextledger.CategoryToolDefs, 1002: contextledger.CategoryToolDefs})
		d := dictionaryAt(t, db)
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("classifier_llm_id", testClassifier).Error)
		at := d.now().Add(-time.Hour)
		a, b, standard := "a", "b", models.DefaultNamespace
		says := func(namespace *string, fp int, category contextledger.CategoryID, confidence float32) {
			t.Helper()
			inSessions(t, db, namespace, at, func(int) *models.LedgerBlock {
				return static(fp, by(contextledger.SourceModel, category, confidence))
			})
		}
		says(&a, 1, 1000, 0.5)
		says(&b, 1, 1001, 1)
		says(&a, 2, 1000, 1)
		says(&standard, 3, 1002, 1)
		says(&standard, 2, 1002, 1)
		says(nil, 4, 1000, 1) // not known where from
		// Shared by two namespaces together only.
		for i := range sharedSessions {
			c := session(fmt.Sprint("t", i), at, static(5, by(contextledger.SourceModel, 1000, 1)))
			if c.Call.EdgeNamespace = &a; i > 1 {
				c.Call.EdgeNamespace = &b
			}
			store(t, db, c)
		}
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []string{"1: 1000", "2: 1000"}, known(t, db, "a", testClassifier))
		assert.Equal(t, []string{"1: 1001"}, known(t, db, "b", testClassifier))
		assert.Equal(t, []string{"2: 1002", "3: 1002"}, known(t, db, models.DefaultNamespace, testClassifier))
		assert.Empty(t, known(t, db, "c", testClassifier))

		// Being known in one namespace doesn't make a block shared in another.
		few := session("few", at, static(3))
		few.Call.EdgeNamespace = &b
		store(t, db, few)
		require.NoError(t, d.update(t.Context()))
		got := map[string][]int{}
		for _, e := range entries(t, db) {
			got[e.Namespace] = append(got[e.Namespace], int(binary.BigEndian.Uint64(e.Fingerprint[8:])))
		}
		assert.Equal(t, map[string][]int{models.DefaultNamespace: {2, 3}, "a": {1, 2}, "b": {1}}, got)
	})
}

func TestDictionary_Bounds_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		d := dictionaryAt(t, db)
		add := func(fp int, key int32, seen time.Time) models.LedgerFingerprint {
			return models.LedgerFingerprint{Namespace: models.DefaultNamespace, FPVersion: contextledger.FPVersion, KeyID: key, Fingerprint: hashOf(fp),
				Kind: contextledger.KindText, Sessions: 5, FirstSeenAt: seen, LastSeenAt: seen}
		}
		// Full, the lowest seen longest ago, with an entry too old.
		full := []models.LedgerFingerprint{add(0, 1, d.now().Add(-dictionaryAge-time.Second))}
		for i := 1; i <= maxDictionary; i++ {
			full = append(full, add(i, 1, d.now().Add(-48*time.Hour+time.Duration(i)*time.Second)))
		}
		require.NoError(t, db.CreateInBatches(&full, 500).Error)
		var pairs []models.LedgerFingerprintCategory
		for _, e := range full {
			pairs = append(pairs, models.LedgerFingerprintCategory{FingerprintID: e.ID, TaxonomyVersionID: 1, CategoryID: 1000, Source: contextledger.SourceModel})
		}
		require.NoError(t, db.CreateInBatches(&pairs, 500).Error)
		check := func(first int) {
			t.Helper()
			got := fingerprints(t, db)
			require.Len(t, got, maxDictionary)
			assert.Equal(t, first, got[0])
			var stored int64
			require.NoError(t, db.Model(&models.LedgerFingerprintCategory{}).Count(&stored).Error)
			assert.EqualValues(t, maxDictionary+1-first, stored, "those of the first have one each, and none is without its entry")
		}
		require.NoError(t, d.update(t.Context()))
		check(1)
		for i := range sharedSessions {
			store(t, db, session(fmt.Sprint("s", i), d.now().Add(-time.Hour), static(maxDictionary+1), static(maxDictionary+2)))
		}
		require.NoError(t, d.update(t.Context()))
		check(3)

		// Another namespace has its own room, also in one pass.
		ns, busy := "a", "b"
		inSessions(t, db, &ns, d.now().Add(-2*time.Hour), func(int) *models.LedgerBlock { return static(1) })
		for i := range sharedSessions {
			var many []*models.LedgerBlock
			for fp := range maxDictionary {
				many = append(many, static(fp))
			}
			c := session(fmt.Sprint("s", i), d.now().Add(-time.Hour), many...)
			c.Call.EdgeNamespace = &busy
			store(t, db, c)
		}
		require.NoError(t, d.update(t.Context()))
		var there int64
		require.NoError(t, db.Model(&models.LedgerFingerprint{}).Where("namespace = ?", ns).Count(&there).Error)
		assert.EqualValues(t, 1, there)
		require.NoError(t, db.Where("namespace <> ?", models.DefaultNamespace).Delete(&models.LedgerFingerprint{}).Error)
		require.NoError(t, db.Where("1 = 1").Delete(&models.LedgerCall{}).Error)
		require.NoError(t, d.update(t.Context()))
		check(3)

		// Off: nothing gets in, and what is old still goes.
		_, _, err := Save(db, false, 3, Optional{})
		require.NoError(t, err)
		for i := range sharedSessions {
			store(t, db, session(fmt.Sprint("s", i), d.now().Add(-time.Hour), static(maxDictionary+3)))
		}
		require.NoError(t, d.update(t.Context()))
		check(3)
		now := d.now()
		d.now = func() time.Time { return now.Add(dictionaryAge - 2*time.Hour) }
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []int{maxDictionary + 1, maxDictionary + 2}, fingerprints(t, db))

		// Another key.
		require.NoError(t, db.Create(&models.LedgerKey{ID: 2, SecretEncrypted: "x", CreatedAt: d.now()}).Error)
		require.NoError(t, db.Create(&[]models.LedgerFingerprint{add(1, 2, d.now())}).Error)
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []int{1}, fingerprints(t, db))
	})
}

func TestDictionary_OnlyTheLeader_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		d := dictionaryAt(t, db)
		for i := range sharedSessions {
			store(t, db, session(fmt.Sprint("s", i), time.Now().UTC().Add(-time.Minute), static(1)))
		}
		follower := *d
		follower.leader = &leader{}
		require.NoError(t, follower.update(t.Context()))
		assert.Empty(t, entries(t, db))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.Error(t, d.update(ctx))

		stop := StartDictionary(db, leading())
		defer stop()
		if !config.IsEnterprise() {
			stop()
			assert.Empty(t, entries(t, db))
			return
		}
		require.Eventually(t, func() bool { return len(entries(t, db)) == 1 }, 30*time.Second, 10*time.Millisecond)
	})
}
