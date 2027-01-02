package vendorusage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

	t.Run("a plan that is billed later, while another one is corrected", func(t *testing.T) {
		gwen := seat{"gwen#5", "enterprise", early}
		later := [][2]string{{"Business", "9"}, {"Enterprise", "12"}}
		s := newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave, gwen)
		want := map[string]int64{"alice#1": 450, "dave#2": 450, "gwen#5": 1200}
		assert.Equal(t, want, s.run(later, alice, dave, gwen))

		s = newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave, gwen)
		assert.Equal(t, want, s.run(later, alice, gwen), "Dave's seat is removed")

		s = newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave, gwen)
		assert.Equal(t, want, s.run(later, gwen), "nobody has a seat of the corrected plan now")

		s = newSeatImport(t, pgtest.OpenSQLite(t))
		s.run(business("6"), alice, dave, gwen)
		assert.Equal(t, map[string]int64{"gwen#5": 1200}, s.run([][2]string{{"Enterprise", "12"}}, alice, gwen), "the corrected plan costs nothing")
	})
}

// With another account, the days that are read again are new ones: none is left
// out, however long that takes, and nobody of the other account has a part.
func TestChangedAccount_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		today := dayOf(time.Now())
		day := func(n int) time.Time { return today.AddDate(0, 0, n) }
		c, err := Create(db, copilot.ID, gitHubInput("GitHub", "old"))
		require.NoError(t, err)
		require.NoError(t, db.Model(c).UpdateColumn("created_at", day(-20)).Error)

		holders := map[string][]string{"old": {"alice#1", "dave#2"}, "new": {"gwen#5", "hugo#6"}}
		var fails time.Time
		v := copilot
		v.Fetch = func(_ context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
			if day.Equal(fails) {
				return nil, errors.New("made up")
			}
			seats, now := map[string]int64{}, holders[a.Config[organizationField]]
			Share(seats, 6e9, now, slices.Repeat([]int64{1}, len(now)))
			return costRows(models.VendorProductCopilotSeats, seats), nil
		}
		v.Delay = 0 // a day can be read when it is over
		now := &clock{at: today.Add(5 * time.Hour)}
		i := &importer{db: db, leader: leading(), now: func() time.Time { return now.at }, vendor: func(string) (Vendor, bool) { return v, true }}
		who := func(day time.Time) (out []string) {
			require.NoError(t, db.Model(&models.VendorUsageDay{}).Where("day = ?", day).Order("actor").Pluck("actor", &out).Error)
			return out
		}
		through := func() time.Time { return dayOf(*reload(t, db, c.ID).ImportedThrough) }
		change := func(in Input) {
			t.Helper()
			_, _, err := Update(db, c.ID, in)
			require.NoError(t, err)
		}
		organization := func(name string) Input {
			return Input{Config: map[string]string{organizationField: name, costsField: "on"}}
		}
		i.pass(context.Background())
		require.Equal(t, day(-1), through())
		change(Input{Name: ptr("Renamed"), APIKey: ptr("ghp_made_up_new")})
		change(organization("OLD"))
		change(organization("old"))
		require.Equal(t, day(-1), through(), "it is the same account")

		change(organization("new"))
		assert.Equal(t, day(-copilotCorrected-1), through())
		assert.Equal(t, holders["old"], who(day(-1)), "until it is imported again")
		_, _, err = SetPaused(db, c.ID, true)
		require.NoError(t, err)
		now.at = now.at.AddDate(0, 0, 12)
		i.pass(context.Background())
		_, _, err = SetPaused(db, c.ID, false)
		require.NoError(t, err)
		fails = day(-4)
		i.pass(context.Background())
		require.NotEmpty(t, reload(t, db, c.ID).LastError)
		assert.Equal(t, day(-5), through())
		assert.Equal(t, holders["old"], who(day(-4)))
		fails = time.Time{}
		now.at = now.at.Add(2 * time.Hour)
		i.pass(context.Background())
		require.Empty(t, reload(t, db, c.ID).LastError)
		assert.Equal(t, day(11), through())
		for n := -copilotCorrected; n < 12; n++ {
			assert.Equal(t, holders["new"], who(day(n)), "day %d", n)
		}
		assert.Equal(t, holders["old"], who(day(-copilotCorrected-1)), "an earlier day stays")

		holders["new"] = []string{"gwen#5"}
		now.at = now.at.AddDate(0, 0, 1)
		i.pass(context.Background())
		assert.Equal(t, []string{"gwen#5", "hugo#6"}, who(day(11)), "it is read again, and keeps its holders")
		assert.Equal(t, []string{"gwen#5"}, who(day(12)))

		// It only goes back, for each vendor with such a setting.
		earlier := day(-30)
		require.NoError(t, db.Model(c).UpdateColumn("imported_through", earlier).Error)
		change(organization("other"))
		assert.Equal(t, earlier, through())
		codex, err := Create(db, chatGPT.ID, Input{Name: ptr("Codex"), APIKey: ptr("made-up-key"), Config: map[string]string{workspaceField: "first"}})
		require.NoError(t, err)
		_, _, err = Update(db, codex.ID, Input{Config: map[string]string{workspaceField: "second"}})
		require.NoError(t, err)
		assert.Nil(t, reload(t, db, codex.ID).ImportedThrough)
		require.NoError(t, db.Model(codex).UpdateColumn("imported_through", day(-1)).Error)
		_, _, err = Update(db, codex.ID, Input{Config: map[string]string{workspaceField: "third"}})
		require.NoError(t, err)
		assert.Equal(t, day(-openAICorrected-1), dayOf(*reload(t, db, codex.ID).ImportedThrough))
	})
}
