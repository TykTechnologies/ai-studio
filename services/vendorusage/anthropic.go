package vendorusage

import (
	"context"
	"crypto/sha256"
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

// Anthropic's Usage and Cost Analytics API is a beta that can change. See
// testdata/vendor_usage/README.md.
const (
	anthropicVersion = "2023-06-01"
	anthropicBeta    = "analytics-usage-cost-2026-08-24"
	anthropicProduct = "claude_code"
	anthropicPage    = "1000"
	maxPages         = 1000
)

var anthropic = Vendor{
	ID: "anthropic", Name: "Anthropic (Claude Code)", APICost: true, SeatPrice: true,
	// The older usage report has customer_type and subscription_type, but also only
	// for use of the Console organization.
	SeatNote: "Anthropic's reports do not tell who uses a Claude seat. So the whole cost of the seats is listed without a user.",
	KeyHelp: "An Admin API key (sk-ant-admin…) or an organization-scoped personal key (sk-ant-usr…) of the Claude Console. " +
		"Claude Enterprise needs a key of its own with the scope read:analytics. A key of a workspace, which is for models, does not work.",
	Notes: []string{
		"Use with a Claude subscription (Team, Pro or Max) cannot be read: Anthropic does not report it.",
		"A day is complete up to 24 hours after it ends. Anthropic can correct its numbers until about a week after the month, so they are read again until then.",
	},
	CheckKey: func(key string) error {
		if !regexp.MustCompile(`^sk-ant-[A-Za-z0-9_-]+\z`).MatchString(key) {
			return errors.New("this is not an Anthropic key: it has to begin with sk-ant-")
		}
		return nil
	},
	URL:      "https://api.anthropic.com",
	Interval: 1100 * time.Millisecond, // 60 requests a minute
	Delay:    48 * time.Hour,
	Oldest: func(today time.Time) time.Time {
		oldest := today.AddDate(0, 0, -364)
		if first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC); oldest.Before(first) {
			return first
		}
		return oldest
	},
	Corrected: func(today time.Time) time.Time {
		month := today.AddDate(0, 0, 1-today.Day())
		if today.Day() <= 10 {
			return month.AddDate(0, -1, 0)
		}
		return month
	},
	Fetch: fetchAnthropic,
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		for _, report := range []string{"cost", "usage"} {
			if _, _, err := anthropicRows(ctx, a, report, day, "1", ""); err != nil && !errors.Is(err, ErrNotReady) && !errors.Is(err, ErrNoData) {
				return err
			}
		}
		return nil
	},
}

type anthropicAnswer struct {
	Data        value[[]anthropicRow] `json:"data"`
	HasMore     value[bool]           `json:"has_more"`
	NextPage    value[string]         `json:"next_page"`
	RefreshedAt value[time.Time]      `json:"data_refreshed_at"`
}

type anthropicRow struct {
	StartingAt value[time.Time] `json:"starting_at"`
	EndingAt   value[time.Time] `json:"ending_at"`
	Group      value[struct {
		Actor value[anthropicActor] `json:"actor"`
		Model value[string]         `json:"model"`
	}] `json:"group"`
	Cost value[struct {
		Currency value[string] `json:"currency"`
		Amount   value[string] `json:"amount"`
	}] `json:"cost"`
	Usage value[struct {
		Uncached      value[int64] `json:"uncached_input_tokens"`
		CacheCreation value[struct {
			Hour    value[int64] `json:"ephemeral_1h_input_tokens"`
			Minutes value[int64] `json:"ephemeral_5m_input_tokens"`
		}] `json:"cache_creation"`
		CacheRead value[int64] `json:"cache_read_input_tokens"`
		Output    value[int64] `json:"output_tokens"`
		Total     value[int64] `json:"total_tokens"`
		Requests  value[int64] `json:"requests"`
	}] `json:"usage"`
}

type anthropicActor struct {
	Type             value[string] `json:"type"`
	UserID           value[string] `json:"user_id"`
	Email            value[string] `json:"email_address"`
	APIKeyID         value[string] `json:"api_key_id"`
	ServiceAccountID value[string] `json:"service_account_id"`
	Subject          value[string] `json:"subject"`
	Provider         value[struct {
		Type value[string] `json:"type"`
	}] `json:"provider"`
}

type actorKey struct{ kind, actor string }

// fetchAnthropic reads a day of both reports. They are separate requests, so an
// actor can be in one of them only.
func fetchAnthropic(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	days := map[actorKey]*models.VendorUsageDay{}
	of := func(k actorKey) *models.VendorUsageDay {
		if days[k] == nil {
			days[k] = &models.VendorUsageDay{Product: anthropicProduct, ActorType: k.kind, Actor: k.actor, Currency: "USD"}
		}
		return days[k]
	}
	costs := map[actorKey]*big.Rat{}
	err := anthropicReport(ctx, a, "cost", day, func(s *shape, k actorKey, r anthropicRow) {
		cost := must(s, r.Cost, "cost")
		if currency := must(s, cost.Currency, "cost.currency"); currency != "USD" {
			s.fail("cost.currency is not USD")
		}
		cents, ok := decimal(must(s, cost.Amount, "cost.amount"))
		if !ok {
			s.fail("cost.amount is not a decimal number")
			return
		}
		if costs[k] == nil {
			costs[k] = new(big.Rat)
		}
		costs[k].Add(costs[k], cents)
	})
	if err != nil {
		return nil, err
	}
	for k, cents := range costs {
		nanos, ok := centsToNanos(cents)
		if !ok {
			return nil, errors.New("the answer is not as expected: a cost is too large")
		}
		of(k).CostNanos = &nanos
	}
	noRequests := map[actorKey]bool{}
	err = anthropicReport(ctx, a, "usage", day, func(s *shape, k actorKey, r anthropicRow) {
		usage := must(s, r.Usage, "usage")
		cache := must(s, usage.CacheCreation, "usage.cache_creation")
		count := func(f value[int64], name string) int64 {
			n := must(s, f, "usage."+name)
			if n < 0 || n > 1e15 {
				s.fail("usage.%s is out of range", name)
			}
			return n
		}
		input, output, read := count(usage.Uncached, "uncached_input_tokens"), count(usage.Output, "output_tokens"), count(usage.CacheRead, "cache_read_input_tokens")
		written := count(cache.Hour, "cache_creation.ephemeral_1h_input_tokens") + count(cache.Minutes, "cache_creation.ephemeral_5m_input_tokens")
		if count(usage.Total, "total_tokens") != input+output+read+written {
			s.fail("usage.total_tokens is not the sum of the known kinds of tokens")
		}
		row := of(k)
		add(&row.InputTokens, input)
		add(&row.OutputTokens, output)
		add(&row.CacheReadTokens, read)
		add(&row.CacheWriteTokens, written)
		if requests := optional(s, usage.Requests, "usage.requests"); usage.Requests.null {
			noRequests[k] = true
		} else {
			if requests < 0 {
				s.fail("usage.requests is out of range")
			}
			add(&row.Requests, requests)
		}
	})
	if err != nil {
		return nil, err
	}
	out := make([]models.VendorUsageDay, 0, len(days))
	for k, row := range days {
		if noRequests[k] {
			row.Requests = nil // a part is not the number
		}
		out = append(out, *row)
	}
	return out, nil
}

func add(to **int64, n int64) {
	if *to == nil {
		*to = new(int64)
	}
	**to += n
}

// anthropicReport calls each for every row of a day in a report.
func anthropicReport(ctx context.Context, a *Account, report string, day time.Time, each func(*shape, actorKey, anthropicRow)) error {
	seen, pages, page := map[string]bool{}, map[string]bool{}, ""
	for range maxPages {
		rows, next, err := anthropicRows(ctx, a, report, day, anthropicPage, page)
		if err != nil {
			return fmt.Errorf("%s report: %w", report, err)
		}
		for i, r := range rows {
			s := &shape{}
			group := must(s, r.Group, "group")
			key, id := group.Actor.v.key(s, group.Actor)
			// A row twice would count twice.
			if id += "\x00" + optional(s, group.Model, "group.model"); seen[id] {
				s.fail("the same actor and model came twice")
			}
			seen[id] = true
			each(s, key, r)
			if s.err != nil {
				return fmt.Errorf("%s report, row %d: %w", report, i+1, s.err)
			}
		}
		if next == "" {
			return nil
		}
		if pages[next] {
			return fmt.Errorf("%s report: the answer is not as expected: next_page came before", report)
		}
		pages[next], page = true, next
	}
	return fmt.Errorf("%s report: the day has more than %d pages", report, maxPages)
}

// anthropicRows reads one page.
func anthropicRows(ctx context.Context, a *Account, report string, day time.Time, limit, page string) (rows []anthropicRow, next string, err error) {
	end := day.AddDate(0, 0, 1)
	q := url.Values{
		"starting_at": {day.Format(time.RFC3339)}, "ending_at": {end.Format(time.RFC3339)}, "time_bucket_width": {"1d"},
		"products[]": {anthropicProduct}, "group_by[]": {"actor", "model"}, "limit": {limit},
	}
	if page != "" {
		q.Set("page", page)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL+"/v1/organizations/analytics/"+report+"?"+q.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("anthropic-version", anthropicVersion)
	req.Header.Set("anthropic-beta", anthropicBeta)
	req.Header.Set("x-api-key", a.Key)
	body, _, err := a.Do(req)
	if err != nil {
		return nil, "", anthropicError(err)
	}
	var answer anthropicAnswer
	if err := decode(body, &answer); err != nil {
		return nil, "", err
	}
	s := &shape{}
	rows = must(s, answer.Data, "data")
	more := must(s, answer.HasMore, "has_more")
	next = optional(s, answer.NextPage, "next_page")
	refreshed := optional(s, answer.RefreshedAt, "data_refreshed_at")
	if more != (next != "") {
		s.fail("has_more and next_page do not agree")
	}
	for i, r := range rows {
		if !must(s, r.StartingAt, "starting_at").Equal(day) || !must(s, r.EndingAt, "ending_at").Equal(end) {
			s.fail("row %d is not of the day that was asked for", i+1)
		}
	}
	switch {
	case s.err != nil:
		return nil, "", s.err
	case answer.RefreshedAt.null && len(rows) == 0:
		return nil, "", ErrNoData
	case refreshed.Before(end):
		return nil, "", ErrNotReady
	}
	return rows, next, nil
}

func anthropicError(err error) error {
	var status *StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch {
	case status.Status == http.StatusUnauthorized && strings.Contains(status.Reason, "header is required"):
		// What it says when it does not know the beta.
		return fmt.Errorf("Anthropic refuses the beta version %s of its usage API, which this release of AI Studio reads (%w)", anthropicBeta, err)
	case status.Status == http.StatusUnauthorized:
		return fmt.Errorf("Anthropic does not accept the key (%w)", err)
	case status.Status == http.StatusForbidden:
		return fmt.Errorf("the key may not read the usage of the organization (%w)", err)
	}
	return fmt.Errorf("Anthropic answered with an error (%w)", err)
}

// key is who a row is about, and an id that no other actor has.
func (anthropicActor) key(s *shape, f value[anthropicActor]) (actorKey, string) {
	a := optional(s, f, "group.actor")
	if f.null {
		return actorKey{kind: models.VendorActorUnattributed}, ""
	}
	text := func(f value[string], name string) string {
		out := must(s, f, "group.actor."+name)
		if out == "" {
			s.fail("group.actor.%s is empty", name)
		}
		return out
	}
	var k actorKey
	var id string
	switch kind := must(s, a.Type, "group.actor.type"); kind {
	case "user_actor":
		id = text(a.UserID, "user_id")
		k = actorKey{models.VendorActorUser, strings.ToLower(strings.TrimSpace(optional(s, a.Email, "group.actor.email_address")))}
		if k.actor == "" {
			k.actor = id // withheld, for a deleted user
		}
	case "api_actor":
		id = text(a.APIKeyID, "api_key_id")
		k = actorKey{models.VendorActorAPIKey, id}
	case "service_account_actor":
		id = text(a.ServiceAccountID, "service_account_id")
		k = actorKey{models.VendorActorServiceAccount, id}
	case "federated_actor":
		provider := must(s, a.Provider, "group.actor.provider")
		id = text(provider.Type, "provider.type")
		if subject := optional(s, a.Subject, "group.actor.subject"); subject != "" {
			id += ":" + subject
		}
		k = actorKey{models.VendorActorFederated, id}
	default:
		s.fail("group.actor.type is not known")
	}
	k.actor = fit(k.actor)
	return k, k.kind + "\x00" + id
}

// fit shortens a name that the column cannot hold, and keeps it unique.
func fit(name string) string {
	const most = 255
	if len(name) <= most {
		return name
	}
	sum := fmt.Sprintf("#%x", sha256.Sum256([]byte(name)))
	return strings.ToValidUTF8(name[:most-len(sum)], "") + sum
}

var decimalNumber = regexp.MustCompile(`^-?[0-9]{1,11}(?:\.[0-9]{1,12})?\z`)

func decimal(s string) (*big.Rat, bool) {
	if !decimalNumber.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

// centsToNanos rounds to the nearest nano.
func centsToNanos(cents *big.Rat) (int64, bool) {
	nanos := new(big.Rat).Mul(cents, big.NewRat(1e7, 1))
	n, ok := new(big.Int).SetString(nanos.FloatString(0), 10)
	if !ok || !n.IsInt64() {
		return 0, false
	}
	return n.Int64(), true
}
