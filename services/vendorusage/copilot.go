package vendorusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// GitHub's report of Copilot use per user and day. See
// testdata/vendor_usage/README.md.
const (
	copilotProduct    = "copilot"
	copilotAPIVersion = "2026-03-10"
	organizationField = "organization"
	// copilotCorrected is how many days are read again, the two that GitHub can
	// need included.
	copilotCorrected = 7
	// maxCopilotFile is the largest file that is read: it has a line for each user,
	// with all they did.
	maxCopilotFile = 256 << 20
)

var copilot = Vendor{
	ID: "github_copilot", Name: "GitHub Copilot",
	Config: []Field{{
		Key: organizationField, Account: true, Label: "Organization", Help: "The name of the GitHub organization, as in its address github.com/name.",
		Pattern: regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9]){0,38}\z`),
	}, copilotCosts},
	KeyHelp: "A personal access token of GitHub that may read the organization's Copilot metrics: a fine-grained one (github_pat_…) with that permission, or a classic one (ghp_…). " +
		"The organization has to allow Copilot usage metrics in its policies.",
	Notes: []string{
		"The connection is checked with a live GitHub organization. The amounts follow GitHub's documentation and have not yet been compared with real Copilot use.",
		"GitHub reports user names, not email addresses. Say below which Studio user each of them is.",
		"The cost of a user's day is in GitHub's AI credits, not in money, and is not what GitHub invoices. Seats are not in it.",
		"What GitHub bills is read only if you turn that on. GitHub bills the organization, not its users: Studio divides each day's seat costs equally among the seat holders, and the cost of AI credits by the credits each user used. Amounts are after discounts. GitHub names no currency; they are stored as US dollars.",
		"GitHub lists only today's seat holders. Studio keeps who held a seat on a day that it has imported. On the days that GitHub had not reported yet when somebody lost their seat, about the last two, it is divided among the others.",
		"Requests and tokens are those that GitHub counted for models, from all clients. GitHub can need two days after a day ends.",
	},
	CheckKey: func(key string) error {
		if !regexp.MustCompile(`^(?:github_pat_|ghp_)[A-Za-z0-9_]+\z`).MatchString(key) {
			return errors.New("this is not a personal access token of GitHub: it has to begin with github_pat_ or ghp_")
		}
		return nil
	},
	NoEmail:  true,
	URL:      "https://api.github.com",
	Interval: 200 * time.Millisecond,
	// A day without use and one that is not ready have the same answer.
	Delay:     48 * time.Hour,
	Unsaid:    true,
	Oldest:    func(today time.Time) time.Time { return today.AddDate(-1, 0, 1) },
	Corrected: func(today time.Time) time.Time { return today.AddDate(0, 0, -copilotCorrected) },
	Fetch:     fetchCopilot,
	Keep:      keepSeatHolders,
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		if _, err := copilotLinks(ctx, a, day); err != nil || a.Config[costsField] == "" {
			return err
		}
		_, err := copilotCostRows(ctx, a, day, nil)
		return err
	},
}

type copilotUser struct {
	ID      value[int64]       `json:"user_id"`
	Login   value[string]      `json:"user_login"`
	Day     value[string]      `json:"day"`
	Credits value[json.Number] `json:"ai_credits_used"`
	Prompts value[int64]       `json:"user_initiated_interaction_count"`
	Clients value[[]struct {
		Requests value[int64] `json:"request_count"`
		Tokens   value[struct {
			Input  value[int64] `json:"prompt_tokens_sum"`
			Output value[int64] `json:"output_tokens_sum"`
		}] `json:"token_usage"`
	}] `json:"totals_by_client"`
	copilotFlags
}

// copilotFlags say which features someone used, also where GitHub counts nothing
// for it. used_copilot_code_review_passive is not one of them: Copilot reviewed
// something of theirs, and they did nothing.
type copilotFlags struct {
	Agent       value[bool] `json:"used_agent"`
	Chat        value[bool] `json:"used_chat"`
	CLI         value[bool] `json:"used_cli"`
	App         value[bool] `json:"used_copilot_app"`
	BYOK        value[bool] `json:"used_local_byok"`
	CodingAgent value[bool] `json:"used_copilot_coding_agent"` // the earlier name of the next one, GitHub has both for now
	CloudAgent  value[bool] `json:"used_copilot_cloud_agent"`
	CodeReview  value[bool] `json:"used_copilot_code_review_active"`
	VSCode      value[bool] `json:"used_vscode_agent"` // left out for most users
}

// products returns a product for each feature that was used.
func (f copilotFlags) products(s *shape) []string {
	f.VSCode.set = true
	coding, cloud := false, false
	if f.CodingAgent.set {
		coding = must(s, f.CodingAgent, "used_copilot_coding_agent")
	}
	if f.CloudAgent.set || !f.CodingAgent.set { // one of them has to be there
		cloud = must(s, f.CloudAgent, "used_copilot_cloud_agent")
	}
	var out []string
	for _, p := range []struct {
		name string
		used bool
	}{
		{"agent", must(s, f.Agent, "used_agent")},
		{"chat", must(s, f.Chat, "used_chat")},
		{"cli", must(s, f.CLI, "used_cli")},
		{"app", must(s, f.App, "used_copilot_app")},
		{"byok", optional(s, f.BYOK, "used_local_byok")},
		{"cloud_agent", coding || cloud},
		{"code_review", optional(s, f.CodeReview, "used_copilot_code_review_active")},
		{"vscode_agents", optional(s, f.VSCode, "used_vscode_agent")},
	} {
		if p.used {
			out = append(out, copilotProduct+"_"+p.name)
		}
	}
	return out
}

// fetchCopilot reads a day's report and, if the connector may, its costs.
func fetchCopilot(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	rows, err := copilotUse(ctx, a, day)
	if err != nil || a.Config[costsField] == "" {
		return rows, err
	}
	costs, err := copilotCostRows(ctx, a, day, rows)
	if err != nil {
		return nil, err
	}
	return append(rows, costs...), nil
}

// copilotUse reads the files of a day's report. Their links are valid for an
// hour, so it asks for new ones once if one is refused.
func copilotUse(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	for again := true; ; again = false {
		links, err := copilotLinks(ctx, a, day)
		if err == nil && len(links) == 0 && !again {
			return nil, errors.New("the answer is not as expected: the day had a report, and then none")
		}
		if err != nil || len(links) == 0 {
			return nil, err
		}
		var out []models.VendorUsageDay
		seen := map[int64]bool{}
		for _, link := range links {
			var body []byte
			if body, err = copilotFile(ctx, a, link); err != nil {
				break
			}
			if out, err = copilotRows(out, seen, body, day); err != nil {
				return nil, err
			}
		}
		var status *StatusError
		switch {
		case errors.As(err, &status) && status.Status/100 == 4 && status.Status != http.StatusTooManyRequests && again:
			continue
		case err != nil:
			return nil, fmt.Errorf("the report could not be downloaded: %w", err)
		case len(seen) == 0:
			return nil, errors.New("the answer is not as expected: the report is empty")
		}
		return out, nil
	}
}

func copilotRows(out []models.VendorUsageDay, seen map[int64]bool, file []byte, day time.Time) ([]models.VendorUsageDay, error) {
	for line := range bytes.Lines(file) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var u copilotUser
		if err := decode(line, &u); err != nil {
			return nil, err
		}
		s := &shape{}
		if must(s, u.Day, "day") != day.Format(time.DateOnly) {
			s.fail("a row is not of the day that was asked for")
		}
		id, login := must(s, u.ID, "user_id"), must(s, u.Login, "user_login")
		if id <= 0 || seen[id] {
			s.fail("user_id is not valid or came twice")
		}
		seen[id] = true
		if login == "" || strings.Contains(login, accountMark) {
			s.fail("user_login is not a user name")
		}
		row := models.VendorUsageDay{ActorType: models.VendorActorUser, Actor: fit(accountActor(login, id)), Currency: Credits}
		count := func(f value[int64], name string) int64 {
			n := must(s, f, name)
			if n < 0 || n > 1e15 {
				s.fail("%s is out of range", name)
			}
			return n
		}
		clients := must(s, u.Clients, "totals_by_client")
		if len(clients) > maxPages {
			s.fail("totals_by_client has too many entries")
			clients = nil
		}
		for _, c := range clients {
			add(&row.Requests, count(c.Requests, "totals_by_client.request_count"))
			tokens := must(s, c.Tokens, "totals_by_client.token_usage")
			add(&row.InputTokens, count(tokens.Input, "totals_by_client.token_usage.prompt_tokens_sum"))
			add(&row.OutputTokens, count(tokens.Output, "totals_by_client.token_usage.output_tokens_sum"))
		}
		credits := number(s, must(s, u.Credits, "ai_credits_used"), "ai_credits_used")
		prompts := count(u.Prompts, "user_initiated_interaction_count")
		products := []string{copilotProduct}
		if len(clients) == 0 && prompts == 0 && credits.Sign() == 0 {
			// None for a user without use. Otherwise they have the 0 credits that
			// GitHub reports, and no other amount.
			products = u.products(s)
		}
		if s.err != nil {
			return nil, s.err
		}
		var err error
		if row.CostNanos, err = nanos(credits); err != nil {
			return nil, err
		}
		for _, row.Product = range products {
			out = append(out, row)
		}
	}
	return out, nil
}

// copilotLinks are the files of a day's report, none for a day without use.
func copilotLinks(ctx context.Context, a *Account, day time.Time) ([]string, error) {
	date := day.Format(time.DateOnly)
	body, err := gitHubGet(ctx, a, "/orgs/%s/copilot/metrics/reports/users-1-day", url.Values{"day": {date}},
		"there is no such organization, or the token may not read its Copilot metrics, or the organization does not allow them")
	if err != nil || len(body) == 0 {
		return nil, err // 204 has no body
	}
	var answer struct {
		Links value[[]string] `json:"download_links"`
		Day   value[string]   `json:"report_day"`
	}
	if err := decode(body, &answer); err != nil {
		return nil, err
	}
	s := &shape{}
	links := must(s, answer.Links, "download_links")
	if must(s, answer.Day, "report_day") != date {
		s.fail("the report is not of the day that was asked for")
	}
	if len(links) == 0 || len(links) > maxPages {
		s.fail("download_links has none or too many")
	}
	return links, s.err
}

// gitHubGet asks the API about the connector's organization, whose name is put into
// path. denied is what a 403 and a 404 mean: GitHub answers 404 for what a token
// may not see.
func gitHubGet(ctx context.Context, a *Account, path string, q url.Values, denied string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL+fmt.Sprintf(path, url.PathEscape(a.Config[organizationField]))+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", copilotAPIVersion)
	body, _, err := a.Do(req)
	var status *StatusError
	switch {
	case errors.As(err, &status) && status.Status == http.StatusUnauthorized:
		return nil, fmt.Errorf("GitHub does not accept the token (%w)", err)
	case errors.As(err, &status) && (status.Status == http.StatusNotFound || status.Status == http.StatusForbidden):
		return nil, fmt.Errorf("%s (%w)", denied, err)
	case status != nil:
		return nil, fmt.Errorf("GitHub answered with an error (%w)", err)
	}
	return body, err
}

// copilotFile downloads a file, without the token: the link itself is what
// gives access, so no error may repeat it.
func copilotFile(ctx context.Context, a *Account, link string) ([]byte, error) {
	u, err := url.Parse(link)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !strings.HasPrefix(a.URL, u.Scheme+"://") {
		return nil, errors.New("a download link is not as expected")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errors.New("a download link is not as expected")
	}
	body, _, err := a.do(req, maxCopilotFile, fileTimeout)
	return body, err
}
