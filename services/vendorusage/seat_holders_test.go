package vendorusage

import (
	"context"
	"encoding/json"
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

// seat is a seat at GitHub, as name#id.
type seat struct{ who, plan, since string }

// seatImport imports 1 December from GitHub's answers, a run each day. The
// sixth run does not read it again.
type seatImport struct {
	t   testing.TB
	db  *gorm.DB
	id  uint
	now *clock
}

func newSeatImport(t testing.TB, db *gorm.DB) *seatImport {
	migrate(t, db)
	c, err := Create(db, copilot.ID, gitHubInput("GitHub", "example-org"))
	require.NoError(t, err)
	require.NoError(t, db.Model(c).UpdateColumn("created_at", dec1).Error)
	now := &clock{}
	now.set("2026-12-04 05:00") // when 1 December can be read
	return &seatImport{t, db, c.ID, now}
}

// run reads the day with what GitHub bills for a plan, as [plan, amount], and returns
// the seat costs in cents.
func (s *seatImport) run(billed [][2]string, seats ...seat) map[string]int64 {
	s.t.Helper()
	b := billingFixtures(s.t)
	items := []string{}
	for _, plan := range billed {
		items = append(items, fmt.Sprintf(`{"date":"2026-12-01T00:00:00Z","product":"copilot","sku":"Copilot %s","unitType":"UserMonths","netAmount":%s}`, plan[0], plan[1]))
	}
	b.usage.Response.Body = json.RawMessage(`{"usageItems":[` + strings.Join(items, ",") + `]}`)
	list := []string{}
	for _, one := range seats {
		login, id := splitAccount(one.who)
		list = append(list, fmt.Sprintf(`{"created_at":"%sT09:00:00Z","plan_type":"%s","assignee":{"login":"%s","id":%s}}`, one.since, one.plan, login, id))
	}
	b.seats = []fixture{b.seats[0]}
	b.seats[0].Response.Body = json.RawMessage(fmt.Sprintf(`{"total_seats":%d,"seats":[%s]}`, len(seats), strings.Join(list, ",")))
	_, a := b.server(s.t)
	v := copilot
	v.Fetch = func(ctx context.Context, own *Account, day time.Time) ([]models.VendorUsageDay, error) {
		if !day.Equal(dec1) {
			return nil, nil
		}
		a.Config = own.Config
		return copilot.Fetch(ctx, a, day)
	}
	i := &importer{db: s.db, leader: leading(), now: func() time.Time { return s.now.at }, vendor: func(string) (Vendor, bool) { return v, true }}
	i.pass(context.Background())
	s.now.at = s.now.at.AddDate(0, 0, 1)
	require.Empty(s.t, reload(s.t, s.db, s.id).LastError)

	var rows []models.VendorUsageDay
	require.NoError(s.t, s.db.Where("day = ?", dec1).Find(&rows).Error)
	out, total := map[string]int64{}, int64(0)
	for _, r := range rows {
		if r.Product == models.VendorProductCopilotSeats {
			out[r.Actor] = (*r.CostNanos + 5e6) / 1e7
			total += *r.CostNanos
		}
	}
	want := int64(0)
	for _, plan := range billed {
		f, err := json.Number(plan[1]).Float64()
		require.NoError(s.t, err)
		want += int64(f*100+0.5) * 1e7
	}
	if reload(s.t, s.db, s.id).Config[costsField] != nil {
		assert.Equal(s.t, want, total, "what GitHub bills, exactly")
	}
	return out
}

const early = "2026-11-01"

func business(amount string) [][2]string { return [][2]string{{"Business", amount}} }

func TestSeatHolders_Postgres(t *testing.T) {
	alice, dave, erin := seat{"alice#1", "business", early}, seat{"dave#2", "business", early}, seat{"erin#3", "business", early}
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newSeatImport(t, db)
		equal := map[string]int64{"alice#1": 500, "dave#2": 500, "erin#3": 500}
		assert.Equal(t, equal, s.run(business("15"), alice, dave, erin))
		assert.Equal(t, equal, s.run(business("15"), alice, erin), "Dave's seat is removed")
		assert.Equal(t, map[string]int64{"alice#1": 600, "dave#2": 600, "erin#3": 600}, s.run(business("18"), alice, erin), "GitHub corrects the amount")
		assert.Equal(t, map[string]int64{"alice#1": 333, "dave#2": 333, "erin#3": 333}, s.run(business("10"), alice, erin), "also if it cannot be divided")

		finn := seat{"finn#4", "business", "2026-12-02"}
		assert.Equal(t, equal, s.run(business("15"), alice, erin, finn), "nobody gets a part of a day before their seat")
	})

	t.Run("the same person again", func(t *testing.T) {
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("15"), alice, dave, erin)
		again := dave
		again.since = "2026-12-05"
		renamed := seat{"alice-new#1", "business", early}
		assert.Equal(t, map[string]int64{"alice-new#1": 500, "dave#2": 500, "erin#3": 500}, s.run(business("15"), renamed, again, erin), "a new user name is the same person")
	})

	t.Run("plans", func(t *testing.T) {
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		gwen := seat{"gwen#5", "enterprise", early}
		// GitHub bills the second plan later.
		assert.Equal(t, map[string]int64{"alice#1": 300, "dave#2": 300}, s.run(business("6"), alice, dave, gwen))
		both := [][2]string{{"Business", "6"}, {"Enterprise", "12"}}
		want := map[string]int64{"alice#1": 300, "dave#2": 300, "gwen#5": 1200}
		assert.Equal(t, want, s.run(both, alice, gwen))
		upgraded := alice
		upgraded.plan = "enterprise"
		assert.Equal(t, want, s.run(both, upgraded, gwen), "nobody has a seat of the first plan now")
	})

	t.Run("nobody at first", func(t *testing.T) {
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		assert.Empty(t, s.run(nil, alice, dave))
		assert.Equal(t, map[string]int64{"alice#1": 600}, s.run(business("6"), alice), "nothing was billed yet")
		assert.Empty(t, s.run(nil, alice))
	})

	t.Run("costs turned off", func(t *testing.T) {
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave)
		_, _, err := Update(s.db, s.id, Input{Config: map[string]string{organizationField: "example-org"}})
		require.NoError(t, err)
		assert.Empty(t, s.run(business("6"), alice, dave))
	})

	t.Run("another organization", func(t *testing.T) {
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave)
		recent := time.Now().UTC().AddDate(0, 0, -2)
		require.NoError(t, s.db.Model(&models.VendorUsageDay{}).Where("day = ?", dec1).UpdateColumn("day", dayOf(recent)).Error)
		left := func() (n int64) {
			require.NoError(t, s.db.Model(&models.VendorUsageDay{}).Where("product = ?", models.VendorProductCopilotSeats).Count(&n).Error)
			return n
		}
		_, _, err := Update(s.db, s.id, Input{Config: map[string]string{organizationField: "Example-Org", costsField: "on"}})
		require.NoError(t, err)
		assert.EqualValues(t, 2, left(), "it is the same one")
		_, _, err = Update(s.db, s.id, Input{Config: map[string]string{organizationField: "new-org", costsField: "on"}})
		require.NoError(t, err)
		assert.Zero(t, left(), "its holders get no part in the seats of the other")
	})
}
