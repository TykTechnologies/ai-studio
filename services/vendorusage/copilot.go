package vendorusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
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
		Key: organizationField, Label: "Organization", Help: "The name of the GitHub organization, as in its address github.com/name.",
		Pattern: regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9]){0,38}\z`),
	}},
	KeyHelp: "A personal access token of GitHub that may read the organization's Copilot metrics: a fine-grained one (github_pat_…) with that permission, or a classic one (ghp_…). " +
		"The organization has to allow Copilot usage metrics in its policies.",
	Notes: []string{
		"This connector has not been checked with a live organization. It was made from GitHub's documentation and recorded answers.",
		"GitHub reports user names, not email addresses. Say below which Studio user each of them is.",
		"The cost is in GitHub's AI credits, not in money, and is not what GitHub invoices. Seats are not in it.",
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
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		_, err := copilotLinks(ctx, a, day)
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
}

// fetchCopilot reads the files of a day's report. Their links are valid for an
// hour, so it asks for new ones once if one is refused.
func fetchCopilot(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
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
		row := models.VendorUsageDay{Product: copilotProduct, ActorType: models.VendorActorUser, Actor: fit(accountActor(login, id)), Currency: creditsCurrency}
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
		if s.err != nil {
			return nil, s.err
		}
		if len(clients) == 0 && prompts == 0 && credits.Cmp(new(big.Rat)) == 0 {
			continue // a user without use
		}
		var err error
		if row.CostNanos, err = nanos(credits); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// copilotLinks are the files of a day's report, none for a day without use.
func copilotLinks(ctx context.Context, a *Account, day time.Time) ([]string, error) {
	date := day.Format(time.DateOnly)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.URL+"/orgs/"+url.PathEscape(a.Config[organizationField])+"/copilot/metrics/reports/users-1-day?day="+date, nil)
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
		return nil, fmt.Errorf("there is no such organization, or the token may not read its Copilot metrics, or the organization does not allow them (%w)", err)
	case status != nil:
		return nil, fmt.Errorf("GitHub answered with an error (%w)", err)
	case err != nil:
		return nil, err
	case len(body) == 0:
		return nil, nil // 204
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
