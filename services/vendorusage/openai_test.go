package vendorusage

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

const openAIUserList = "/v1/organization/users"

var sep10 = time.Unix(1788998400, 0).UTC()

// fetchFrom reads a day with a vendor's Fetch, and returns the waits.
func fetchFrom(t testing.TB, v Vendor, day time.Time, answer func(r *http.Request) fixture) ([]models.VendorUsageDay, *vendorAPI, []time.Duration, error) {
	t.Helper()
	api := newVendorAPI(t, answer)
	var waits []time.Duration
	a := &Account{Key: "sk-admin-made-up", URL: api.URL, Config: map[string]string{workspaceField: "ws_123"}, wait: func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}}
	rows, err := v.Fetch(context.Background(), a, day)
	if err == nil {
		assert.NoError(t, check(rows))
	}
	return rows, api, waits, err
}

// byPath answers each path with a fixture.
func byPath(usage, costs, users fixture) func(r *http.Request) fixture {
	return func(r *http.Request) fixture {
		switch r.URL.Path {
		case openAIUsage:
			return usage
		case openAICosts:
			return costs
		}
		return users
	}
}

func openAIFixtures(t testing.TB) (usage, costs, users fixture) {
	return loadFixture(t, "openai-platform/usage-grouped-day.json"), loadFixture(t, "openai-platform/costs-grouped-day.json"), loadFixture(t, "openai-platform/users-page-2.json").with(t, "user-ExampleBen0000000000", "user-ExampleAna0000000000").with(t, "ben@example.com", " Ana@Example.com ")
}

func TestOpenAI_Day(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	rows, api, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs, users))
	require.NoError(t, err)
	got := byActor(rows)
	require.Len(t, got, 2)
	assert.Equal(t, models.VendorUsageDay{Product: "openai_api", ActorType: "user", Actor: "ana@example.com", Currency: "USD",
		Requests: ptr[int64](7), InputTokens: ptr[int64](650), CacheReadTokens: ptr[int64](300), CacheWriteTokens: ptr[int64](100), OutputTokens: ptr[int64](210),
		CostNanos: ptr[int64](42_500_000)}, got["user ana@example.com"], "two models and two line items")
	other := got["api_key key_ExampleKeyB00000"]
	require.NotNil(t, other.CostNanos, "a user who is not in the list")
	assert.EqualValues(t, 10_000, *other.CostNanos, "1e-05")
	require.Len(t, api.seen(), 3)
	sameRequest(t, usage, api.seen()[0])
	sameRequest(t, costs, api.seen()[1])
	assert.Equal(t, "Bearer sk-admin-made-up", api.seen()[0].Header.Get("Authorization"))
}

func TestOpenAI_Actors(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	empty := loadFixture(t, "openai-platform/usage-empty-day.json")
	const user, key = `"user_id":"user-ExampleOther00000000"`, `"api_key_id":"key_ExampleKeyB00000"`
	for want, change := range map[string][2]string{
		"user user-ExampleOther00000000": {user, `"api_key_id":null`},
		"api_key key_ExampleKeyB00000":   {`"user_id":null`, key},
		"unattributed ":                  {`"user_id":null`, `"api_key_id":null`},
	} {
		rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(usage.with(t, user, change[0]).with(t, key, change[1]), costs.with(t, user, change[0]).with(t, key, change[1]), users))
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Contains(t, byActor(rows), want)
	}
	long := strings.Repeat("a", 300) + "@example.com"
	rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs, users.with(t, " Ana@Example.com ", long)))
	require.NoError(t, err)
	for _, r := range rows {
		assert.LessOrEqual(t, len(r.Actor), 255)
	}
	// Only in one of the reports: what is not reported is not zero.
	rows, _, _, err = fetchFrom(t, openAIPlatform, dec1, byPath(empty, costs, users))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Nil(t, rows[0].Requests)
	assert.NotNil(t, rows[0].CostNanos)
	rows, _, _, err = fetchFrom(t, openAIPlatform, dec1, byPath(usage, empty, users))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Nil(t, rows[0].CostNanos)
}

func TestOpenAI_EmptyDay(t *testing.T) {
	empty := loadFixture(t, "openai-platform/usage-empty-day.json")
	rows, api, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(empty, empty, fixture{}))
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Len(t, api.seen(), 2, "nobody to look up")

	none := empty
	none.Response.Body = []byte(`{"object":"page","data":[],"has_more":false,"next_page":null}`)
	_, _, _, err = fetchFrom(t, openAIPlatform, dec1, byPath(empty, none, fixture{}))
	assert.ErrorContains(t, err, "the day is not in it")
}

func TestOpenAI_Paging(t *testing.T) {
	usage, costs, _ := openAIFixtures(t)
	more := usage.with(t, `"has_more":false,"next_page":null`, `"has_more":true,"next_page":"page_ExampleCursor2"`)
	second := usage.with(t, "gpt-example-a", "gpt-example-c").with(t, "gpt-example-b", "gpt-example-d")
	users, last := loadFixture(t, "openai-platform/users.json"), loadFixture(t, "openai-platform/users-page-2.json")
	answer := func(second fixture) func(r *http.Request) fixture {
		return func(r *http.Request) fixture {
			q := r.URL.Query()
			switch {
			case r.URL.Path == openAICosts:
				return costs
			case r.URL.Path == openAIUserList && q.Get("after") == "":
				return users
			case r.URL.Path == openAIUserList:
				sameRequest(t, last, r, "limit")
				return last
			case q.Get("page") == "":
				return more
			}
			assert.Equal(t, "page_ExampleCursor2", q.Get("page"))
			return second
		}
	}
	rows, api, _, err := fetchFrom(t, openAIPlatform, dec1, answer(second))
	require.NoError(t, err)
	assert.Len(t, api.seen(), 5)
	ana := byActor(rows)["user ana@example.com"]
	require.NotNil(t, ana.Requests)
	assert.EqualValues(t, 14, *ana.Requests, "both pages count")

	_, _, _, err = fetchFrom(t, openAIPlatform, dec1, answer(usage))
	assert.ErrorContains(t, err, "twice")
	_, _, _, err = fetchFrom(t, openAIPlatform, dec1, answer(second.with(t, `"has_more":false,"next_page":null`, `"has_more":true,"next_page":"page_ExampleCursor2"`)))
	assert.ErrorContains(t, err, "next_page came before")
	// The same page of users for ever.
	_, _, _, err = fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs, users))
	assert.ErrorContains(t, err, "last_id")
}

// A run reads the users once, also over several days.
func TestOpenAI_UsersOnce(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	api := newVendorAPI(t, byPath(usage, costs, users))
	a := &Account{Key: "k", URL: api.URL}
	for range 2 {
		_, err := openAIPlatform.Fetch(context.Background(), a, dec1)
		require.NoError(t, err)
	}
	assert.Len(t, api.seen(), 2+1+2)
}

func TestOpenAI_Errors(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	for name, want := range map[string]string{"401": "does not accept the key", "403-model-key": "Missing scopes: api.usage.read"} {
		f := loadFixture(t, "openai-platform/"+name+".json")
		for _, answers := range []func(*http.Request) fixture{byPath(f, costs, users), byPath(usage, f, users), byPath(usage, costs, f)} {
			rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, answers)
			assert.ErrorContains(t, err, want, name)
			assert.NotContains(t, err.Error(), "sk-admin")
			assert.Nil(t, rows)
		}
	}
	limited, n := loadFixture(t, "openai-platform/429.json"), 0
	answers := byPath(usage, costs, users)
	rows, _, waits, err := fetchFrom(t, openAIPlatform, dec1, func(r *http.Request) fixture {
		if n++; n == 1 {
			return limited
		}
		return answers(r)
	})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Contains(t, waits, 30*time.Second, "retry-after")
}

// What is not as expected is an error, and never no use.
func TestOpenAI_ChangedAnswer(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	type change struct{ old, new string }
	fails := func(c change, answers func(*http.Request) fixture) {
		t.Helper()
		rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, answers)
		assert.Error(t, err, "%s", c.new)
		assert.Nil(t, rows)
	}
	for _, c := range []change{
		{`"data":`, `"rows":`}, {`"results":`, `"rows":`}, {`"has_more":false`, `"has_more":"no"`}, {`"has_more":false`, `"has_more":true`}, {`"has_more":false,`, ``}, {`"next_page":null`, `"cursor":null`},
		{`"next_page":null`, `"next_page":"a"`}, {`"start_time":1796083200`, `"start_time":1796169600`}, {`"end_time":1796169600`, `"end_time":1796256000`}, {`"user_id":`, `"uid":`}, {`"api_key_id":`, `"key":`},
	} {
		fails(c, byPath(usage.with(t, c.old, c.new), costs, users))
		fails(c, byPath(usage, costs.with(t, c.old, c.new), users))
	}
	for _, c := range []change{
		{`"model":`, `"model_name":`}, {`"num_model_requests":`, `"requests":`}, {`"num_model_requests":5`, `"num_model_requests":null`}, {`"num_model_requests":5`, `"num_model_requests":-5`},
		{`"input_tokens":`, `"tokens":`}, {`"input_tokens":1000`, `"input_tokens":1001`}, {`"input_uncached_tokens":`, `"uncached":`}, {`"input_cached_tokens":`, `"cached":`},
		{`"input_cache_write_tokens":`, `"written":`}, {`"output_tokens":`, `"tokens_out":`}, {`"output_tokens":200`, `"output_tokens":1.5`},
	} {
		fails(c, byPath(usage.with(t, c.old, c.new), costs, users))
	}
	for _, c := range []change{
		{`"amount":`, `"cost":`}, {`"value":0.03,"currency":"usd"`, `"value":0.03,"currency":"eur"`}, {`"value":0.03,"currency":"usd"`, `"value":0.03`}, {`"value":0.03`, `"value":null`}, {`"value":0.03`, `"value":"a"`},
		{`"value":0.03`, `"value":1e12`}, {`"value":0.03`, `"value":1e10`}, {`"value":0.03`, `"value":1e999999999`}, {`"line_item":`, `"item":`},
	} {
		fails(c, byPath(usage, costs.with(t, c.old, c.new), users))
	}
	for _, c := range []change{{`"data":`, `"users":`}, {`"id":"user-`, `"uid":"user-`}, {`"email":`, `"mail":`}, {`"has_more":false`, `"has_more":true`}, {`"has_more":false`, `"more":false`}} {
		body := users
		if c.new == `"has_more":true` {
			body = users.with(t, `"last_id":"user-ExampleAna0000000000"`, `"last_id":null`)
		}
		fails(c, byPath(usage, costs, body.with(t, c.old, c.new)))
	}
	for value, want := range map[string]int64{`1e-999999999`: 12_500_000, `"0.03"`: 42_500_000, `-0.01`: 2_500_000} {
		rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs.with(t, `"amount":{"value":0.03`, `"amount":{"value":`+value), users))
		if assert.NoError(t, err, value) {
			assert.EqualValues(t, want, *byActor(rows)["user ana@example.com"].CostNanos, value)
		}
	}
}

// OpenAI splits the costs by more than it is asked to. Rows that differ in anything
// are added up, and a row that is there twice stops the day.
func TestOpenAI_RowsOfOneItem(t *testing.T) {
	usage, costs, users := openAIFixtures(t)
	const item = `"line_item":"gpt-example-a, output_tokens"`
	costs = costs.with(t, item, `"line_item":"gpt-example-a, input_tokens"`)
	rows, _, _, err := fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs, users))
	require.NoError(t, err)
	assert.EqualValues(t, 42_500_000, *byActor(rows)["user ana@example.com"].CostNanos)

	var body struct {
		Data []struct {
			Results []json.RawMessage `json:"results"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(costs.Response.Body, &body))
	row := string(body.Data[0].Results[0])
	_, _, _, err = fetchFrom(t, openAIPlatform, dec1, byPath(usage, costs.with(t, row, row+","+row), users))
	assert.ErrorContains(t, err, "twice")
}

func TestOpenAI_KeyAndTest(t *testing.T) {
	assert.NoError(t, openAIPlatform.CheckKey("sk-admin-made_up"))
	for _, key := range []string{"", "x", testKey, "sk-admin x", "sk-admin-x\n"} {
		assert.Error(t, openAIPlatform.CheckKey(key), key)
	}
	usage, costs, users := openAIFixtures(t)
	bad := loadFixture(t, "openai-platform/403-model-key.json")
	test := func(answers func(*http.Request) fixture) (int, error) {
		api := newVendorAPI(t, answers)
		err := openAIPlatform.Test(context.Background(), &Account{Key: "k", URL: api.URL}, dec1)
		return len(api.seen()), err
	}
	n, err := test(byPath(usage, costs, loadFixture(t, "openai-platform/users.json")))
	require.NoError(t, err)
	assert.Equal(t, 3, n, "one page of each")
	for _, answers := range []func(*http.Request) fixture{byPath(bad, costs, users), byPath(usage, bad, users), byPath(usage, costs, bad)} {
		_, err = test(answers)
		assert.Error(t, err)
	}
}

func noWait(context.Context, time.Duration) error { return nil }

func one(f fixture) func(*http.Request) fixture { return func(*http.Request) fixture { return f } }

func TestChatGPT_Day(t *testing.T) {
	day := loadFixture(t, "chatgpt-codex/usage-day.json")
	rows, api, _, err := fetchFrom(t, chatGPT, sep10, one(day))
	require.NoError(t, err)
	assert.ElementsMatch(t, []models.VendorUsageDay{
		{Product: "codex", ActorType: "user", Actor: "ana@example.com", Currency: "credits", Requests: ptr[int64](5), CostNanos: ptr[int64](1_500_000_000)},
		{Product: "codex", ActorType: "user", Actor: "user-example-2", Currency: "credits", Requests: ptr[int64](1), CostNanos: ptr[int64](500_000_000)},
	}, rows, "only Codex")
	require.Len(t, api.seen(), 1)
	sameRequest(t, day, api.seen()[0], "limit")

	// Two clients of Codex, and a part that is paid in USD.
	const other = `"client_id":"EXAMPLE_OTHER_CLIENT","chats":1,"messages":2,"credits":0.5,"cost_usd":null`
	rows, _, _, err = fetchFrom(t, chatGPT, sep10, one(day.with(t, other, `"client_id":"CODEX_EXAMPLE","messages":2,"credits":null,"cost_usd":0.25`)))
	require.NoError(t, err)
	assert.Contains(t, rows, models.VendorUsageDay{Product: "codex", ActorType: "user", Actor: "ana@example.com", Currency: "credits", Requests: ptr[int64](7), CostNanos: ptr[int64](1_500_000_000)})
	assert.Contains(t, rows, models.VendorUsageDay{Product: "codex", ActorType: "user", Actor: "ana@example.com", Currency: "USD", CostNanos: ptr[int64](250_000_000)}, "the messages count once")

	// No Codex, and Codex without a cost.
	rows, _, _, err = fetchFrom(t, chatGPT, sep10, one(day.with(t, "CODEX_CLI", "EXAMPLE_CLI")))
	require.NoError(t, err)
	assert.Empty(t, rows)
	rows, _, _, err = fetchFrom(t, chatGPT, sep10, one(day.with(t, `"messages":5,"credits":1.5`, `"messages":5,"credits":null`)))
	require.NoError(t, err)
	assert.Contains(t, rows, models.VendorUsageDay{Product: "codex", ActorType: "user", Actor: "ana@example.com", Currency: "credits", Requests: ptr[int64](5)})

	rows, _, _, err = fetchFrom(t, chatGPT, sep10, one(loadFixture(t, "chatgpt-codex/usage-empty-day.json")))
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestChatGPT_Paging(t *testing.T) {
	first, second := loadFixture(t, "chatgpt-codex/usage-page-1.json"), loadFixture(t, "chatgpt-codex/usage-page-2.json")
	answer := func(second fixture) func(r *http.Request) fixture {
		return func(r *http.Request) fixture {
			if r.URL.Query().Get("page") == "" {
				return first
			}
			sameRequest(t, second, r, "limit")
			return second
		}
	}
	rows, _, _, err := fetchFrom(t, chatGPT, sep10, answer(second))
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	_, _, _, err = fetchFrom(t, chatGPT, sep10, answer(second.with(t, "user-example-2", "user-example-1")))
	assert.ErrorContains(t, err, "twice")
	_, _, _, err = fetchFrom(t, chatGPT, sep10, answer(second.with(t, `"email":null`, `"email":"Ana@example.com"`)))
	assert.ErrorContains(t, err, "same email")
}

func TestChatGPT_ErrorsAndChangedAnswer(t *testing.T) {
	_, api, _, err := fetchFrom(t, chatGPT, sep10, one(loadFixture(t, "chatgpt-codex/401.json")))
	assert.ErrorContains(t, err, "does not accept the key")
	assert.Len(t, api.seen(), 1)
	_, api, _, err = fetchFrom(t, chatGPT, sep10, one(loadFixture(t, "chatgpt-codex/429.json")))
	assert.ErrorContains(t, err, "429")
	assert.Len(t, api.seen(), maxAttempts)

	day := loadFixture(t, "chatgpt-codex/usage-day.json")
	for _, c := range [][2]string{
		{`"data":`, `"rows":`}, {`"has_more":false`, `"has_more":true`}, {`"start_time":1788998400`, `"start_time":1`}, {`"end_time":`, `"end":`}, {`"user_id":`, `"uid":`}, {`"user_id":"user-example-1"`, `"user_id":""`},
		{`"actor":`, `"person":`}, {`"email":`, `"mail":`}, {`"clients":`, `"apps":`}, {`"client_id":`, `"id":`}, {`"messages":5`, `"messages":-5`}, {`"messages":5,`, ``},
		{`EXAMPLE_OTHER_CLIENT`, `CODEX_CLI`}, {`"credits":1.5,`, ``}, {`"credits":1.5`, `"credits":"x"`}, {`"credits":1.5,"cost_usd":null`, `"credits":1.5`},
	} {
		rows, _, _, err := fetchFrom(t, chatGPT, sep10, one(day.with(t, c[0], c[1])))
		assert.Error(t, err, c[1])
		assert.Nil(t, rows)
	}
}

func TestChatGPT_KeyConfigAndTest(t *testing.T) {
	assert.NoError(t, chatGPT.CheckKey("made-up-key"))
	for _, key := range []string{"", "short", testKey, "made up key", "made-up-key\n"} {
		assert.Error(t, chatGPT.CheckKey(key), key)
	}
	set := func(id string) error {
		return chatGPT.apply(&models.VendorConnector{}, Input{Config: map[string]string{workspaceField: id}})
	}
	for _, id := range []string{"ws_123", "0a1b2c3d-0a1b-4c3d-8e9f-0a1b2c3d4e5f"} {
		assert.NoError(t, set(id), id)
	}
	for _, id := range []string{"", "..", "a/b", "a b", "sk-admin-x", strings.Repeat("a", 65)} {
		assert.ErrorIs(t, set(id), ErrInvalid, id)
	}
	api := newVendorAPI(t, one(loadFixture(t, "chatgpt-codex/usage-page-1.json")))
	require.NoError(t, chatGPT.Test(context.Background(), &Account{Key: "k", URL: api.URL, Config: map[string]string{workspaceField: "ws_123"}}, sep10))
	require.Len(t, api.seen(), 1)
	assert.Equal(t, "1", api.seen()[0].URL.Query().Get("limit"))
	assert.Contains(t, api.seen()[0].URL.Path, "/ws_123/")
	for name, want := range map[string]string{"401": "does not accept the key", "403-model-key": "may not read this"} {
		api := newVendorAPI(t, one(loadFixture(t, "openai-platform/"+name+".json")))
		err := chatGPT.Test(context.Background(), &Account{Key: "k", URL: api.URL, Config: map[string]string{workspaceField: "ws_123"}}, sep10)
		assert.ErrorContains(t, err, want)
	}
}
