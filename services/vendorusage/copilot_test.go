package vendorusage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

const copilotFilePath = "/example/users-1-day.json"

// gitHub answers for links and files. The links lead to the same server, since
// the recorded host is not there.
func gitHub(t testing.TB, links, file func(n int) fixture) (func(*http.Request) fixture, *[2]int) {
	n := &[2]int{}
	return func(r *http.Request) fixture {
		if r.URL.Path == copilotFilePath {
			n[1]++
			assert.Empty(t, r.Header.Get("Authorization"), "the token goes to the API only")
			assert.Equal(t, "EXAMPLE", r.URL.Query().Get("sig"))
			return file(n[1])
		}
		n[0]++
		f := links(n[0])
		if f.Response.Status != http.StatusOK {
			return f
		}
		return f.with(t, "https://copilot-reports.github.com", "http://"+r.Host)
	}, n
}

func always(f fixture) func(int) fixture { return func(int) fixture { return f } }

func copilotFixtures(t testing.TB) (links, file fixture) {
	return loadFixture(t, "github-copilot/users-1-day.json"), loadFixture(t, "github-copilot/users-1-day-report.json")
}

func fetchGitHub(t testing.TB, links, file func(int) fixture) ([]models.VendorUsageDay, *vendorAPI, *[2]int, error) {
	t.Helper()
	answer, n := gitHub(t, links, file)
	api := newVendorAPI(t, answer)
	a := &Account{Key: "github_pat_made_up", URL: api.URL, Config: map[string]string{organizationField: "example-org"}, wait: noWait}
	rows, err := copilot.Fetch(context.Background(), a, dec1)
	if err == nil {
		assert.NoError(t, check(rows))
	}
	return rows, api, n, err
}

func TestCopilot_Day(t *testing.T) {
	links, file := copilotFixtures(t)
	rows, api, _, err := fetchGitHub(t, always(links), always(file))
	require.NoError(t, err)
	assert.Equal(t, []models.VendorUsageDay{
		{Product: "copilot", ActorType: "user", Actor: "octo-ana#2000001", Currency: "credits", CostNanos: ptr[int64](1_500_000_000)},
		{Product: "copilot_code_review", ActorType: "user", Actor: "octo-ben#2000002", Currency: "credits", CostNanos: ptr[int64](0)},
	}, rows, "what GitHub did not count is not zero")
	require.Len(t, api.seen(), 2)
	sameRequest(t, links, api.seen()[0])

	// The published example has use by client.
	published := loadFixture(t, "github-copilot/users-1-day-report-published.json").with(t, `"day":"2026-10-19"`, `"day":"2026-12-01"`)
	published.Response.BodyText, published.Response.Body = strings.Trim(string(published.Response.Body), "[]"), nil
	rows, _, _, err = fetchGitHub(t, always(links), always(published))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 12_500_000_000, *rows[0].CostNanos)
	assert.Equal(t, "login1#1", rows[0].Actor)
	require.NotNil(t, rows[0].Requests)
	assert.EqualValues(t, 5, *rows[0].Requests, "of all clients")
	assert.EqualValues(t, 3900, *rows[0].InputTokens)
	assert.EqualValues(t, 1200, *rows[0].OutputTokens)
}

// GitHub can say that someone used a feature, without any amount.
func TestCopilot_FeaturesOnly(t *testing.T) {
	links, file := copilotFixtures(t)
	_, ben, _ := strings.Cut(file.Response.BodyText, "\n")
	ben = strings.Replace(ben, `"used_copilot_code_review_active":true`, `"used_copilot_code_review_active":false`, 1)
	fetch := func(changes ...string) ([]string, error) {
		f := file
		f.Response.BodyText = strings.NewReplacer(changes...).Replace(ben)
		if len(changes) > 0 {
			require.NotEqual(t, ben, f.Response.BodyText)
		}
		rows, _, _, err := fetchGitHub(t, always(links), always(f))
		var products []string
		for _, r := range rows {
			assert.Equal(t, "octo-ben#2000002", r.Actor)
			assert.Zero(t, *r.CostNanos)
			assert.Nil(t, r.Requests)
			assert.Nil(t, r.InputTokens)
			products = append(products, r.Product)
		}
		return products, err
	}
	for flag, want := range map[string][]string{
		"used_agent": {"copilot_agent"}, "used_chat": {"copilot_chat"}, "used_cli": {"copilot_cli"},
		"used_copilot_app": {"copilot_app"}, "used_local_byok": {"copilot_byok"},
		"used_copilot_coding_agent": {"copilot_cloud_agent"}, "used_copilot_cloud_agent": {"copilot_cloud_agent"},
		"used_copilot_code_review_active":  {"copilot_code_review"},
		"used_copilot_code_review_passive": nil, // Copilot was assigned, the user did nothing
	} {
		products, err := fetch(`"`+flag+`":false`, `"`+flag+`":true`)
		require.NoError(t, err, flag)
		assert.Equal(t, want, products, flag)
	}
	// GitHub leaves this one out for most users.
	for flag, want := range map[string][]string{"true": {"copilot_vscode_agents"}, "false": nil, "null": nil} {
		products, err := fetch(`"used_agent":false`, `"used_agent":false,"used_vscode_agent":`+flag)
		require.NoError(t, err)
		assert.Equal(t, want, products, flag)
	}
	products, err := fetch()
	require.NoError(t, err)
	assert.Empty(t, products, "a user without use")
	products, err = fetch(`"used_chat":false`, `"used_chat":true`, `"used_copilot_coding_agent":false`, `"used_copilot_coding_agent":true`, `"used_copilot_cloud_agent":false`, `"used_copilot_cloud_agent":true`)
	require.NoError(t, err)
	assert.Equal(t, []string{"copilot_chat", "copilot_cloud_agent"}, products, "each once")

	products, err = fetch(`"used_local_byok":false`, `"used_local_byok":null`, `"used_copilot_code_review_active":false`, `"used_copilot_code_review_active":null`)
	require.NoError(t, err)
	assert.Empty(t, products, "null is no signal")
	for _, c := range [][2]string{{`"used_chat":false`, `"chat":false`}, {`"used_chat":false`, `"used_chat":null`}, {`"used_cli":false`, `"used_cli":"no"`}, {`"used_local_byok":false`, `"byok":false`}} {
		_, err := fetch(c[0], c[1])
		assert.Error(t, err, c[1])
	}
}

// GitHub has two names for the cloud agent, and can drop the earlier one.
func TestCopilot_CloudAgentNames(t *testing.T) {
	links, file := copilotFixtures(t)
	_, ben, _ := strings.Cut(file.Response.BodyText, "\n")
	const coding, cloud = `"used_copilot_coding_agent":false,`, `"used_copilot_cloud_agent":false,`
	ben = strings.Replace(ben, `"used_copilot_code_review_active":true`, `"used_copilot_code_review_active":false`, 1)
	require.Equal(t, 1, strings.Count(ben, coding))
	require.Equal(t, 1, strings.Count(ben, cloud))
	for name, c := range map[string]struct {
		coding, cloud string
		used          bool
		err           string
	}{
		"only the earlier, used":     {coding: `"used_copilot_coding_agent":true,`, used: true},
		"only the earlier, not used": {coding: coding},
		"only the new, used":         {cloud: `"used_copilot_cloud_agent":true,`, used: true},
		"only the new, not used":     {cloud: cloud},
		"both, used":                 {coding: `"used_copilot_coding_agent":true,`, cloud: `"used_copilot_cloud_agent":true,`, used: true},
		"neither":                    {err: "used_copilot_cloud_agent is missing"},
		"the new of another type":    {coding: `"used_copilot_coding_agent":true,`, cloud: `"used_copilot_cloud_agent":"yes",`, err: "used_copilot_cloud_agent has another type"},
		"the new null":               {coding: `"used_copilot_coding_agent":true,`, cloud: `"used_copilot_cloud_agent":null,`, err: "used_copilot_cloud_agent is null"},
		"the earlier null":           {coding: `"used_copilot_coding_agent":null,`, cloud: cloud, err: "used_copilot_coding_agent is null"},
	} {
		t.Run(name, func(t *testing.T) {
			f := file
			f.Response.BodyText = strings.NewReplacer(coding, c.coding, cloud, c.cloud).Replace(ben)
			rows, _, _, err := fetchGitHub(t, always(links), always(f))
			if c.err != "" {
				require.ErrorContains(t, err, c.err)
				return
			}
			require.NoError(t, err)
			if !c.used {
				assert.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			assert.Equal(t, "copilot_cloud_agent", rows[0].Product)
		})
	}
}

func TestCopilot_EmptyDay(t *testing.T) {
	rows, _, n, err := fetchGitHub(t, always(loadFixture(t, "github-copilot/users-1-day-empty.json")), nil)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Equal(t, 1, n[0])
	assert.EqualValues(t, 48, copilot.Delay.Hours(), "until then it can be a day that is not ready")
}

func TestCopilot_SeveralFiles(t *testing.T) {
	links, file := copilotFixtures(t)
	const link = `"https://copilot-reports.github.com/example/users-1-day.json?se=2026-12-02T10%3A00%3A00Z&sig=EXAMPLE"`
	two := links.with(t, link, link+","+link)
	other := file
	other.Response.BodyText = strings.NewReplacer("2000001", "2000003", "2000002", "2000004", "octo-", "cat-").Replace(file.Response.BodyText)
	rows, _, _, err := fetchGitHub(t, always(two), func(n int) fixture {
		if n == 1 {
			return file
		}
		return other
	})
	require.NoError(t, err)
	assert.Len(t, rows, 4)
	_, _, _, err = fetchGitHub(t, always(two), always(file))
	assert.ErrorContains(t, err, "twice")
}

func TestCopilot_ExpiredLink(t *testing.T) {
	links, file := copilotFixtures(t)
	refused := loadFixture(t, "github-copilot/report-link-refused.json")
	rows, _, n, err := fetchGitHub(t, always(links), func(n int) fixture {
		if n == 1 {
			return refused
		}
		return file
	})
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Equal(t, [2]int{2, 2}, *n, "with a new link")

	// The first answer had a report, so this is not a day without use.
	_, _, _, err = fetchGitHub(t, func(n int) fixture {
		if n == 1 {
			return links
		}
		return loadFixture(t, "github-copilot/users-1-day-empty.json")
	}, always(refused))
	require.ErrorContains(t, err, "not as expected")

	_, _, n, err = fetchGitHub(t, always(links), always(refused))
	require.ErrorContains(t, err, "could not be downloaded")
	assert.Equal(t, [2]int{2, 2}, *n, "once")
	for _, secret := range []string{"sig", "EXAMPLE", copilotFilePath} {
		assert.NotContains(t, err.Error(), secret, "a link gives access")
	}
}

func TestCopilot_Links(t *testing.T) {
	links, _ := copilotFixtures(t)
	var asked bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer other.Close()
	a := &Account{Key: "k", URL: "https://api.github.com", wait: noWait}
	for _, link := range []string{other.URL + "/x", "ftp://example.com/x", "/x", "https://a:b@example.com/x", "%", "file:///etc/passwd"} {
		_, err := copilotFile(context.Background(), a, link)
		require.Error(t, err, link)
		assert.NotContains(t, err.Error(), link)
	}
	assert.False(t, asked, "not without encryption")
	for _, c := range [][2]string{{`"download_links":`, `"links":`}, {`"report_day":"2026-12-01"`, `"report_day":"2026-12-02"`}, {`"report_day":`, `"day":`}} {
		_, _, _, err := fetchGitHub(t, always(links.with(t, c[0], c[1])), nil)
		assert.Error(t, err, c[1])
	}
	none := links
	none.Response.Body = []byte(`{"download_links":[],"report_day":"2026-12-01"}`)
	f := func(*http.Request) fixture { return none }
	api := newVendorAPI(t, f)
	_, err := copilotLinks(context.Background(), &Account{Key: "k", URL: api.URL, Config: map[string]string{organizationField: "o"}}, dec1)
	assert.ErrorContains(t, err, "download_links")
}

func TestCopilot_Errors(t *testing.T) {
	links, file := copilotFixtures(t)
	for name, want := range map[string]string{"401": "does not accept the token", "404-no-permission": "may not read its Copilot metrics", "400-day": "Invalid day"} {
		_, _, n, err := fetchGitHub(t, always(loadFixture(t, "github-copilot/"+name+".json")), nil)
		assert.ErrorContains(t, err, want)
		assert.Equal(t, 1, n[0], name)
	}
	limited := loadFixture(t, "github-copilot/429.json")
	rows, _, _, err := fetchGitHub(t, func(n int) fixture {
		if n == 1 {
			return limited
		}
		return links
	}, always(file))
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	// What is not as expected is an error, and never no use.
	for _, c := range [][2]string{
		{`"user_id":2000001`, `"id":1`}, {`"user_id":2000001`, `"user_id":0`}, {`"user_id":2000001`, `"user_id":2000002`}, {`"user_login":"octo-ana"`, `"login":"a"`}, {`"user_login":"octo-ana"`, `"user_login":""`},
		{`"user_login":"octo-ana"`, `"user_login":"a#1"`}, {`"day":"2026-12-01"`, `"day":"2026-12-02"`}, {`"day":"2026-12-01"`, `"date":"2026-12-01"`}, {`"ai_credits_used":1.5`, `"credits":1.5`}, {`"ai_credits_used":1.5`, `"ai_credits_used":null`},
		{`"user_initiated_interaction_count":3`, `"interactions":3`}, {`"totals_by_client":[]`, `"clients":[]`}, {`"totals_by_client":[]`, `"totals_by_client":[{"request_count":1}]`}, {`"totals_by_client":[]`, `"totals_by_client":[{"request_count":-1,"token_usage":{"prompt_tokens_sum":1,"output_tokens_sum":1}}]`},
		{`"totals_by_client":[]`, `"totals_by_client":[` + strings.Repeat(`{"request_count":1,"token_usage":{"prompt_tokens_sum":1,"output_tokens_sum":1}},`, maxPages) + `{"request_count":1,"token_usage":{"prompt_tokens_sum":1,"output_tokens_sum":1}}]`},
		{`{"user_id":2000002`, `{"user_id":2000002,`},
	} {
		require.Contains(t, file.Response.BodyText, c[0])
		changed := file
		changed.Response.BodyText = strings.Replace(file.Response.BodyText, c[0], c[1], 1)
		rows, _, _, err := fetchGitHub(t, always(links), always(changed))
		assert.Error(t, err, c[1])
		assert.Nil(t, rows)
	}
	file.Response.BodyText = "\n"
	_, _, _, err = fetchGitHub(t, always(links), always(file))
	assert.ErrorContains(t, err, "empty")
}

func TestCopilot_KeyConfigAndTest(t *testing.T) {
	for _, key := range []string{"github_pat_11AAA_bbb", "ghp_abc123"} {
		assert.NoError(t, copilot.CheckKey(key))
	}
	for _, key := range []string{"", testKey, "ghs_abc", "ghp_", "ghp_a b", "ghp_a\n"} {
		assert.Error(t, copilot.CheckKey(key), key)
	}
	set := func(name string) error {
		return copilot.apply(&models.VendorConnector{}, Input{Config: map[string]string{organizationField: name}})
	}
	for _, name := range []string{"acme", "Acme-Inc", "a"} {
		assert.NoError(t, set(name), name)
	}
	for _, name := range []string{"", "-a", "a--b", "a/b", "..", "https://github.com/acme", "github_pat_x", strings.Repeat("ab-", 14)} {
		assert.ErrorIs(t, set(name), ErrInvalid, name)
	}
	links, _ := copilotFixtures(t)
	answer, n := gitHub(t, always(links), nil)
	api := newVendorAPI(t, answer)
	require.NoError(t, copilot.Test(context.Background(), &Account{Key: "k", URL: api.URL, Config: map[string]string{organizationField: "example-org"}}, dec1))
	assert.Equal(t, [2]int{1, 0}, *n)
	u, err := url.Parse(copilot.URL)
	require.NoError(t, err)
	assert.Equal(t, "https", u.Scheme)
}

// Only 204 says that there was no use.
func TestCopilot_EmptyAnswer(t *testing.T) {
	netguardtest.AllowInternal(t)
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer server.Close()
	a := &Account{Key: "k", URL: server.URL, Config: map[string]string{organizationField: "o"}, wait: noWait}
	_, err := copilot.Fetch(context.Background(), a, dec1)
	assert.ErrorIs(t, err, errEmpty)
	assert.Equal(t, 1, asked, "it is not tried again")
}

// Only a file can be larger than other answers.
func TestCopilot_FileSize(t *testing.T) {
	netguardtest.AllowInternal(t)
	const size = maxAnswer + 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, size))
	}))
	defer server.Close()
	a := &Account{URL: server.URL}
	body, err := copilotFile(context.Background(), a, server.URL+"/file")
	require.NoError(t, err)
	assert.Len(t, body, size)
	req, err := http.NewRequest(http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	_, _, err = a.Do(req)
	assert.ErrorIs(t, err, errTooLarge)
}
