package vendorusage

import (
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// gitHubInput has a key of its own for each name.
func gitHubInput(name, organization string) Input {
	return Input{Name: &name, APIKey: ptr("ghp_made_up_" + name), Config: map[string]string{organizationField: organization, costsField: "on"}}
}

func count(t testing.TB, db *gorm.DB) (n int64) {
	t.Helper()
	require.NoError(t, db.Model(&models.VendorConnector{}).Count(&n).Error)
	return n
}

// An account that a setting names has one connector.
func TestSameAccount_Setting_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		first, err := Create(db, copilot.ID, gitHubInput("First", "Acme"))
		require.NoError(t, err)
		refused := func(err error) {
			t.Helper()
			require.ErrorIs(t, err, ErrSameAccount)
			assert.ErrorIs(t, err, ErrInvalid)
			assert.ErrorContains(t, err, `"First" already reads this account`)
			assert.NotContains(t, err.Error(), "made_up")
		}
		for _, organization := range []string{"Acme", "acme", " ACME "} {
			in := gitHubInput("second", organization)
			in.AnotherAccount = true // it is not
			_, err = Create(db, copilot.ID, in)
			refused(err)
		}
		_, _, err = SetPaused(db, first.ID, true)
		require.NoError(t, err)
		_, err = Create(db, copilot.ID, gitHubInput("second", "acme"))
		refused(err) // the days of a paused one are in the report too
		assert.EqualValues(t, 1, count(t, db))

		// One token can read two organizations.
		in := gitHubInput("Other", "other")
		in.APIKey = ptr("ghp_made_up_First")
		other, err := Create(db, copilot.ID, in)
		require.NoError(t, err)
		_, _, err = Update(db, other.ID, Input{Config: map[string]string{organizationField: "ACME"}})
		refused(err)
		assert.Equal(t, "other", reload(t, db, other.ID).Config[organizationField])

		// The first one can change, and so can one that is the same already.
		_, _, err = Update(db, first.ID, Input{APIKey: ptr("ghp_made_up_new"), Config: map[string]string{organizationField: "acme"}})
		require.NoError(t, err)
		require.NoError(t, db.Model(other).Update("config", models.JSONMap{organizationField: "aCME"}).Error)
		_, _, err = Update(db, other.ID, Input{Name: ptr("Old token"), APIKey: ptr("ghp_made_up_newer"), Config: map[string]string{organizationField: "aCME", costsField: "on"}})
		require.NoError(t, err)

		all, err := List(db)
		require.NoError(t, err)
		same := SameAccount(all)
		require.Len(t, same, 1)
		assert.Equal(t, []string{"First", "Old token"}, []string{same[0][0].Name, same[0][1].Name})
		_, err = Delete(db, other.ID)
		require.NoError(t, err)
		_, err = Create(db, chatGPT.ID, Input{Name: ptr("Codex"), APIKey: ptr("made-up-key"), Config: map[string]string{workspaceField: "acme"}})
		require.NoError(t, err, "an account of another vendor")
		_, err = Create(db, chatGPT.ID, Input{Name: ptr("Codex 2"), APIKey: ptr("made-up-key-2"), Config: map[string]string{workspaceField: "ACME"}})
		assert.ErrorIs(t, err, ErrSameAccount)
		all, err = List(db)
		require.NoError(t, err)
		assert.Empty(t, SameAccount(all))
	})
}

// Without such a setting, the key must be another one and the administrator says so.
func TestSameAccount_Key_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		secrets.SetDBRef(db)
		t.Cleanup(func() { secrets.SetDBRef(nil) })
		for name, key := range map[string]string{"SAME": "crsr_made_up_one", "ALSO_SAME": " crsr_made_up_one", "OTHER": "crsr_made_up_three"} {
			require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: name, Value: key}))
		}
		create := func(name, key string, another bool) (*models.VendorConnector, error) {
			return Create(db, grok.ID, Input{Name: &name, APIKey: &key, AnotherAccount: another})
		}
		first, err := create("First", "crsr_made_up_one", false)
		require.NoError(t, err)
		for _, key := range []string{"crsr_made_up_one", "$SECRET/SAME", "$SECRET/ALSO_SAME"} {
			_, err = create("b", key, true)
			require.ErrorIs(t, err, ErrSameAccount, key)
			assert.ErrorContains(t, err, `"First" already has this key`)
			assert.NotContains(t, err.Error(), "crsr_")
			assert.NotContains(t, err.Error(), "SAME")
		}
		_, err = create("b", "crsr_made_up_two", false)
		require.ErrorIs(t, err, ErrSameAccount)
		assert.ErrorContains(t, err, `"First" is already a connector for this vendor`)
		assert.ErrorContains(t, err, "another_account")
		assert.EqualValues(t, 1, count(t, db))

		second, err := create("Second", "$SECRET/OTHER", true)
		require.NoError(t, err)
		_, _, err = Update(db, first.ID, Input{APIKey: ptr("crsr_made_up_three")})
		assert.ErrorIs(t, err, ErrSameAccount, "the value of the other's secret")
		_, _, err = Update(db, second.ID, Input{APIKey: ptr("$SECRET/NOT_THERE")})
		require.NoError(t, err)
		_, err = create("c", "$SECRET/NOT_THERE", true)
		assert.ErrorIs(t, err, ErrSameAccount, "the same secret, which has no value yet")
		_, _, err = Update(db, first.ID, Input{APIKey: ptr("crsr_made_up_four"), Name: ptr("New key")})
		require.NoError(t, err, "another key for a connector needs no confirmation")
		_, _, err = Update(db, first.ID, Input{APIKey: ptr("crsr_made_up_four")})
		assert.NoError(t, err, "its own key again")
	})
}

func TestSameAccount_AtTheSameMoment_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		const n = 8
		pgtest.WarmPool(t, db, n)
		together := func(do func(i int) error) (done int) {
			var wg sync.WaitGroup
			errs, start := make([]error, n), make(chan struct{})
			for i := range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					errs[i] = do(i)
				}()
			}
			close(start)
			wg.Wait()
			for _, err := range errs {
				if err == nil {
					done++
				} else if !errors.Is(err, ErrSameAccount) {
					t.Error(err)
				}
			}
			return done
		}
		name := func(i int) string { return string(rune('a' + i)) }
		assert.Equal(t, 1, together(func(i int) error {
			_, err := Create(db, copilot.ID, gitHubInput(name(i), "acme"))
			return err
		}))
		assert.Equal(t, 1, together(func(i int) error {
			_, err := Create(db, grok.ID, Input{Name: ptr(name(i)), APIKey: ptr("crsr_made_up_" + name(i))})
			return err
		}))
		assert.EqualValues(t, 2, count(t, db))

		ids := make([]uint, n)
		for i := range n {
			c, err := Create(db, copilot.ID, gitHubInput(name(i), "org-"+name(i)))
			require.NoError(t, err)
			ids[i] = c.ID
		}
		assert.Equal(t, 1, together(func(i int) error {
			_, _, err := Update(db, ids[i], Input{Config: map[string]string{organizationField: "new"}})
			return err
		}))
	})
}
