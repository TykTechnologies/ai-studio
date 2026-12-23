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

func by(source contextledger.Source, category contextledger.CategoryID, confidence float32) func(*models.LedgerBlock) {
	return func(b *models.LedgerBlock) {
		b.Source, b.CategoryID = source, category
		if source == contextledger.SourceModel {
			b.Confidence, b.ClassifierLLMID = &confidence, new(uint)
		}
	}
}

// session is a session's first call, with these static blocks.
func session(name string, at time.Time, blocks ...*models.LedgerBlock) *models.LedgerCallRows {
	c := callAt(at, 0)
	c.Call.SessionID, c.Call.StaticBlocks = name, len(blocks)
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

func TestDictionary_Categories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		d := dictionaryAt(t, db)
		at := d.now().Add(-time.Hour)
		const rule, cache, model = contextledger.SourceRule, contextledger.SourceCache, contextledger.SourceModel
		spread := func(block func(i int) *models.LedgerBlock) {
			for i := range sharedSessions {
				store(t, db, session(fmt.Sprint("s", i), at.Add(time.Duration(i)*time.Second), block(i)))
			}
		}
		spread(func(int) *models.LedgerBlock { return static(1) })
		spread(func(i int) *models.LedgerBlock {
			return static(2, by(model, 1000+contextledger.CategoryID(i%2), 0.5+float32(i%2)/4))
		})
		spread(func(int) *models.LedgerBlock { return static(3, by(rule, contextledger.CategoryUnclassified, 0)) })
		spread(func(int) *models.LedgerBlock { return static(4, by(cache, 1000, 0)) })
		spread(func(i int) *models.LedgerBlock { // a model first, then a rule of newer edges
			if i == 0 {
				return static(5, by(model, 1000, 1))
			}
			return static(5)
		})
		spread(func(i int) *models.LedgerBlock { // edges of two releases
			if i == sharedSessions-1 {
				return static(6, by(rule, contextledger.CategoryMCPToolDefs, 0))
			}
			return static(6)
		})
		v2 := session("v2", at, static(2, by(model, 1002, 0.1)))
		v2.Call.TaxonomyVersionID = 2
		store(t, db, v2)

		pairs := func() (out []string) {
			var rows []struct {
				Fingerprint                           []byte
				TaxonomyVersionID, CategoryID, Source int
			}
			require.NoError(t, db.Raw(`SELECT f.fingerprint, p.taxonomy_version_id, p.category_id, p.source FROM ledger_fingerprint_categories p
				JOIN ledger_fingerprints f ON f.id = p.fingerprint_id ORDER BY 1, 2`).Scan(&rows).Error)
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%d v%d: %d by %d", binary.BigEndian.Uint64(r.Fingerprint[8:]), r.TaxonomyVersionID, r.CategoryID, r.Source))
			}
			return out
		}
		require.NoError(t, d.update(t.Context()))
		assert.Equal(t, []int{1, 2, 3, 4, 5, 6}, fingerprints(t, db))
		want := []string{"1 v1: 4 by 1", "2 v1: 1001 by 3", "2 v2: 1002 by 3", "5 v1: 4 by 1", "6 v1: 5 by 1"}
		require.Equal(t, want, pairs())

		// A model that is surer later changes nothing, a rule does.
		store(t, db, session("later", at.Add(time.Minute), static(2, by(model, 1003, 1))))
		require.NoError(t, d.update(t.Context()))
		require.Equal(t, want, pairs())

		store(t, db, session("rule", at.Add(2*time.Minute), static(2)))
		require.NoError(t, d.update(t.Context()))
		want[1] = "2 v1: 4 by 1"
		assert.Equal(t, want, pairs())
	})
}

func TestDictionary_Bounds_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		d := dictionaryAt(t, db)
		add := func(fp int, key int32, seen time.Time) models.LedgerFingerprint {
			return models.LedgerFingerprint{FPVersion: contextledger.FPVersion, KeyID: key, Fingerprint: hashOf(fp),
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
			assert.EqualValues(t, maxDictionary, stored, "each has one category, and none is without its entry")
		}
		require.NoError(t, d.update(t.Context()))
		check(1)
		for i := range sharedSessions {
			store(t, db, session(fmt.Sprint("s", i), d.now().Add(-time.Hour), static(maxDictionary+1), static(maxDictionary+2)))
		}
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
