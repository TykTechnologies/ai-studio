package vendorusage

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

const (
	costReport  = "/v1/organizations/analytics/cost"
	usageReport = "/v1/organizations/analytics/usage"
	testKey     = "sk-ant-usr01-made-up-key"
)

var dec1 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// fetchDay reads dec1 from an API with these answers, and returns the waits.
func fetchDay(t testing.TB, answer func(r *http.Request) fixture) ([]models.VendorUsageDay, *vendorAPI, []time.Duration, error) {
	t.Helper()
	api := newVendorAPI(t, answer)
	var waits []time.Duration
	a := &Account{Key: testKey, URL: api.URL, wait: func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}}
	rows, err := anthropic.Fetch(context.Background(), a, dec1)
	return rows, api, waits, err
}

func reports(t testing.TB) (cost, usage fixture) {
	return loadFixture(t, "anthropic/analytics-cost-day.json"), loadFixture(t, "anthropic/analytics-usage-day.json")
}

func either(cost, usage fixture) func(r *http.Request) fixture {
	return func(r *http.Request) fixture {
		if r.URL.Path == costReport {
			return cost
		}
		return usage
	}
}

func byActor(rows []models.VendorUsageDay) map[string]models.VendorUsageDay {
	out := map[string]models.VendorUsageDay{}
	for _, r := range rows {
		out[r.ActorType+" "+r.Actor] = r
	}
	return out
}

func TestAnthropic_Day(t *testing.T) {
	cost, usage := reports(t)
	rows, api, _, err := fetchDay(t, either(cost, usage))
	require.NoError(t, err)
	got := byActor(rows)
	require.Len(t, got, len(rows))
	ana := got["user ana@example.com"]
	assert.Equal(t, "claude_code", ana.Product)
	assert.Equal(t, "USD", ana.Currency)
	require.NotNil(t, ana.CostNanos)
	assert.EqualValues(t, 1_234_500_000, *ana.CostNanos, "123.45 cents")
	key := got["api_key apikey_01ExampleKey0000000000000"]
	require.NotNil(t, key.CostNanos)
	assert.EqualValues(t, 670_000_000, *key.CostNanos)
	for _, r := range rows {
		for name, n := range map[string]*int64{"requests": r.Requests, "input": r.InputTokens, "output": r.OutputTokens, "cache read": r.CacheReadTokens, "cache write": r.CacheWriteTokens} {
			assert.NotNil(t, n, "%s of %s", name, r.Actor)
		}
	}
	for _, r := range api.seen() {
		f := usage
		if r.URL.Path == costReport {
			f = cost
		}
		sameRequest(t, f, r, "limit")
		assert.Equal(t, testKey, r.Header.Get("x-api-key"))
	}
	assert.Len(t, api.seen(), 2)
}

func TestAnthropic_Paging(t *testing.T) {
	empty := loadFixture(t, "anthropic/analytics-empty-day.json")
	first, second := loadFixture(t, "anthropic/analytics-page-1.json"), loadFixture(t, "anthropic/analytics-page-2.json")
	rows, api, _, err := fetchDay(t, func(r *http.Request) fixture {
		switch {
		case r.URL.Path == costReport:
			return empty
		case r.URL.Query().Get("page") == "":
			return first
		}
		sameRequest(t, second, r, "limit")
		return second
	})
	require.NoError(t, err)
	assert.Len(t, api.seen(), 3)
	ana := byActor(rows)["user ana@example.com"]
	require.NotNil(t, ana.InputTokens)
	assert.Nil(t, ana.CostNanos, "a cost that is not reported is not zero")
	var requests int64
	for _, r := range rows {
		requests += *r.Requests
	}
	assert.EqualValues(t, 12+34, requests, "both pages count")

	// The same page for ever, or an end that is not said.
	var none fixture
	none.Response.Status = http.StatusOK
	none.Response.Body = []byte(`{"data":[],"has_more":true,"next_page":"a","data_refreshed_at":"2026-12-02T08:00:00Z"}`)
	for _, broken := range []fixture{none, first.with(t, `"next_page":"page_ExampleCursor2"`, `"next_page":null`)} {
		_, _, _, err = fetchDay(t, either(empty, broken))
		assert.ErrorContains(t, err, "next_page")
	}
}

func TestAnthropic_EmptyDay(t *testing.T) {
	empty := loadFixture(t, "anthropic/analytics-empty-day.json")
	rows, _, _, err := fetchDay(t, either(empty, empty))
	require.NoError(t, err)
	assert.Empty(t, rows)

	early := empty.with(t, `"data_refreshed_at":"2026-12-02T08:00:00Z"`, `"data_refreshed_at":"2026-12-01T23:00:00Z"`)
	_, _, _, err = fetchDay(t, either(empty, early))
	assert.ErrorIs(t, err, ErrNotReady, "a part of the day is not the day")
	none := empty.with(t, `"data_refreshed_at":"2026-12-02T08:00:00Z"`, `"data_refreshed_at":null`)
	_, _, _, err = fetchDay(t, either(none, empty))
	assert.ErrorIs(t, err, ErrNoData, "unknown, not unused")
}

func TestAnthropic_Errors(t *testing.T) {
	for name, want := range map[string]string{
		"401-invalid-key":         "does not accept the key",
		"401-model-key":           "Admin API key or an organization-scoped API key",
		"401-missing-beta-header": "beta version",
		"400-cursor":              "page cursor does not match",
	} {
		f := loadFixture(t, "anthropic/"+name+".json")
		_, api, _, err := fetchDay(t, either(f, f))
		assert.ErrorContains(t, err, want, name)
		assert.Len(t, api.seen(), 1, "%s: not tried again", name)
	}
	refused := loadFixture(t, "anthropic/401-invalid-key.json").with(t, "API key is invalid.", "No "+testKey+" for ana@example.com sk-other-0123456789 "+strings.Repeat("x", 5000))
	refused.Response.Status = http.StatusForbidden
	_, _, _, err := fetchDay(t, either(refused, refused))
	require.Error(t, err)
	for _, secret := range []string{testKey, "sk-other", "ana@example.com"} {
		assert.NotContains(t, err.Error(), secret)
	}
	assert.Less(t, len(err.Error()), 500)
}

func TestAnthropic_RateLimit(t *testing.T) {
	cost, usage := reports(t)
	limited := loadFixture(t, "anthropic/429.json")
	n := 0
	answers := either(cost, usage)
	rows, _, waits, err := fetchDay(t, func(r *http.Request) fixture {
		if n++; n == 1 {
			return limited
		}
		return answers(r)
	})
	require.NoError(t, err)
	assert.NotEmpty(t, rows)
	assert.Contains(t, waits, 30*time.Second, "retry-after")

	_, api, _, err := fetchDay(t, either(limited, limited))
	assert.ErrorContains(t, err, "429")
	assert.Len(t, api.seen(), maxAttempts)
	limited.Response.Headers = map[string]string{"retry-after": "7200"}
	_, api, _, err = fetchDay(t, either(limited, limited))
	assert.ErrorContains(t, err, "429")
	assert.Len(t, api.seen(), 1, "a long wait is for the next run")
}

func TestAnthropic_Actors(t *testing.T) {
	cost, usage := reports(t)
	const ana = `{"type":"user_actor","user_id":"user_01ExampleAna000000000000","email_address":"ana@example.com","name":"Ana Example","deleted":false}`
	for actor, want := range map[string]string{
		`null`: "unattributed ",
		`{"type":"user_actor","user_id":"user_1","email_address":" Ana@Example.COM ","name":null,"deleted":false}`: "user ana@example.com",
		`{"type":"user_actor","user_id":"user_1","email_address":null,"name":"Deleted User","deleted":true}`:       "user user_1",
		`{"type":"service_account_actor","service_account_id":"svac_1"}`:                                           "service_account svac_1",
		`{"type":"federated_actor","provider":{"type":"aws"},"subject":"arn:aws:iam::1:role/a"}`:                   "federated aws:arn:aws:iam::1:role/a",
		`{"type":"federated_actor","provider":{"type":"oidc"},"subject":null}`:                                     "federated oidc",
	} {
		rows, _, _, err := fetchDay(t, either(cost.with(t, ana, actor), usage.with(t, ana, actor)))
		if assert.NoError(t, err, actor) {
			assert.Contains(t, byActor(rows), want)
		}
	}
}

// What is not as expected is an error, and never no use.
func TestAnthropic_ChangedAnswer(t *testing.T) {
	cost, usage := reports(t)
	type change struct{ old, new string }
	for _, c := range []change{
		{`"data":`, `"rows":`}, {`"has_more":false`, `"has_more":"no"`}, {`"has_more":false`, `"more":false`}, {`"data_refreshed_at"`, `"refreshed_at"`},
		{`"actor":`, `"identity":`}, {`"type":"user_actor"`, `"type":"person"`}, {`"type":"user_actor",`, ``}, {`"user_id"`, `"uid"`}, {`"email_address"`, `"email"`},
		{`"api_key_id":"apikey_01ExampleKey0000000000000"`, `"key":"a"`}, {`"group":`, `"dimensions":`},
		{`"starting_at":"2026-12-01T00:00:00Z"`, `"starting_at":"2026-12-02T00:00:00Z"`}, {`"ending_at":"2026-12-02T00:00:00Z"`, `"ending_at":"2026-12-03T00:00:00Z"`},
		{`"starting_at":"2026-12-01T00:00:00Z"`, `"starting_at":1`},
	} {
		for name, answers := range map[string]func(*http.Request) fixture{"cost": either(cost.with(t, c.old, c.new), usage), "usage": either(cost, usage.with(t, c.old, c.new))} {
			rows, _, _, err := fetchDay(t, answers)
			assert.Error(t, err, "%s: %s", name, c.new)
			assert.Nil(t, rows)
		}
	}
	for _, c := range []change{
		{`"cost":`, `"price":`}, {`"currency":"USD"`, `"currency":"EUR"`}, {`"currency":"USD"`, `"currency":null`}, {`"currency":"USD",`, ``}, {`"amount":"123.450000"`, `"amount":123.45`}, {`"amount":"123.450000"`, `"amount":"1,5"`},
		{`"amount":"123.450000"`, `"amount":null`}, {`"amount":"123.450000"`, `"value":"1"`}, {`"amount":"123.450000"`, `"amount":"1e30"`}, {`"amount":"123.450000"`, `"amount":""`},
	} {
		_, _, _, err := fetchDay(t, either(cost.with(t, c.old, c.new), usage))
		assert.Error(t, err, c.new)
	}
	for _, c := range []change{
		{`"usage":`, `"tokens":`}, {`"output_tokens":`, `"tokens_out":`}, {`"uncached_input_tokens":`, `"input_tokens":`}, {`"cache_read_input_tokens":`, `"cache_read":`},
		{`"ephemeral_5m_input_tokens":`, `"ephemeral_10m_input_tokens":`}, {`"cache_creation":`, `"cache_write":`}, {`"requests":`, `"calls":`},
		{`"output_tokens":`, `"output_tokens":-`}, {`"output_tokens":`, `"output_tokens":1`}, {`"ephemeral_5m_input_tokens":`, `"ephemeral_24h_input_tokens":7,"total_tokens":1,"ephemeral_5m_input_tokens":1`},
	} {
		_, _, _, err := fetchDay(t, either(cost, usage.with(t, c.old, c.new)))
		assert.Error(t, err, c.new)
	}
	broken := cost
	broken.Response.Body = nil
	for _, text := range []string{"<html>", "[]", "null", "{}", ""} {
		broken.Response.BodyText = text
		_, _, _, err := fetchDay(t, either(broken, usage))
		assert.Error(t, err, text)
	}
	// New fields are no reason to stop.
	rows, _, _, err := fetchDay(t, either(cost.with(t, `"has_more":`, `"new":{"a":1},"has_more":`), usage))
	assert.NoError(t, err)
	assert.NotEmpty(t, rows)
}

func TestAnthropic_TwiceTheSame(t *testing.T) {
	first := loadFixture(t, "anthropic/analytics-page-1.json")
	again := first.with(t, `"has_more":true`, `"has_more":false`).with(t, `"next_page":"page_ExampleCursor2"`, `"next_page":null`)
	_, _, _, err := fetchDay(t, func(r *http.Request) fixture {
		if r.URL.Path == costReport {
			return loadFixture(t, "anthropic/analytics-empty-day.json")
		}
		if r.URL.Query().Get("page") == "" {
			return first
		}
		return again
	})
	assert.ErrorContains(t, err, "twice")
}

func TestAnthropic_Key(t *testing.T) {
	for _, key := range []string{testKey, "sk-ant-admin01-x", "sk-ant-api01-x"} {
		assert.NoError(t, anthropic.CheckKey(key))
	}
	for _, key := range []string{"sk-proj-x", "x", "sk-ant-usr01 x", "sk-ant-usr01-x\n"} {
		assert.Error(t, anthropic.CheckKey(key), key)
	}
}

func TestAnthropic_Test(t *testing.T) {
	cost, usage := reports(t)
	api := newVendorAPI(t, either(cost, usage))
	require.NoError(t, anthropic.Test(context.Background(), &Account{Key: testKey, URL: api.URL}, dec1))
	require.Len(t, api.seen(), 2)
	for _, r := range api.seen() {
		assert.Equal(t, "1", r.URL.Query().Get("limit"))
	}
	bad := loadFixture(t, "anthropic/401-invalid-key.json")
	api = newVendorAPI(t, either(bad, usage))
	assert.Error(t, anthropic.Test(context.Background(), &Account{Key: testKey, URL: api.URL}, dec1))
}
