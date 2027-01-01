package developercosts

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const unit = 1_000_000_000 // of a currency, in nanos

func day(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

func reportDB(t testing.TB, db *gorm.DB) *roller {
	t.Helper()
	r := testRoller(t, db)
	require.NoError(t, db.AutoMigrate(&models.User{}, &models.Group{}, &models.VendorUsageDay{}, &models.VendorIdentity{}, &models.VendorSeatPrice{}))
	return r
}

func addUser(t testing.TB, db *gorm.DB, email string, teams ...*models.Group) uint {
	t.Helper()
	u := models.User{Email: email, Name: email}
	require.NoError(t, db.Create(&u).Error)
	for _, team := range teams {
		require.NoError(t, db.Model(team).Association("Users").Append(&u))
	}
	return u.ID
}

func addVendor(t testing.TB, db *gorm.DB, vendor, product, kind, actor string, on time.Time, currency string, nanos int64) {
	t.Helper()
	require.NoError(t, db.Create(&models.VendorUsageDay{ConnectorID: 1, Vendor: vendor, Product: product, Day: on, ActorType: kind, Actor: actor, Currency: currency, CostNanos: &nanos}).Error)
}

func lines(rows []Row) []string {
	out := []string{}
	for _, r := range rows {
		product := r.Vendor
		if r.Product != "" {
			product += " " + r.Product
		}
		out = append(out, fmt.Sprintf("%s %s %s %v", r.Day.Format(time.DateOnly), product, r.Currency, float64(*r.Nanos)/unit))
	}
	return out
}

func TestRead_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := reportDB(t, db)
		team := &models.Group{Name: "Platform"}
		require.NoError(t, db.Create(team).Error)
		ana, ben, gone := addUser(t, db, "Ana@Example.com", team), addUser(t, db, "ben@example.com"), addUser(t, db, "gone@example.com")
		require.NoError(t, db.Create(&models.VendorIdentity{Vendor: "github_copilot", Actor: "1", UserID: ana}).Error)
		require.NoError(t, db.Create([]models.LLMChatRecord{
			call(day(3), ana, 10000, nil),
			call(day(3), ana, 20000, func(c *models.LLMChatRecord) { c.Currency = "EUR" }),
			call(day(4), 0, 5000, nil),
			call(day(4), gone, 7000, nil),
			call(day(1).Add(-time.Hour), ana, 1e6, nil), // before the range
		}).Error)
		require.NoError(t, db.Delete(&models.User{}, gone).Error)
		require.NoError(t, r.cycle(context.Background(), 0))

		const user = models.VendorActorUser
		addVendor(t, db, "github_copilot", "copilot_seats", user, "octo-ana#1", day(2), "USD", unit)
		addVendor(t, db, "github_copilot", "copilot_credits", user, "octo-ana#1", day(2), "USD", 2*unit)
		addVendor(t, db, "github_copilot", "copilot", user, "octo-ana#1", day(2), "credits", 300*unit)
		addVendor(t, db, "github_copilot", "copilot_seats", user, "octo-ben#2", day(2), "USD", unit) // not mapped
		addVendor(t, db, "github_copilot", "copilot_credits", models.VendorActorUnattributed, "", day(2), "USD", 3)
		addVendor(t, db, "grok", "grok_build", user, "ben@example.com", day(2), "USD", 4*unit)
		addVendor(t, db, "grok", "grok_build", user, "ben@example.com", day(8), "USD", 4*unit) // after the range
		addVendor(t, db, "anthropic", "claude_code", user, "ana@example.com", day(2), "USD", 50*unit)
		addVendor(t, db, "anthropic", "claude_code", models.VendorActorAPIKey, "ci", day(2), "USD", 60*unit)

		got, err := Read(db, day(1), day(8), testNow)
		require.NoError(t, err)
		type person struct {
			id, team uint
			c        Costs
		}
		var people []person
		for _, d := range got.Developers {
			people = append(people, person{d.UserID, d.TeamID, d.Costs})
		}
		anas := Costs{Gateway: Amounts{"USD": unit, "EUR": 2 * unit}, Billed: Amounts{"USD": 3 * unit}, API: Amounts{"USD": 50 * unit}, Credits: Amounts{"github_copilot": 300 * unit}}
		bens := Costs{Billed: Amounts{"USD": 4 * unit}}
		assert.Equal(t, []person{{ana, team.ID, anas}, {ben, 0, bens}}, people)
		assert.Equal(t, Amounts{"USD": 4 * unit, "EUR": 2 * unit}, got.Developers[0].Total(), "two currencies, and neither API costs nor credits")
		assert.ElementsMatch(t, []Team{{ID: team.ID, Name: "Platform", Users: 1, Costs: anas}, {Users: 1, Costs: bens}}, got.Teams)
		assert.ElementsMatch(t, []Unmatched{
			{Nobody{Kind: NobodyActor, Vendor: "anthropic", ActorType: "api_key", Actor: "ci"}, Costs{API: Amounts{"USD": 60 * unit}}},
			{Nobody{Kind: NobodyActor, Vendor: "github_copilot", ActorType: user, Actor: "octo-ben#2"}, Costs{Billed: Amounts{"USD": unit}}},
			{Nobody{Kind: NobodyDeleted}, Costs{Gateway: Amounts{"USD": 7 * unit / 10}}},
			{Nobody{Kind: NobodyNoUser}, Costs{Gateway: Amounts{"USD": unit / 2}}},
			{Nobody{Kind: NobodyUnnamed, Vendor: "github_copilot"}, Costs{Billed: Amounts{"USD": 3}}},
		}, got.Unmatched)
		assert.Equal(t, Amounts{"USD": 4*unit + 4*unit + unit + 7*unit/10 + unit/2 + 3, "EUR": 2 * unit}, got.Total.Total())
		assert.True(t, got.Progress.Filled)
		assert.False(t, got.Progress.Recounting)

		// What makes it up.
		var u models.User
		require.NoError(t, db.First(&u, ana).Error)
		rows, err := UserRows(db, &u, day(1), day(8), testNow)
		require.NoError(t, err)
		assert.Equal(t, []string{"2026-12-03  EUR 2", "2026-12-03  USD 1", "2026-12-02 anthropic claude_code USD 50", "2026-12-02 github_copilot copilot credits 300",
			"2026-12-02 github_copilot copilot_credits USD 2", "2026-12-02 github_copilot copilot_seats USD 1"}, lines(rows))
		rows, err = UnmatchedRows(db, Nobody{Kind: NobodyActor, Vendor: "github_copilot", ActorType: user, Actor: "octo-ben#2"}, day(1), day(8), testNow)
		require.NoError(t, err)
		assert.Equal(t, []string{"2026-12-02 github_copilot copilot_seats USD 1"}, lines(rows))
		rows, err = UnmatchedRows(db, Nobody{Kind: NobodyActor, Vendor: "github_copilot", ActorType: user, Actor: "octo-ana#1"}, day(1), day(8), testNow)
		require.NoError(t, err)
		assert.Empty(t, rows, "that is ana's")
	})
}

// In some currencies, ordinary costs are large numbers.
func TestRead_LargeAmounts_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := reportDB(t, db)
		in := func(currency string) func(*models.LLMChatRecord) {
			return func(c *models.LLMChatRecord) { c.Currency = currency }
		}
		ana, ben := addUser(t, db, "ana@example.com"), addUser(t, db, "ben@example.com")
		require.NoError(t, db.Create([]models.LLMChatRecord{
			call(day(3), ana, 9_300_000*10000, in("JPY")),
			call(day(3), ana, 6_000_000_000*10000, in("IDR")),
			call(day(3), ben, 6_000_000_000*10000, in("IDR")),
		}).Error)
		require.NoError(t, r.cycle(context.Background(), 0))
		got, err := Read(db, day(1), day(8), testNow)
		require.NoError(t, err)
		assert.Equal(t, Amounts{"JPY": 9_300_000 * unit, "IDR": 12_000_000_000 * unit}, got.Total.Total())
		rows, err := UserRows(db, &models.User{ID: ana, Email: "ana@example.com"}, day(1), day(8), testNow)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"2026-12-03  JPY 9.3e+06", "2026-12-03  IDR 6e+09"}, lines(rows))
	})
	for _, impossible := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e305} {
		assert.Zero(t, gatewayNanos(impossible))
	}
}

// An address can pass from a deleted account to a new one.
func TestRead_AddressOfADeletedAccount_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		reportDB(t, db)
		old := addUser(t, db, "ana@example.com")
		require.NoError(t, db.Delete(&models.User{}, old).Error)
		require.NoError(t, db.Unscoped().Model(&models.User{}).Where("id = ?", old).Update("deleted_at", day(3).Add(time.Hour)).Error)
		ana := addUser(t, db, "ana@example.com")
		for d := 2; d <= 5; d++ {
			addVendor(t, db, "grok", "grok_build", models.VendorActorUser, "ana@example.com", day(d), "USD", unit)
		}
		got, err := Read(db, day(1), day(8), testNow)
		require.NoError(t, err)
		require.Len(t, got.Developers, 1)
		assert.Equal(t, ana, got.Developers[0].UserID)
		assert.Equal(t, Amounts{"USD": 2 * unit}, got.Developers[0].Total(), "from the 4th on")
		require.Len(t, got.Unmatched, 1)
		assert.Equal(t, Amounts{"USD": 2 * unit}, got.Unmatched[0].Total())
	})
}

func TestSeats_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		reportDB(t, db)
		ana := addUser(t, db, "ana@example.com")
		price := &models.VendorSeatPrice{Vendor: "chatgpt", ValidFrom: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), PriceNanos: 100 * unit, Currency: "USD", Seats: 5}
		require.NoError(t, db.Create(price).Error)
		november, december := day(1).AddDate(0, -1, 0), day(1)
		sums := func(from, to time.Time) (user, actors, unused float64) {
			t.Helper()
			got, err := Read(db, from, to, testNow)
			require.NoError(t, err)
			for _, d := range got.Developers {
				assert.Equal(t, ana, d.UserID)
				user += d.Billed["USD"]
			}
			for _, u := range got.Unmatched {
				if u.Kind == NobodyUnusedSeats {
					unused += u.Billed["USD"]
				} else {
					actors += u.Billed["USD"]
				}
			}
			assert.Equal(t, user+actors+unused, got.Total.Billed["USD"])
			return
		}
		check := func(from, to time.Time, wantUser, wantActors, wantUnused float64) {
			t.Helper()
			user, actors, unused := sums(from, to)
			assert.Equal(t, [3]float64{wantUser, wantActors, wantUnused}, [3]float64{user, actors, unused})
		}
		check(november, december, 0, 0, 500*unit) // nobody is known

		for _, actor := range []string{"ana@example.com", "someone@example.com"} {
			addVendor(t, db, "chatgpt", "codex", models.VendorActorUser, actor, november.AddDate(0, 0, 20), "credits", unit)
		}
		check(november, december, 100*unit, 100*unit, 300*unit)
		check(november, november.AddDate(0, 0, 3), 10*unit, 10*unit, 30*unit)
		// Days of the current month that have not come cost nothing yet.
		_, _, unused := sums(december, december.AddDate(0, 1, 0))
		assert.EqualValues(t, int64(500*unit)*7/31, unused)

		// More users than seats share what the seats cost.
		require.NoError(t, db.Model(price).Update("seats", 1).Error)
		check(november, december, 50*unit, 50*unit, 0)

		// Another price from a day on, here in another currency.
		require.NoError(t, db.Create(&models.VendorSeatPrice{Vendor: "chatgpt", ValidFrom: november.AddDate(0, 0, 15), PriceNanos: 30 * unit, Currency: "EUR", Seats: 1}).Error)
		got, err := Read(db, november, december, testNow)
		require.NoError(t, err)
		assert.Equal(t, Amounts{"USD": 50 * unit, "EUR": 15 * unit}, got.Total.Billed)
		var u models.User
		require.NoError(t, db.First(&u, ana).Error)
		rows, err := UserRows(db, &u, november, december, testNow)
		require.NoError(t, err)
		assert.Equal(t, []string{"2026-11-21 chatgpt codex credits 1", "2026-11-16 chatgpt seat EUR 7.5", "2026-11-01 chatgpt seat USD 25"}, lines(rows))
	})
}

// Anthropic reports the use of API keys, and not who uses a seat: a user of an API key
// gets no part of what the seats cost.
func TestSeats_WhoUsesThemIsNotReported_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		reportDB(t, db)
		ana := addUser(t, db, "ana@example.com")
		november, december := day(1).AddDate(0, -1, 0), day(1)
		require.NoError(t, db.Create(&models.VendorSeatPrice{Vendor: "anthropic", ValidFrom: november, PriceNanos: 100 * unit, Currency: "USD", Seats: 1}).Error)
		for _, actor := range []string{"ana@example.com", "someone@example.com"} {
			addVendor(t, db, "anthropic", "claude_code", models.VendorActorUser, actor, november, "USD", 5*unit)
		}
		got, err := Read(db, november, december, testNow)
		require.NoError(t, err)
		require.Len(t, got.Developers, 1)
		assert.Equal(t, Costs{API: Amounts{"USD": 5 * unit}}, got.Developers[0].Costs)
		assert.ElementsMatch(t, []Unmatched{
			{Nobody{Kind: NobodyActor, Vendor: "anthropic", ActorType: models.VendorActorUser, Actor: "someone@example.com"}, Costs{API: Amounts{"USD": 5 * unit}}},
			{Nobody{Kind: NobodyUnusedSeats, Vendor: "anthropic"}, Costs{Billed: Amounts{"USD": 100 * unit}}},
		}, got.Unmatched)
		var u models.User
		require.NoError(t, db.First(&u, ana).Error)
		rows, err := UserRows(db, &u, november, december, testNow)
		require.NoError(t, err)
		assert.Equal(t, []string{"2026-11-01 anthropic claude_code USD 5"}, lines(rows))
	})
}

// The days of a month add up to its price, however it is cut.
func TestPartOfMonth(t *testing.T) {
	for _, days := range []int{28, 30, 31} {
		var sum int64
		for d := range days {
			sum += partOfMonth(19_990_000_001, 7, d, d+1, days)
		}
		assert.EqualValues(t, 7*19_990_000_001, sum)
	}
}

func TestReadProgress(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	r := reportDB(t, db)
	p, err := ReadProgress(db, testNow)
	require.NoError(t, err)
	assert.Equal(t, Progress{}, p)
	require.NoError(t, r.cycle(context.Background(), time.Nanosecond))
	p, err = ReadProgress(db, testNow)
	require.NoError(t, err)
	assert.Equal(t, day(8), *p.From)
	assert.False(t, p.Filled)
	assert.False(t, p.Recounting)
	require.NoError(t, r.cycle(context.Background(), 0))
	r.repriced.Store(true)
	require.NoError(t, r.cycle(context.Background(), time.Nanosecond))
	p, err = ReadProgress(db, testNow)
	require.NoError(t, err)
	assert.True(t, p.Filled)
	assert.True(t, p.Recounting)
}
