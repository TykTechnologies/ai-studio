package vendorusage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

var mar18 = time.Date(2024, 3, 18, 0, 0, 0, 0, time.UTC)

// grokFixtures are the published examples for mar18 alone.
func grokFixtures(t testing.TB) (usage, spend fixture) {
	usage = loadFixture(t, "grok-build/daily-usage.json").with(t, `"endDate":1710892800000`, `"endDate":1710806400000`)
	spend = loadFixture(t, "grok-build/spend.json").with(t, `"startDate":1790812800000,"endDate":1793491200000`, `"startDate":1710720000000,"endDate":1710806400000`)
	return usage, spend
}

func eitherGrok(usage, spend fixture) func(*http.Request) fixture {
	return func(r *http.Request) fixture {
		if r.URL.Path == grokUsage {
			return usage
		}
		return spend
	}
}

func TestGrok_Day(t *testing.T) {
	usage, spend := grokFixtures(t)
	var bodies []map[string]any
	answers := eitherGrok(usage, spend)
	rows, api, _, err := fetchFrom(t, grok, mar18, func(r *http.Request) fixture {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		assert.NoError(t, json.Unmarshal(b, &body))
		bodies = append(bodies, body)
		return answers(r)
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []models.VendorUsageDay{
		{Product: "grok_build", ActorType: "user", Actor: "developer@example.com", Currency: "USD", Requests: ptr[int64](185), CostNanos: ptr[int64](24_501_254_870)},
		{Product: "grok_build", ActorType: "user", Actor: "admin@example.com", Currency: "USD", CostNanos: ptr[int64](18_755_001_230)},
	}, rows, "the spending is what is beyond the seat")
	require.Len(t, api.seen(), 2)
	for i, f := range []fixture{usage, spend} {
		r := api.seen()[i]
		sameRequest(t, f, r)
		assert.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("sk-admin-made-up:")), r.Header.Get("Authorization"))
	}
	assert.Equal(t, map[string]any{"startDate": 1710720000000.0, "endDate": 1710806400000.0}, bodies[0])
	assert.Equal(t, "2024-03-18T00:00:00Z", bodies[1]["startDate"])
	assert.Equal(t, "2024-03-19T00:00:00Z", bodies[1]["endDate"], "without its end")
}

func TestGrok_Members(t *testing.T) {
	usage, spend := grokFixtures(t)
	// Who did nothing has no row. Who was active and spent nothing has.
	rows, _, _, err := fetchFrom(t, grok, mar18, eitherGrok(usage, spend.with(t, `"spendCents":1875.500123`, `"spendCents":0`).with(t, `"spendCents":2450.125487`, `"spendCents":0`)))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 0, *rows[0].CostNanos)
	// Two members with one address, and one without.
	rows, _, _, err = fetchFrom(t, grok, mar18, eitherGrok(usage, spend.with(t, "admin@example.com", " Developer@Example.com")))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 43_256_256_100, *rows[0].CostNanos)
	rows, _, _, err = fetchFrom(t, grok, mar18, eitherGrok(usage.with(t, `"email":"developer@example.com"`, `"email":null`), spend))
	require.NoError(t, err)
	assert.Contains(t, byActor(rows), "user 12345")

	empty := loadFixture(t, "grok-build/daily-usage-empty-day.json").with(t, `"endDate":1710892800000`, `"endDate":1710806400000`)
	none := spend
	none.Response.Body = []byte(`{"teamMemberSpend":[],"period":{"startDate":1710720000000,"endDate":1710806400000},"totalMembers":0,"totalPages":0}`)
	rows, _, _, err = fetchFrom(t, grok, mar18, eitherGrok(empty, none))
	require.NoError(t, err)
	assert.Empty(t, rows)
	// A row of the next day, if the end is included.
	rows, _, _, err = fetchFrom(t, grok, mar18, eitherGrok(usage.with(t, `"day":"2024-03-18"`, `"day":"2024-03-19"`), none))
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestGrok_Paging(t *testing.T) {
	usage, spend := grokFixtures(t)
	first := spend.with(t, `"totalPages":1`, `"totalPages":2`)
	pages := func(second fixture) func(*http.Request) fixture {
		return func(r *http.Request) fixture {
			if r.URL.Path == grokUsage {
				return usage
			}
			var body struct{ Page int }
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			if body.Page == 1 {
				return first
			}
			assert.Equal(t, 2, body.Page)
			return second
		}
	}
	rows, _, _, err := fetchFrom(t, grok, mar18, pages(first.with(t, `"userId":"user_`, `"userId":"user_2`).with(t, "admin@", "third@")))
	require.NoError(t, err)
	got := byActor(rows)
	assert.Len(t, got, 3)
	assert.EqualValues(t, 2*24_501_254_870, *got["user developer@example.com"].CostNanos, "both pages count")
	_, _, _, err = fetchFrom(t, grok, mar18, pages(first))
	assert.ErrorContains(t, err, "twice")
	none := first
	none.Response.Body = []byte(`{"teamMemberSpend":[],"period":{"startDate":1710720000000,"endDate":1710806400000},"totalPages":3}`)
	_, _, _, err = fetchFrom(t, grok, mar18, pages(none))
	assert.ErrorContains(t, err, "totalPages")
}

func TestGrok_Errors(t *testing.T) {
	usage, spend := grokFixtures(t)
	refused := loadFixture(t, "grok-build/401.json")
	for _, answers := range []func(*http.Request) fixture{eitherGrok(refused, spend), eitherGrok(usage, refused)} {
		rows, _, _, err := fetchFrom(t, grok, mar18, answers)
		assert.ErrorContains(t, err, "does not accept the key")
		assert.Nil(t, rows)
	}
	refused.Response.Status = http.StatusForbidden
	_, _, _, err := fetchFrom(t, grok, mar18, eitherGrok(refused, spend))
	assert.ErrorContains(t, err, "Enterprise plan")

	limited, n := loadFixture(t, "grok-build/429.json"), 0
	answers := eitherGrok(usage, spend)
	rows, api, _, err := fetchFrom(t, grok, mar18, func(r *http.Request) fixture {
		if n++; n == 1 {
			return limited
		}
		b, _ := io.ReadAll(r.Body)
		assert.NotEmpty(t, b, "the body is sent again")
		return answers(r)
	})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Len(t, api.seen(), 3)
}

// What is not as expected is an error, and never no use.
func TestGrok_ChangedAnswer(t *testing.T) {
	usage, spend := grokFixtures(t)
	fails := func(what string, answers func(*http.Request) fixture) {
		t.Helper()
		rows, _, _, err := fetchFrom(t, grok, mar18, answers)
		assert.Error(t, err, what)
		assert.Nil(t, rows, what)
	}
	for _, c := range [][2]string{
		{`"data":`, `"rows":`}, {`"period":`, `"window":`}, {`"period":{"startDate":1710720000000`, `"period":{"startDate":1`}, {`"endDate":1710806400000`, `"endDate":1710892800000`},
		{`"day":"2024-03-18"`, `"day":"2024-03-17"`}, {`"day":`, `"on":`}, {`"userId":`, `"id":`}, {`"email":`, `"mail":`}, {`"subscriptionIncludedReqs":`, `"included":`},
		{`"usageBasedReqs":5`, `"usageBasedReqs":-5`}, {`"usageBasedReqs":5`, `"usageBasedReqs":null`}, {`"apiKeyReqs":0,`, ``},
	} {
		fails(c[1], eitherGrok(usage.with(t, c[0], c[1]), spend))
	}
	for _, c := range [][2]string{
		{`"teamMemberSpend":`, `"members":`}, {`"period":`, `"window":`}, {`"endDate":1710806400000`, `"endDate":1710892800000`}, {`"userId":`, `"id":`}, {`"email":`, `"mail":`},
		{`"spendCents":2450.125487`, `"spend":1`}, {`"spendCents":2450.125487`, `"spendCents":null`}, {`"spendCents":2450.125487`, `"spendCents":1e30`}, {`"totalPages":1`, `"totalPages":0`}, {`"totalPages":1`, `"pages":1`},
	} {
		fails(c[1], eitherGrok(usage, spend.with(t, c[0], c[1])))
	}
}

func TestGrok_KeyAndTest(t *testing.T) {
	assert.NoError(t, grok.CheckKey("crsr_"+strings.Repeat("0a", 32)))
	for _, key := range []string{"", testKey, "key_0123456789", "crsr_", "crsr_0123 4567", "crsr_012345678\n"} {
		assert.Error(t, grok.CheckKey(key), key)
	}
	usage, spend := grokFixtures(t)
	api := newVendorAPI(t, eitherGrok(usage, spend))
	require.NoError(t, grok.Test(context.Background(), &Account{Key: "k", URL: api.URL}, mar18))
	assert.Len(t, api.seen(), 2)
	bad := loadFixture(t, "grok-build/401.json")
	for _, answers := range []func(*http.Request) fixture{eitherGrok(bad, spend), eitherGrok(usage, bad)} {
		api = newVendorAPI(t, answers)
		assert.Error(t, grok.Test(context.Background(), &Account{Key: "k", URL: api.URL}, mar18))
	}
}
