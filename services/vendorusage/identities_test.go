package vendorusage

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func addUser(t testing.TB, db *gorm.DB, email string) uint {
	t.Helper()
	u := models.User{Email: email, Name: "Name of " + email}
	require.NoError(t, db.Create(&u).Error)
	return u.ID
}

func addUse(t testing.TB, db *gorm.DB, actor string, days ...int) {
	t.Helper()
	for _, d := range days {
		require.NoError(t, db.Create(&models.VendorUsageDay{ConnectorID: 1, Vendor: copilot.ID, Product: copilotProduct, Day: dec1.AddDate(0, 0, d-1),
			ActorType: models.VendorActorUser, Actor: actor, Currency: creditsCurrency, Requests: ptr[int64](1)}).Error)
	}
}

// A seat is not use, but its holder can be mapped.
func TestAccounts_SeatWithoutUse_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		ana := addUser(t, db, "ana@example.com")
		addUse(t, db, "octo-ana#1", 1)
		for _, actor := range []string{"octo-ana#1", "octo-ben#2"} {
			seat := costOf(models.VendorProductCopilotSeats, actor, 1)
			seat.ConnectorID, seat.Vendor, seat.Day = 1, copilot.ID, dec1.AddDate(0, 0, 4)
			require.NoError(t, db.Create(&seat).Error)
		}
		accounts, err := Accounts(db, copilot.ID)
		require.NoError(t, err)
		assert.Equal(t, []VendorAccount{{ID: "1", Name: "octo-ana", LastDay: "2026-12-01"}, {ID: "2", Name: "octo-ben"}}, accounts)
		_, after, err := MapAccount(db, copilot.ID, "2", "ana@example.com")
		require.NoError(t, err)
		assert.Equal(t, ana, after.UserID)
	})
}

func TestAccounts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		ana, ben := addUser(t, db, "Ana@Example.com"), addUser(t, db, "ben@example.com")
		addUse(t, db, "octo-ana#1", 1, 2)
		addUse(t, db, "octo-ben#2", 1)
		day := dec1
		whose := func(actor string) uint {
			t.Helper()
			p, err := LoadPeople(db, copilot.ID, []string{actor})
			require.NoError(t, err)
			return p.UserID(actor, day)
		}
		list := func() map[string]VendorAccount {
			t.Helper()
			accounts, err := Accounts(db, copilot.ID)
			require.NoError(t, err)
			out := map[string]VendorAccount{}
			for _, a := range accounts {
				out[a.ID] = a
			}
			require.Len(t, out, len(accounts))
			return out
		}
		assert.Zero(t, whose("octo-ana#1"), "not mapped")
		assert.Equal(t, VendorAccount{ID: "1", Name: "octo-ana", LastDay: "2026-12-02"}, list()["1"])

		before, after, err := MapAccount(db, copilot.ID, "1", " ana@example.com ")
		require.NoError(t, err)
		assert.Nil(t, before)
		assert.Equal(t, ana, after.UserID)
		assert.Equal(t, ana, whose("octo-ana#1"))
		assert.Zero(t, whose("octo-ben#2"))
		assert.Equal(t, "Ana@Example.com", list()["1"].User.Email)

		// The import replaces the rows of a day, and the mapping stays.
		require.NoError(t, db.Where("1 = 1").Delete(&models.VendorUsageDay{}).Error)
		assert.Equal(t, ana, list()["1"].User.ID, "shown without use too")
		addUse(t, db, "octo-ana#1", 1, 2)
		assert.Equal(t, ana, whose("octo-ana#1"))

		// A new name is the same person, and someone else with the old name is not.
		addUse(t, db, "octo-ana-new#1", 3)
		addUse(t, db, "octo-ana#3", 4)
		assert.Equal(t, ana, whose("octo-ana-new#1"))
		assert.Zero(t, whose("octo-ana#3"))
		assert.Equal(t, "octo-ana-new", list()["1"].Name)
		assert.Nil(t, list()["3"].User)

		before, after, err = MapAccount(db, copilot.ID, "1", "ben@example.com")
		require.NoError(t, err)
		assert.Equal(t, ana, before.UserID)
		assert.Equal(t, ben, after.UserID)
		assert.Equal(t, before.ID, after.ID)
		assert.Equal(t, ben, whose("octo-ana#1"), "mapped again")

		for _, id := range []string{"99", "", "octo-ana", "01", "%", "_"} {
			_, _, err = MapAccount(db, copilot.ID, id, "ben@example.com")
			assert.ErrorIs(t, err, ErrNoAccount, id)
		}
		addUser(t, db, "BEN@example.com")
		require.NoError(t, db.Delete(&models.User{}, addUser(t, db, "gone@example.com")).Error)
		for _, email := range []string{"", "nobody@example.com", "ben@example.com", "gone@example.com"} {
			_, _, err = MapAccount(db, copilot.ID, "1", email)
			assert.ErrorIs(t, err, ErrInvalid, email)
		}
		for _, vendor := range []string{"anthropic", "nobody"} {
			_, _, err = MapAccount(db, vendor, "1", "ana@example.com")
			assert.ErrorIs(t, err, ErrInvalid)
			_, err = UnmapAccount(db, vendor, "1")
			assert.ErrorIs(t, err, ErrInvalid)
			_, err = Accounts(db, vendor)
			assert.ErrorIs(t, err, ErrInvalid)
		}

		// A mapping that a deletion left behind matches nobody.
		require.NoError(t, db.Delete(&models.User{}, ben).Error)
		assert.Zero(t, whose("octo-ana#1"))
		assert.Nil(t, list()["1"].User)

		gone, err := UnmapAccount(db, copilot.ID, "1")
		require.NoError(t, err)
		assert.Equal(t, ben, gone.UserID)
		_, err = UnmapAccount(db, copilot.ID, "1")
		assert.ErrorIs(t, err, ErrNoAccount)
	})
}

func TestImportAccounts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		ana, ben := addUser(t, db, "ana@example.com"), addUser(t, db, "ben@example.com")
		addUse(t, db, "octo-ana#1", 1)
		addUse(t, db, "octo-ben#2", 1)
		addUse(t, db, "taken#3", 1)
		addUse(t, db, "taken#4", 2)
		_, _, err := MapAccount(db, copilot.ID, "2", "ana@example.com")
		require.NoError(t, err)
		file := strings.Join([]string{
			"\ufeffEmail, Name ,USERNAME", "ana@example.com,\"Ana, A.\",@Octo-Ana", "BEN@example.com,Ben,octo-ben", "", "ana@example.com,x,octo-ana",
			"ana@example.com,x,nobody", "ana@example.com,x,taken", "short", "nobody@example.com,x,octo-ana",
		}, "\r\n")
		got, err := ImportAccounts(db, copilot.ID, strings.NewReader(file))
		require.NoError(t, err)
		assert.Equal(t, 2, got.Mapped)
		assert.Zero(t, got.Unchanged)
		assert.Equal(t, map[string]uint{"2": ana}, got.Before)
		assert.Equal(t, map[string]uint{"1": ana, "2": ben}, got.After)
		var lines []int
		for _, r := range got.Refused {
			lines = append(lines, r.Line)
			assert.NotContains(t, r.Reason, ErrInvalid.Error())
		}
		assert.Equal(t, []int{5, 6, 7, 8, 9}, lines)

		got, err = ImportAccounts(db, copilot.ID, strings.NewReader("username,email\nocto-ana,ana@example.com\nocto-ben,nobody@example.com"))
		require.NoError(t, err)
		assert.Equal(t, 1, got.Unchanged)
		assert.Zero(t, got.Mapped)
		assert.Equal(t, []RefusedLine{{Line: 3, Reason: "no Studio user has this email address"}}, got.Refused)
		p, err := LoadPeople(db, copilot.ID, nil)
		require.NoError(t, err)
		assert.Equal(t, ben, p.UserID("octo-ben#2", dec1), "a line that is refused changes nothing")

		for _, file := range []string{"", "octo-ana,ana@example.com", "username\nocto-ana", "username,email\n\"a", "username,email\n" + strings.Repeat("a,b\n", MaxImportLines+1)} {
			_, err := ImportAccounts(db, copilot.ID, strings.NewReader(file))
			assert.ErrorIs(t, err, ErrInvalid, file[:min(20, len(file))])
		}
		_, err = ImportAccounts(db, "anthropic", strings.NewReader("username,email"))
		assert.ErrorIs(t, err, ErrInvalid)

		// As many as a large organization has.
		const many = 2500
		var users []models.User
		var days []models.VendorUsageDay
		big := "username,email\n"
		for i := range many {
			users = append(users, models.User{Email: fmt.Sprintf("u%d@example.com", i), Name: "u"})
			days = append(days, models.VendorUsageDay{ConnectorID: 1, Vendor: copilot.ID, Product: copilotProduct, Day: dec1, ActorType: models.VendorActorUser, Actor: fmt.Sprintf("u%d#%d", i, 1000+i), Currency: creditsCurrency})
			big += fmt.Sprintf("u%d,u%d@example.com\n", i, i)
		}
		require.NoError(t, db.CreateInBatches(users, 500).Error)
		require.NoError(t, db.CreateInBatches(days, 500).Error)
		started := time.Now()
		got, err = ImportAccounts(db, copilot.ID, strings.NewReader(big))
		require.NoError(t, err)
		assert.Equal(t, many, got.Mapped)
		assert.Empty(t, got.Refused)
		t.Log("imported in", time.Since(started))
	})
}
