package vendorusage

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// billing is what GitHub's billing API answers for 1 December.
type billing struct {
	usage, credits fixture
	seats          []fixture
	noUse          bool
}

func billingFixtures(t testing.TB) billing {
	return billing{
		usage: loadFixture(t, "github-copilot/billing-usage.json").with(t, "2026-11-", "2026-12-"),
		credits: loadFixture(t, "github-copilot/ai-credit-usage.json").with(t, `"month":11`, `"month":12`).
			with(t, `"netAmount":1.0`, `"netAmount":0.1`),
		seats: []fixture{loadFixture(t, "github-copilot/seats-page-1.json"), loadFixture(t, "github-copilot/seats-page-2.json")},
	}
}

func (b billing) fetch(t testing.TB) ([]models.VendorUsageDay, *vendorAPI, error) {
	t.Helper()
	api, a := b.server(t)
	rows, err := copilot.Fetch(context.Background(), a, dec1)
	if err == nil {
		assert.NoError(t, check(rows))
	}
	return rows, api, err
}

func (b billing) server(t testing.TB) (*vendorAPI, *Account) {
	links, file := copilotFixtures(t)
	if b.noUse {
		links = loadFixture(t, "github-copilot/users-1-day-empty.json")
	}
	use, _ := gitHub(t, always(links), always(file))
	api := newVendorAPI(t, func(r *http.Request) fixture {
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/billing/usage"):
			return b.usage
		case strings.HasSuffix(path, "/ai_credit/usage"):
			return b.credits
		case strings.HasSuffix(path, "/billing/seats"):
			if r.URL.Query().Get("page") == "1" {
				return b.seats[0]
			}
			return b.seats[len(b.seats)-1]
		}
		return use(r)
	})
	return api, &Account{Key: "github_pat_made_up", URL: api.URL, Config: map[string]string{organizationField: "example-org", costsField: "on"}, wait: noWait}
}

func costOf(product, actor string, nanos int64) models.VendorUsageDay {
	row := models.VendorUsageDay{Product: product, ActorType: models.VendorActorUser, Actor: actor, Currency: "USD", CostNanos: &nanos}
	if actor == "" {
		row.ActorType = models.VendorActorUnattributed
	}
	return row
}

func costsOnly(rows []models.VendorUsageDay) []models.VendorUsageDay {
	var out []models.VendorUsageDay
	for _, r := range rows {
		if slices.Contains(models.VendorCostProducts, r.Product) {
			out = append(out, r)
		}
	}
	return out
}

func TestCopilotCosts_Day(t *testing.T) {
	b := billingFixtures(t)
	rows, api, err := b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, []models.VendorUsageDay{
		{Product: "copilot", ActorType: "user", Actor: "octo-ana#2000001", Currency: "credits", CostNanos: ptr[int64](1_500_000_000)},
		{Product: "copilot_code_review", ActorType: "user", Actor: "octo-ben#2000002", Currency: "credits", CostNanos: ptr[int64](0)},
		costOf("copilot_seats", "octo-ana#2000001", 3_000_000_000),
		costOf("copilot_seats", "octo-ben#2000002", 3_000_000_000),
		costOf("copilot_credits", "octo-ana#2000001", 100_000_000),
	}, rows, "octo-ben has a seat and used no credits; other days and other products of GitHub are not in it")

	var paths []string
	for _, r := range api.seen() {
		if r.URL.Path == copilotFilePath {
			continue
		}
		assert.Equal(t, "Bearer github_pat_made_up", r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path+"?"+r.URL.Query().Encode())
	}
	assert.Equal(t, []string{
		"/orgs/example-org/copilot/metrics/reports/users-1-day?day=2026-12-01",
		"/orgs/example-org/copilot/billing/seats?page=1&per_page=100",
		"/orgs/example-org/copilot/billing/seats?page=2&per_page=100",
		"/organizations/example-org/settings/billing/usage?day=1&month=12&year=2026",
		"/organizations/example-org/settings/billing/ai_credit/usage?day=1&month=12&year=2026",
	}, paths)
}

func TestCopilotCosts_OffAsksForNothing(t *testing.T) {
	links, file := copilotFixtures(t)
	rows, api, _, err := fetchGitHub(t, always(links), always(file))
	require.NoError(t, err)
	assert.Empty(t, costsOnly(rows))
	for _, r := range api.seen() {
		assert.NotContains(t, r.URL.Path, "billing")
	}
	api, a := billingFixtures(t).server(t)
	delete(a.Config, costsField)
	require.NoError(t, copilot.Test(context.Background(), a, dec1))
	assert.Len(t, api.seen(), 1)
}

func TestCopilotCosts_SeatsAreReadOnceInARun(t *testing.T) {
	api, a := billingFixtures(t).server(t)
	for range 2 {
		_, err := copilot.Fetch(context.Background(), a, dec1)
		require.NoError(t, err)
	}
	n := 0
	for _, r := range api.seen() {
		if strings.HasSuffix(r.URL.Path, "/billing/seats") {
			n++
		}
	}
	assert.Equal(t, 2, n, "its two pages")
}

func TestCopilotCosts_NobodyToShare(t *testing.T) {
	b := billingFixtures(t)
	b.noUse = true
	b.seats[1] = b.seats[1].with(t, `"created_at":"2026-11-01T09:00:00+00:00"`, `"created_at":"2026-12-02T00:00:00Z"`)
	rows, _, err := b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, []models.VendorUsageDay{
		costOf("copilot_seats", "octo-ana#2000001", 6_000_000_000),
		costOf("copilot_credits", "", 100_000_000),
	}, rows, "octo-ben had no seat yet, and nobody used credits")

	b.seats[0] = b.seats[0].with(t, `"plan_type":"business"`, `"plan_type":"enterprise"`)
	rows, _, err = b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, costOf("copilot_seats", "", 6_000_000_000), rows[0], "nobody has a seat of the plan that was billed")

	b.usage = b.usage.with(t, `"sku":"Copilot Business"`, `"sku":"Copilot New"`)
	rows, _, err = b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, costOf("copilot_seats", "octo-ana#2000001", 6_000_000_000), rows[0], "of every plan")
}

func TestCopilotCosts_NoCosts(t *testing.T) {
	b := billingFixtures(t)
	b.usage.Response.Body = []byte(`{"usageItems":[]}`)
	b.credits = loadFixture(t, "github-copilot/ai-credit-usage-empty.json").with(t, `"month":11`, `"month":12,"day":1`)
	b.seats = []fixture{loadFixture(t, "github-copilot/seats.json")}
	b.seats[0].Response.Body = []byte(`{"total_seats":0,"seats":[]}`)
	rows, _, err := b.fetch(t)
	require.NoError(t, err)
	assert.Empty(t, costsOnly(rows))
}

// A seat cost that AI credits are also in would be counted twice.
func TestCopilotCosts_OnlySeatsAreSeats(t *testing.T) {
	b := billingFixtures(t)
	b.usage = b.usage.with(t, `"unitType":"UserMonths"`, `"unitType":"ai-credits"`)
	rows, _, err := b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, []models.VendorUsageDay{costOf("copilot_credits", "octo-ana#2000001", 100_000_000)}, costsOnly(rows))
}

func TestCopilotCosts_Errors(t *testing.T) {
	denied := loadFixture(t, "github-copilot/404-no-permission.json")
	for name, change := range map[string]func(*billing){
		"seats": func(b *billing) { b.seats[0] = denied }, "billing usage": func(b *billing) { b.usage = denied }, "billing of AI credits": func(b *billing) { b.credits = denied },
	} {
		b := billingFixtures(t)
		change(&b)
		_, a := b.server(t)
		err := copilot.Test(context.Background(), a, dec1)
		require.ErrorContains(t, err, name+": ")
		assert.ErrorContains(t, err, "Administration (read)", "the test of the connector says what is missing")
		assert.ErrorContains(t, err, copilotCosts.Label, "and how to do without")
	}

	for _, c := range [][2]string{
		{`"usageItems":`, `"items":`}, {`"date":"2026-12-01T00:00:00Z"`, `"day":"x"`}, {`"product":"copilot"`, `"name":"copilot"`}, {`"unitType":"UserMonths"`, `"unit":"UserMonths"`},
		{`"netAmount":6.0`, `"net":6.0`}, {`"netAmount":6.0`, `"netAmount":null`}, {`"netAmount":6.0`, `"netAmount":1e300`}, {`"sku":"Copilot Business"`, `"kind":"x"`},
	} {
		b := billingFixtures(t)
		b.usage = b.usage.with(t, c[0], c[1])
		rows, _, err := b.fetch(t)
		assert.Error(t, err, c[1])
		assert.Nil(t, rows)
	}
	for _, c := range [][2]string{
		// The amount of a month must not become that of a day.
		{`"day":1`, `"days":1`}, {`"day":1`, `"day":2`}, {`"year":2026`, `"year":2025`}, {`"month":12`, `"month":11`},
		{`"usageItems":`, `"items":`}, {`"netAmount":0.1`, `"net":0.1`}, {`"product":"copilot"`, `"name":"copilot"`},
	} {
		b := billingFixtures(t)
		b.credits = b.credits.with(t, c[0], c[1])
		_, _, err := b.fetch(t)
		assert.Error(t, err, c[1])
	}
	for _, c := range [][2]string{
		{`"total_seats":2`, `"total_seats":3`}, {`"total_seats":`, `"total":`}, {`"seats":[`, `"list":[`}, {`"created_at":`, `"created":`}, {`"plan_type":`, `"plan":`},
		{`"assignee":`, `"user":`}, {`"id":2000001`, `"id":0`}, {`"login":"octo-ana"`, `"login":"a#1"`},
	} {
		b := billingFixtures(t)
		b.seats[0] = b.seats[0].with(t, c[0], c[1])
		if c[0] == `"total_seats":2` {
			b.seats[1].Response.Body = []byte(`{"total_seats":3,"seats":[]}`)
		}
		_, _, err := b.fetch(t)
		assert.Error(t, err, c[1])
	}
}

func TestCopilotCosts_SeatWithoutAUser(t *testing.T) {
	b := billingFixtures(t)
	b.seats = []fixture{loadFixture(t, "github-copilot/seats.json")}
	b.seats[0].Response.Body = []byte(`{"total_seats":2,"seats":[{"created_at":"2026-11-01T09:00:00Z","plan_type":"business","assignee":null},
		{"created_at":"2026-11-01T09:00:00Z","plan_type":"business","assignee":{"login":"Octo-Ana","id":2000001}}]}`)
	rows, _, err := b.fetch(t)
	require.NoError(t, err)
	assert.Equal(t, []models.VendorUsageDay{costOf("copilot_seats", "", 3_000_000_000), costOf("copilot_seats", "octo-ana#2000001", 3_000_000_000)}, costsOnly(rows)[:2])
}

func TestShare(t *testing.T) {
	names := []string{"a", "b", "c"}
	for _, c := range []struct {
		amount  int64
		weights []int64
		want    map[string]int64
	}{
		{10, []int64{1, 1, 1}, map[string]int64{"a": 3, "b": 3, "c": 4}},
		{-10, []int64{1, 1, 1}, map[string]int64{"a": -3, "b": -3, "c": -4}},
		{100, []int64{1, 0, 3}, map[string]int64{"a": 25, "b": 0, "c": 75}},
		{7, []int64{0, 0, 0}, map[string]int64{"": 7}},
		{7, nil, map[string]int64{"": 7}},
		{9e18, []int64{9e18, 9e18, 0}, map[string]int64{"a": 4.5e18, "b": 4.5e18, "c": 0}},
	} {
		got := map[string]int64{}
		share(got, c.amount, names[:len(c.weights)], c.weights)
		assert.Equal(t, c.want, got)
	}
}

func TestCopilotCosts_Setting(t *testing.T) {
	set := func(value string) (models.JSONMap, error) {
		c := &models.VendorConnector{}
		err := copilot.apply(c, Input{Config: map[string]string{organizationField: "acme", costsField: value}})
		return c.Config, err
	}
	for value, want := range map[string]models.JSONMap{"on": {organizationField: "acme", costsField: "on"}, "": {organizationField: "acme"}} {
		got, err := set(value)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := set("yes")
	assert.ErrorIs(t, err, ErrInvalid)
}
