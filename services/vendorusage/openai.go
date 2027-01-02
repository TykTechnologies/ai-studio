package vendorusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// OpenAI has two APIs, each with its own keys: one for use with an API key, and
// one for a ChatGPT workspace. See testdata/vendor_usage/README.md.
const (
	openAIProduct  = "openai_api"
	chatGPTProduct = "codex"
	// Credits is the VendorUsageDay.Currency of what ChatGPT and GitHub count
	// instead of money.
	Credits        = "credits"
	workspaceField = "workspace_id"
	// codexClient is what the ids of all of Codex's clients start with.
	codexClient = "CODEX_"
	// openAICorrected is how many days are read again. OpenAI does not say for how
	// long a day can change.
	openAICorrected = 7
)

var openAIPlatform = Vendor{
	ID: "openai", Name: "OpenAI API", APICost: true,
	KeyHelp: "An Admin key (sk-admin-…) of the OpenAI API Platform that may read usage, costs and the list of users. A key of a project, which is for models, does not work.",
	Notes: []string{
		"OpenAI does not say which use is Codex. This is all use of the API, by any program.",
		"Use of Codex with a ChatGPT sign-in is not in it. That needs a connector for the ChatGPT workspace.",
		"Tokens and requests are those of text models. The cost is for everything on the API.",
	},
	CheckKey: func(key string) error {
		if !regexp.MustCompile(`^sk-[A-Za-z0-9_-]+\z`).MatchString(key) || strings.HasPrefix(key, "sk-ant-") {
			return errors.New("this is not an OpenAI key: it has to begin with sk-")
		}
		return nil
	},
	URL:       "https://api.openai.com",
	Interval:  time.Second,
	Delay:     24 * time.Hour,
	Unsaid:    true,
	Oldest:    func(today time.Time) time.Time { return today.AddDate(-1, 0, 0) },
	Corrected: func(today time.Time) time.Time { return today.AddDate(0, 0, -openAICorrected) },
	Fetch:     fetchOpenAI,
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		_, err := openAIUsers(ctx, a, "1", true)
		if err == nil {
			_, _, err = openAIPage[openAIBucket](ctx, a, openAIUsage, openAIQuery(day), "")
		}
		if err == nil {
			_, _, err = openAIPage[openAIBucket](ctx, a, openAICosts, openAIQuery(day), "")
		}
		return err
	},
}

var chatGPT = Vendor{
	ID: "chatgpt", Name: "OpenAI ChatGPT workspace (Codex)", SeatPrice: true,
	Config: []Field{{
		Key: workspaceField, Account: true, Label: "Workspace ID", Help: "The ID of the ChatGPT workspace, from its admin settings.",
		Pattern: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{2,63}\z`),
	}},
	KeyHelp: "An Admin key of the ChatGPT workspace, made under Credentials in its Admin Console, with the permission to read the Enterprise analytics API. A key of the OpenAI API Platform does not work.",
	Notes: []string{
		"This connector was made from OpenAI's documentation and has not been checked with a real workspace.",
		"It imports the use of Codex only, not of the rest of ChatGPT. Tokens are not imported, because OpenAI does not report them for Codex alone.",
		"Requests are the messages that a person sent. Use that is paid with credits is in credits, and the rest in USD.",
	},
	CheckKey: func(key string) error {
		if !regexp.MustCompile(`^[!-~]{8,}\z`).MatchString(key) || strings.HasPrefix(key, "sk-ant-") {
			return errors.New("this is not a key of a ChatGPT workspace")
		}
		return nil
	},
	URL:       "https://api.chatgpt.com",
	Interval:  time.Second,
	Delay:     24 * time.Hour,
	Unsaid:    true,
	Oldest:    func(today time.Time) time.Time { return today.AddDate(-1, 0, 0) },
	Corrected: func(today time.Time) time.Time { return today.AddDate(0, 0, -openAICorrected) },
	Fetch:     fetchChatGPT,
	Test: func(ctx context.Context, a *Account, day time.Time) error {
		q := chatGPTQuery(day)
		q.Set("limit", "1")
		_, _, err := openAIPage[chatGPTRow](ctx, a, chatGPTPath(a), q, "")
		return err
	},
}

type openAIAnswer[T any] struct {
	Data     value[[]T]    `json:"data"`
	HasMore  value[bool]   `json:"has_more"`
	NextPage value[string] `json:"next_page"`
}

// openAIDay is what a row or bucket says about its day.
type openAIDay struct {
	Start value[int64] `json:"start_time"`
	End   value[int64] `json:"end_time"`
}

func (d openAIDay) check(s *shape, day time.Time) {
	if must(s, d.Start, "start_time") != day.Unix() || must(s, d.End, "end_time") != day.AddDate(0, 0, 1).Unix() {
		s.fail("a row is not of the day that was asked for")
	}
}

type openAIBucket struct {
	openAIDay
	Results value[[]json.RawMessage] `json:"results"` // of openAIResult
}

type openAIResult struct {
	User value[string] `json:"user_id"`
	Key  value[string] `json:"api_key_id"`
	// Of the usage.
	Model    value[string] `json:"model"`
	Requests value[int64]  `json:"num_model_requests"`
	Input    value[int64]  `json:"input_tokens"`
	Uncached value[int64]  `json:"input_uncached_tokens"`
	Cached   value[int64]  `json:"input_cached_tokens"`
	Written  value[int64]  `json:"input_cache_write_tokens"`
	Output   value[int64]  `json:"output_tokens"`
	// Of the costs.
	LineItem value[string] `json:"line_item"`
	Amount   value[struct {
		Value    value[json.Number] `json:"value"`
		Currency value[string]      `json:"currency"`
	}] `json:"amount"`
}

const (
	openAIUsage = "/v1/organization/usage/completions"
	openAICosts = "/v1/organization/costs"
)

func openAIQuery(day time.Time) url.Values {
	return url.Values{
		"start_time": {strconv.FormatInt(day.Unix(), 10)}, "end_time": {strconv.FormatInt(day.AddDate(0, 0, 1).Unix(), 10)},
		"bucket_width": {"1d"}, "limit": {"1"}, "group_by": {"user_id", "api_key_id"},
	}
}

// fetchOpenAI reads a day of both reports. The cost is for everything, so an
// actor can be in one of them only.
func fetchOpenAI(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	type owner struct{ user, key string }
	days, costs := map[owner]*models.VendorUsageDay{}, map[owner]*big.Rat{}
	of := func(o owner) *models.VendorUsageDay {
		if days[o] == nil {
			days[o] = &models.VendorUsageDay{Product: openAIProduct, Currency: "USD"}
		}
		return days[o]
	}
	read := func(path, group string, each func(*shape, owner, openAIResult)) error {
		q := openAIQuery(day)
		if group != "" {
			q.Add("group_by", group)
		}
		seen, buckets := map[string]bool{}, 0
		err := openAIPages(ctx, a, path, q, func(s *shape, b openAIBucket) {
			b.check(s, day)
			buckets++
			for _, raw := range must(s, b.Results, "results") {
				var r openAIResult
				var row bytes.Buffer
				if json.Compact(&row, raw) != nil || decode(raw, &r) != nil {
					s.fail("a row is not an object")
					return
				}
				// The costs have more rows than were asked for, so two rows can
				// differ in any field. Only a whole row that came before is the same.
				if seen[row.String()] {
					s.fail("the same row came twice")
				}
				seen[row.String()] = true
				each(s, owner{optional(s, r.User, "user_id"), optional(s, r.Key, "api_key_id")}, r)
			}
		})
		if err == nil && buckets == 0 {
			// A day without use is there too, without results.
			err = errors.New("the answer is not as expected: the day is not in it")
		}
		return err
	}
	err := read(openAIUsage, "model", func(s *shape, o owner, r openAIResult) {
		count := func(f value[int64], name string) int64 {
			n := must(s, f, name)
			if n < 0 || n > 1e15 {
				s.fail("%s is out of range", name)
			}
			return n
		}
		input, cached, written := count(r.Uncached, "input_uncached_tokens"), count(r.Cached, "input_cached_tokens"), count(r.Written, "input_cache_write_tokens")
		if count(r.Input, "input_tokens") != input+cached+written {
			s.fail("input_tokens is not the sum of the known kinds of tokens")
		}
		row := of(o)
		add(&row.InputTokens, input)
		add(&row.CacheReadTokens, cached)
		add(&row.CacheWriteTokens, written)
		add(&row.OutputTokens, count(r.Output, "output_tokens"))
		add(&row.Requests, count(r.Requests, "num_model_requests"))
		optional(s, r.Model, "model")
	})
	if err != nil {
		return nil, fmt.Errorf("usage report: %w", err)
	}
	err = read(openAICosts, "", func(s *shape, o owner, r openAIResult) {
		amount := must(s, r.Amount, "amount")
		if !strings.EqualFold(must(s, amount.Currency, "amount.currency"), "USD") {
			s.fail("amount.currency is not USD")
		}
		if of(o); costs[o] == nil {
			costs[o] = new(big.Rat)
		}
		costs[o].Add(costs[o], number(s, must(s, amount.Value, "amount.value"), "amount.value"))
		optional(s, r.LineItem, "line_item")
	})
	if err != nil {
		return nil, fmt.Errorf("costs report: %w", err)
	}
	if len(days) == 0 {
		return nil, nil
	}
	emails, err := openAIUsers(ctx, a, "100", false)
	if err != nil {
		return nil, fmt.Errorf("users: %w", err)
	}
	actors := map[actorKey]*models.VendorUsageDay{}
	actorCosts := map[actorKey]*big.Rat{}
	for o, row := range days {
		k := actorKey{kind: models.VendorActorUnattributed}
		switch email := emails[o.user]; {
		case email != "":
			k = actorKey{models.VendorActorUser, fit(email)}
		case o.key != "":
			// Also for a user who is not in the list: one who left, or not a person.
			k = actorKey{models.VendorActorAPIKey, fit(o.key)}
		case o.user != "":
			k = actorKey{models.VendorActorUser, fit(o.user)}
		}
		if actors[k] == nil {
			actors[k] = &models.VendorUsageDay{Product: row.Product, Currency: row.Currency, ActorType: k.kind, Actor: k.actor}
		}
		sum := actors[k]
		for _, n := range []struct{ to, from **int64 }{{&sum.Requests, &row.Requests}, {&sum.InputTokens, &row.InputTokens}, {&sum.OutputTokens, &row.OutputTokens},
			{&sum.CacheReadTokens, &row.CacheReadTokens}, {&sum.CacheWriteTokens, &row.CacheWriteTokens}} {
			if *n.from != nil {
				add(n.to, **n.from)
			}
		}
		if cost := costs[o]; cost != nil {
			if actorCosts[k] == nil {
				actorCosts[k] = new(big.Rat)
			}
			actorCosts[k].Add(actorCosts[k], cost)
		}
	}
	out := make([]models.VendorUsageDay, 0, len(actors))
	for k, row := range actors {
		if cost := actorCosts[k]; cost != nil {
			if row.CostNanos, err = nanos(cost); err != nil {
				return nil, err
			}
		}
		out = append(out, *row)
	}
	return out, nil
}

type openAIUser struct {
	ID    value[string] `json:"id"`
	Email value[string] `json:"email"`
}

// openAIUsers returns the email address of each user, in lower case. A run reads
// them once.
func openAIUsers(ctx context.Context, a *Account, limit string, firstPage bool) (map[string]string, error) {
	if a.users != nil {
		return a.users, nil
	}
	users, after := map[string]string{}, ""
	for range maxPages {
		q := url.Values{"limit": {limit}}
		if after != "" {
			q.Set("after", after)
		}
		body, err := openAIGet(ctx, a, "/v1/organization/users", q)
		if err != nil {
			return nil, err
		}
		var answer struct {
			Data    value[[]openAIUser] `json:"data"`
			HasMore value[bool]         `json:"has_more"`
			LastID  value[string]       `json:"last_id"`
		}
		if err := decode(body, &answer); err != nil {
			return nil, err
		}
		s, before := &shape{}, len(users)
		for _, u := range must(s, answer.Data, "data") {
			users[must(s, u.ID, "id")] = strings.ToLower(strings.TrimSpace(optional(s, u.Email, "email")))
		}
		more := must(s, answer.HasMore, "has_more")
		if after = answer.LastID.v; more && (after == "" || len(users) == before) {
			s.fail("has_more and last_id do not agree")
		}
		if s.err != nil {
			return nil, s.err
		}
		if firstPage {
			return users, nil
		}
		if !more {
			a.users = users
			return users, nil
		}
	}
	return nil, fmt.Errorf("there are more than %d pages", maxPages)
}

type chatGPTRow struct {
	openAIDay
	User  value[string] `json:"user_id"`
	Actor value[struct {
		Email value[string] `json:"email"`
	}] `json:"actor"`
	Clients value[[]struct {
		ID       value[string]      `json:"client_id"`
		Messages value[int64]       `json:"messages"`
		Credits  value[json.Number] `json:"credits"`
		USD      value[json.Number] `json:"cost_usd"`
	}] `json:"clients"`
}

func chatGPTPath(a *Account) string {
	return "/v1/analytics/workspaces/" + url.PathEscape(a.Config[workspaceField]) + "/usage"
}

func chatGPTQuery(day time.Time) url.Values {
	return url.Values{"start_time": {strconv.FormatInt(day.Unix(), 10)}, "end_time": {strconv.FormatInt(day.AddDate(0, 0, 1).Unix(), 10)}, "limit": {"1000"}}
}

// fetchChatGPT reads what each user did with Codex on a day. Credits and USD are
// for separate parts of the use, so a user can have a row of each.
func fetchChatGPT(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error) {
	var out []models.VendorUsageDay
	seen, emails := map[string]bool{}, map[string]bool{}
	err := openAIPages(ctx, a, chatGPTPath(a), chatGPTQuery(day), func(s *shape, r chatGPTRow) {
		r.check(s, day)
		id := must(s, r.User, "user_id")
		if id == "" || seen[id] {
			s.fail("user_id is empty or came twice")
		}
		seen[id] = true
		actor := strings.ToLower(strings.TrimSpace(optional(s, must(s, r.Actor, "actor").Email, "actor.email")))
		if actor == "" {
			actor = id
		}
		var messages int64
		var credits, usd *big.Rat
		codex := map[string]bool{}
		for _, c := range must(s, r.Clients, "clients") {
			client := must(s, c.ID, "clients.client_id")
			if !strings.HasPrefix(client, codexClient) {
				continue
			}
			if codex[client] {
				s.fail("the same client came twice for a user")
			}
			codex[client] = true
			n := must(s, c.Messages, "clients.messages")
			if n < 0 || n > 1e15 {
				s.fail("clients.messages is out of range")
			}
			messages += n
			for _, m := range []struct {
				sum  **big.Rat
				f    value[json.Number]
				name string
			}{{&credits, c.Credits, "clients.credits"}, {&usd, c.USD, "clients.cost_usd"}} {
				if v := optional(s, m.f, m.name); !m.f.null && s.err == nil {
					if *m.sum == nil {
						*m.sum = new(big.Rat)
					}
					(*m.sum).Add(*m.sum, number(s, v, m.name))
				}
			}
		}
		if len(codex) == 0 || s.err != nil {
			return
		}
		if emails[actor] {
			s.fail("two users have the same email address")
		}
		emails[actor] = true
		row := func(currency string, amount *big.Rat) {
			r := models.VendorUsageDay{Product: chatGPTProduct, ActorType: models.VendorActorUser, Actor: fit(actor), Currency: currency}
			if amount != nil {
				var err error
				if r.CostNanos, err = nanos(amount); err != nil {
					s.fail("%s", err)
				}
			}
			out = append(out, r)
		}
		first := len(out)
		if credits != nil || usd == nil {
			row(Credits, credits)
		}
		if usd != nil {
			row("USD", usd)
		}
		out[first].Requests = &messages // once, not for each currency
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// openAIPages calls each for every entry of all pages.
func openAIPages[T any](ctx context.Context, a *Account, path string, q url.Values, each func(*shape, T)) error {
	pages, page := map[string]bool{}, ""
	for range maxPages {
		entries, next, err := openAIPage[T](ctx, a, path, q, page)
		if err != nil {
			return err
		}
		s := &shape{}
		for _, e := range entries {
			if each(s, e); s.err != nil {
				return s.err
			}
		}
		if next == "" {
			return nil
		}
		if pages[next] {
			return errors.New("the answer is not as expected: next_page came before")
		}
		pages[next], page = true, next
	}
	return fmt.Errorf("the day has more than %d pages", maxPages)
}

func openAIPage[T any](ctx context.Context, a *Account, path string, q url.Values, page string) (entries []T, next string, err error) {
	if page != "" {
		q.Set("page", page)
	}
	body, err := openAIGet(ctx, a, path, q)
	if err != nil {
		return nil, "", err
	}
	var answer openAIAnswer[T]
	if err := decode(body, &answer); err != nil {
		return nil, "", err
	}
	s := &shape{}
	entries = must(s, answer.Data, "data")
	more := must(s, answer.HasMore, "has_more")
	next = optional(s, answer.NextPage, "next_page")
	if more != (next != "") {
		s.fail("has_more and next_page do not agree")
	}
	return entries, next, s.err
}

func openAIGet(ctx context.Context, a *Account, path string, q url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL+path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	body, _, err := a.Do(req)
	var status *StatusError
	switch {
	case !errors.As(err, &status):
		return body, err
	case status.Status == http.StatusUnauthorized:
		return nil, fmt.Errorf("OpenAI does not accept the key (%w)", err)
	case status.Status == http.StatusForbidden:
		return nil, fmt.Errorf("the key may not read this (%w)", err)
	}
	return nil, fmt.Errorf("OpenAI answered with an error (%w)", err)
}

// number is a JSON number, which can have an exponent.
func number(s *shape, n json.Number, name string) *big.Rat {
	const most = 1e11
	if f, err := n.Float64(); err == nil && len(n) <= 64 && math.Abs(f) <= most {
		if f == 0 {
			return new(big.Rat) // also what is too small to count
		}
		if r, ok := new(big.Rat).SetString(string(n)); ok {
			return r
		}
	}
	s.fail("%s is not a number in range", name)
	return new(big.Rat)
}

// nanos rounds an amount to the nearest nano of its unit.
func nanos(amount *big.Rat) (*int64, error) {
	n, ok := centsToNanos(new(big.Rat).Mul(amount, big.NewRat(100, 1)))
	if !ok {
		return nil, errors.New("the answer is not as expected: a cost is too large")
	}
	return &n, nil
}
