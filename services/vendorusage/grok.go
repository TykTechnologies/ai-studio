package vendorusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Grok Build's Admin API. See testdata/vendor_usage/README.md.
const (
	grokProduct = "grok_build"
	grokUsage   = "/teams/daily-usage-data"
	grokSpend   = "/teams/spend"
	// grokPage is how many members a page of the spending has.
	grokPage = 100
	// grokCorrected is how many days are read again. Grok Build does not say for
	// how long a day can change.
	grokCorrected = 7
)

var grok = Vendor{
	ID: "grok", Name: "Grok Build", SeatPrice: true,
	KeyHelp: "A key of the team's Admin API (crsr_…), from the team's dashboard. Grok Build has this API for Enterprise teams only. A personal key does not work.",
	Notes: []string{
		"This connector was made from Grok Build's documentation and has not been checked with a real team.",
		"Grok Build does not say whether use of its terminal agent is included.",
		"The cost is what a member spends beyond what the seat includes. It is for all of Grok Build's products together.",
		"Tokens are not imported, because Grok Build does not report them per day.",
	},
	CheckKey: func(key string) error {
		if !regexp.MustCompile(`^crsr_[A-Za-z0-9_-]{8,}\z`).MatchString(key) {
			return errors.New("this is not a key of Grok Build's Admin API: it has to begin with crsr_")
		}
		return nil
	},
	URL:       "https://api.cursor.com",
	Interval:  3100 * time.Millisecond, // 20 requests a minute
	Delay:     24 * time.Hour,
	Unsaid:    true,
	Oldest:    func(today time.Time) time.Time { return today.AddDate(-1, 0, 0) },
	Corrected: func(today time.Time) time.Time { return today.AddDate(0, 0, -grokCorrected) },
	Fetch:     fetchGrok,
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		if _, err := grokUsageDay(ctx, a, day); err != nil {
			return err
		}
		_, _, err := grokSpendPage(ctx, a, day, 1, 1)
		return err
	},
}

// grokPeriod is the time that an answer is about, in milliseconds.
type grokPeriod struct {
	Start value[int64] `json:"startDate"`
	End   value[int64] `json:"endDate"`
}

func (p grokPeriod) check(s *shape, day time.Time) {
	if must(s, p.Start, "period.startDate") != day.UnixMilli() || must(s, p.End, "period.endDate") != day.AddDate(0, 0, 1).UnixMilli() {
		s.fail("the period is not the day that was asked for")
	}
}

type grokUsageRow struct {
	User  value[json.Number] `json:"userId"`
	Day   value[string]      `json:"day"`
	Email value[string]      `json:"email"`
	// Together they are all requests, by who pays.
	Included value[int64] `json:"subscriptionIncludedReqs"`
	Extra    value[int64] `json:"usageBasedReqs"`
	OwnKey   value[int64] `json:"apiKeyReqs"`
}

type grokSpendRow struct {
	User  value[string]      `json:"userId"`
	Email value[string]      `json:"email"`
	Cents value[json.Number] `json:"spendCents"`
}

// fetchGrok reads the requests and the spending of a day. The two have
// different user ids, so the email address joins them.
func fetchGrok(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	days, costs := map[string]*models.VendorUsageDay{}, map[string]*big.Rat{}
	of := func(actor string) *models.VendorUsageDay {
		if days[actor] == nil {
			days[actor] = &models.VendorUsageDay{Product: grokProduct, ActorType: models.VendorActorUser, Actor: fit(actor), Currency: "USD"}
		}
		return days[actor]
	}
	rows, err := grokUsageDay(ctx, a, day)
	if err != nil {
		return nil, err
	}
	s, seen := &shape{}, map[string]bool{}
	for _, r := range rows {
		switch must(s, r.Day, "day") {
		case day.Format(time.DateOnly):
		case day.AddDate(0, 0, 1).Format(time.DateOnly):
			continue // Grok Build does not say whether the end is included
		default:
			s.fail("a row is not of the day that was asked for")
		}
		id := string(must(s, r.User, "userId"))
		if id == "" || seen[id] {
			s.fail("userId is empty or came twice")
		}
		seen[id] = true
		var requests int64
		for _, n := range []struct {
			f    value[int64]
			name string
		}{{r.Included, "subscriptionIncludedReqs"}, {r.Extra, "usageBasedReqs"}, {r.OwnKey, "apiKeyReqs"}} {
			one := must(s, n.f, n.name)
			if one < 0 || one > 1e15 {
				s.fail("%s is out of range", n.name)
			}
			requests += one
		}
		if s.err != nil {
			break
		}
		add(&of(grokActor(s, r.Email, id)).Requests, requests)
	}
	if s.err != nil {
		return nil, fmt.Errorf("usage: %w", s.err)
	}
	seen = map[string]bool{}
	for page, pages := 1, 1; page <= pages; page++ {
		if page > maxPages {
			return nil, fmt.Errorf("spending: there are more than %d pages", maxPages)
		}
		var members []grokSpendRow
		if members, pages, err = grokSpendPage(ctx, a, day, page, grokPage); err != nil {
			return nil, err
		}
		for _, r := range members {
			id := must(s, r.User, "userId")
			if id == "" || seen[id] {
				s.fail("userId is empty or came twice")
			}
			seen[id] = true
			cents := number(s, must(s, r.Cents, "spendCents"), "spendCents")
			actor := grokActor(s, r.Email, id)
			if s.err != nil {
				return nil, fmt.Errorf("spending: %w", s.err)
			}
			// All members are in it, also those who did nothing.
			if cents.Sign() == 0 && days[actor] == nil {
				continue
			}
			of(actor)
			if costs[actor] == nil {
				costs[actor] = new(big.Rat)
			}
			costs[actor].Add(costs[actor], cents)
		}
	}
	out := make([]models.VendorUsageDay, 0, len(days))
	for actor, row := range days {
		if cents := costs[actor]; cents != nil {
			n, ok := centsToNanos(cents)
			if !ok {
				return nil, errors.New("spending: the answer is not as expected: a cost is too large")
			}
			row.CostNanos = &n
		}
		out = append(out, *row)
	}
	return out, nil
}

// grokActor is the email address. Two members can have the same one, and then
// count together.
func grokActor(s *shape, email value[string], id string) string {
	if out := strings.ToLower(strings.TrimSpace(optional(s, email, "email"))); out != "" {
		return out
	}
	return id
}

// grokUsageDay reads the requests of a day. Without a page the answer has
// everyone who was active.
func grokUsageDay(ctx context.Context, a *Account, day time.Time) ([]grokUsageRow, error) {
	var answer struct {
		Data   value[[]grokUsageRow] `json:"data"`
		Period value[grokPeriod]     `json:"period"`
	}
	err := grokPost(ctx, a, grokUsage, map[string]any{"startDate": day.UnixMilli(), "endDate": day.AddDate(0, 0, 1).UnixMilli()}, &answer)
	if err != nil {
		return nil, fmt.Errorf("usage: %w", err)
	}
	s := &shape{}
	must(s, answer.Period, "period").check(s, day)
	rows := must(s, answer.Data, "data")
	if s.err != nil {
		return nil, fmt.Errorf("usage: %w", s.err)
	}
	return rows, nil
}

// grokSpendPage reads a page of what the members spent on a day.
func grokSpendPage(ctx context.Context, a *Account, day time.Time, page, size int) (rows []grokSpendRow, pages int, err error) {
	var answer struct {
		Members value[[]grokSpendRow] `json:"teamMemberSpend"`
		Period  value[grokPeriod]     `json:"period"`
		Pages   value[int]            `json:"totalPages"`
	}
	err = grokPost(ctx, a, grokSpend, map[string]any{"startDate": day.Format(time.RFC3339), "endDate": day.AddDate(0, 0, 1).Format(time.RFC3339),
		"sortBy": "email", "sortDirection": "asc", "page": page, "pageSize": size}, &answer)
	if err != nil {
		return nil, 0, fmt.Errorf("spending: %w", err)
	}
	s := &shape{}
	must(s, answer.Period, "period").check(s, day)
	rows, pages = must(s, answer.Members, "teamMemberSpend"), must(s, answer.Pages, "totalPages")
	if pages < 0 || len(rows) == 0 && page < pages || len(rows) > 0 && page > pages {
		s.fail("totalPages does not agree with the members")
	}
	if s.err != nil {
		return nil, 0, fmt.Errorf("spending: %w", s.err)
	}
	return rows, pages, nil
}

func grokPost(ctx context.Context, a *Account, path string, in map[string]any, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(a.Key, "")
	req.Header.Set("Content-Type", "application/json")
	answer, _, err := a.Do(req)
	var status *StatusError
	switch {
	case err == nil:
		return decode(answer, out)
	case !errors.As(err, &status):
		return err
	case status.Status == http.StatusUnauthorized:
		return fmt.Errorf("Grok Build does not accept the key (%w)", err)
	case status.Status == http.StatusForbidden:
		return fmt.Errorf("the key may not read this, or the team is not on Grok Build's Enterprise plan (%w)", err)
	}
	return fmt.Errorf("Grok Build answered with an error (%w)", err)
}
