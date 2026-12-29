package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrInvalidIdentityBudget marks a refused identity budget.
var ErrInvalidIdentityBudget = errors.New("invalid budget")

// ErrIdentityBudgetNotFound: the user or agent type has no budget, or there
// is no such user.
var ErrIdentityBudgetNotFound = errors.New("not found")

// maxAgentTypeKey is the length of apps.agent_type.
const maxAgentTypeKey = 64

// IdentityBudgetView is the budget of one signed-in user or one agent type
// (models.IdentityBudget) with its spend this period.
type IdentityBudgetView struct {
	// Scope is user or agent_type.
	Scope string `json:"scope"`
	// Key is the user id or the agent type id.
	Key string `json:"key"`
	// Name is the user's name (or email) or the agent type's name; empty
	// when Studio has none for the key.
	Name string `json:"name"`
	// Amount is the budget per period; 0 allows nothing.
	Amount float64 `json:"amount"`
	// BudgetPeriod is monthly, weekly or daily.
	BudgetPeriod    string     `json:"budget_period"`
	BudgetStartDate *time.Time `json:"budget_start_date" extensions:"x-nullable"`
	PeriodStart     time.Time  `json:"period_start"`
	// PeriodEnd is the start of the next period.
	PeriodEnd time.Time `json:"period_end"`
	// CurrentUsage is the spend this period, in Currency. It is 0 when the
	// period mixes currencies: MixedCurrencySpend then has the spend of each.
	CurrentUsage       float64            `json:"current_usage"`
	Percentage         *float64           `json:"percentage" extensions:"x-nullable"`
	Currency           string             `json:"currency,omitempty"`
	MixedCurrencySpend map[string]float64 `json:"mixed_currency_spend,omitempty"`
	// Blocked says that Microgateways refuse its requests: the budget is 0,
	// spent, or its spend mixes currencies.
	Blocked bool `json:"blocked"`
}

// IdentityBudgetInput sets a budget.
type IdentityBudgetInput struct {
	Amount          float64
	BudgetPeriod    string
	BudgetStartDate *time.Time
}

// ListIdentityBudgets returns every budget per signed-in user and per agent
// type with its spend this period.
func (s *Service) ListIdentityBudgets(ctx context.Context) ([]IdentityBudgetView, error) {
	db := s.DB.WithContext(ctx)
	rows, err := models.ListIdentityBudgets(db)
	if err != nil {
		return nil, err
	}
	return identityBudgetViews(db, rows, time.Now())
}

// SetIdentityBudget creates or replaces the budget of scope and key.
// Microgateways get it with the next budget sync.
func (s *Service) SetIdentityBudget(ctx context.Context, scope, key string, in IdentityBudgetInput) (*IdentityBudgetView, error) {
	db := s.DB.WithContext(ctx)
	key, err := identityBudgetKey(scope, key)
	if err != nil {
		return nil, err
	}
	if in.Amount < 0 || math.IsNaN(in.Amount) || math.IsInf(in.Amount, 0) {
		return nil, fmt.Errorf("%w: amount must be 0 or more", ErrInvalidIdentityBudget)
	}
	kind, err := budget.ParsePeriodKind(in.BudgetPeriod)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidIdentityBudget, err)
	}
	row := models.IdentityBudget{Scope: scope, Key: key, Amount: in.Amount, BudgetPeriod: string(kind), BudgetStartDate: in.BudgetStartDate}
	err = db.Transaction(func(tx *gorm.DB) error {
		if scope == models.IdentityBudgetUser {
			var n int64
			if err := tx.Model(&models.User{}).Where("id = ?", key).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("user %s: %w", key, ErrIdentityBudgetNotFound)
			}
		}
		return models.SaveIdentityBudget(tx, &row)
	})
	if err != nil {
		return nil, err
	}
	views, err := identityBudgetViews(db, []models.IdentityBudget{row}, time.Now())
	if err != nil {
		return nil, err
	}
	return &views[0], nil
}

// DeleteIdentityBudget removes the budget of scope and key. Microgateways
// lift a block it caused with the next budget sync.
func (s *Service) DeleteIdentityBudget(ctx context.Context, scope, key string) error {
	key, err := identityBudgetKey(scope, key)
	if err != nil {
		return err
	}
	found, err := models.DeleteIdentityBudget(s.DB.WithContext(ctx), scope, key)
	if err == nil && !found {
		err = fmt.Errorf("budget: %w", ErrIdentityBudgetNotFound)
	}
	return err
}

// IdentityBudgetID returns the id of the budget of scope and key.
func (s *Service) IdentityBudgetID(ctx context.Context, scope, key string) (uint, error) {
	key, err := identityBudgetKey(scope, key)
	if err != nil {
		return 0, err
	}
	b, err := models.GetIdentityBudget(s.DB.WithContext(ctx), scope, key)
	if err != nil {
		return 0, err
	}
	if b == nil {
		return 0, fmt.Errorf("budget: %w", ErrIdentityBudgetNotFound)
	}
	return b.ID, nil
}

// identityBudgetKey checks scope and key and returns the key as stored. An
// agent type is matched as it is written on the agent, which is free text.
func identityBudgetKey(scope, key string) (string, error) {
	switch scope {
	case models.IdentityBudgetUser:
		id, err := strconv.ParseUint(key, 10, 32)
		if err != nil || id == 0 {
			return "", fmt.Errorf("%w: a user budget's key is the user's id", ErrInvalidIdentityBudget)
		}
		return strconv.FormatUint(id, 10), nil
	case models.IdentityBudgetAgentType:
		if key == "" || strings.TrimSpace(key) != key || utf8.RuneCountInString(key) > maxAgentTypeKey {
			return "", fmt.Errorf("%w: an agent type is 1 to %d characters, without spaces around it", ErrInvalidIdentityBudget, maxAgentTypeKey)
		}
		return key, nil
	}
	return "", fmt.Errorf("%w: scope must be %s or %s", ErrInvalidIdentityBudget, models.IdentityBudgetUser, models.IdentityBudgetAgentType)
}

func identityBudgetViews(db *gorm.DB, rows []models.IdentityBudget, now time.Time) ([]IdentityBudgetView, error) {
	names, err := identityBudgetNames(db, rows)
	if err != nil {
		return nil, err
	}
	spend, err := identityBudgetSpend(db, rows, now)
	if err != nil {
		return nil, err
	}
	out := make([]IdentityBudgetView, len(rows))
	for i, r := range rows {
		kind := budget.PeriodKind(r.BudgetPeriod)
		start, end := identityBudgetPeriod(r, now)
		id := identityBudgetID{r.Scope, r.Key}
		v := IdentityBudgetView{Scope: r.Scope, Key: r.Key, Name: names[id], Amount: r.Amount, BudgetPeriod: string(kind.Effective()),
			BudgetStartDate: r.BudgetStartDate, PeriodStart: start, PeriodEnd: end}
		v.Currency, v.CurrentUsage, v.MixedCurrencySpend = budget.SplitCurrency(spend[id])
		mixed := len(v.MixedCurrencySpend) > 0
		if r.Amount > 0 && !mixed {
			p := v.CurrentUsage / r.Amount * 100
			v.Percentage = &p
		}
		v.Blocked = mixed || r.Amount <= 0 || v.CurrentUsage >= r.Amount
		out[i] = v
	}
	return out, nil
}

// identityBudgetPeriod is the current period of b, as the budget sync keeps
// it, with end the start of the next one.
func identityBudgetPeriod(b models.IdentityBudget, now time.Time) (start, end time.Time) {
	start, last := budget.SyncPeriod(budget.PeriodKind(b.BudgetPeriod), b.BudgetStartDate, now)
	return start, last.Add(time.Second)
}

type identityBudgetID struct{ scope, key string }

// columnKeys are keys as values of the column that holds them: ids for
// users, text for agent types.
func columnKeys(scope string, keys []string) any {
	if scope != models.IdentityBudgetUser {
		return keys
	}
	ids := make([]uint64, 0, len(keys))
	for _, k := range keys {
		if id, err := strconv.ParseUint(k, 10, 32); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// identityBudgetChunk bounds an IN list.
const identityBudgetChunk = 500

func identityBudgetNames(db *gorm.DB, rows []models.IdentityBudget) (map[identityBudgetID]string, error) {
	keys := map[string][]string{}
	for _, r := range rows {
		keys[r.Scope] = append(keys[r.Scope], r.Key)
	}
	out := make(map[identityBudgetID]string, len(rows))
	for list := keys[models.IdentityBudgetUser]; len(list) > 0; {
		chunk := list[:min(identityBudgetChunk, len(list))]
		list = list[len(chunk):]
		var users []models.User
		if err := db.Select("id", "name", "email").Where("id IN ?", columnKeys(models.IdentityBudgetUser, chunk)).Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			name := u.Name
			if name == "" {
				name = u.Email
			}
			out[identityBudgetID{models.IdentityBudgetUser, strconv.FormatUint(uint64(u.ID), 10)}] = name
		}
	}
	for list := keys[models.IdentityBudgetAgentType]; len(list) > 0; {
		chunk := list[:min(identityBudgetChunk, len(list))]
		list = list[len(chunk):]
		var types []models.CatalogAgentType
		if err := db.Select("id", "name").Where("id IN ?", chunk).Find(&types).Error; err != nil {
			return nil, err
		}
		for _, t := range types {
			out[identityBudgetID{models.IdentityBudgetAgentType, t.ID}] = t.Name
		}
	}
	return out, nil
}

// identityBudgetSpend sums, in dollars by currency, what each budget's user
// or agent type spent this period: the rows the budget sync counts. One
// query per scope, period and chunk of keys.
func identityBudgetSpend(db *gorm.DB, rows []models.IdentityBudget, now time.Time) (map[identityBudgetID]map[string]float64, error) {
	type window struct {
		scope      string
		start, end int64
	}
	groups := map[window][]string{}
	for _, r := range rows {
		start, end := identityBudgetPeriod(r, now)
		w := window{r.Scope, start.Unix(), end.Unix()}
		groups[w] = append(groups[w], r.Key)
	}
	out := make(map[identityBudgetID]map[string]float64, len(rows))
	for w, keys := range groups {
		column, where := models.IdentityBudgetRecords(w.scope)
		for len(keys) > 0 {
			chunk := keys[:min(identityBudgetChunk, len(keys))]
			keys = keys[len(chunk):]
			var sums []struct {
				OwnerID  string
				Currency string
				Spent    float64
			}
			if err := db.Model(&models.LLMChatRecord{}).
				Select(column+" AS owner_id, "+budget.CurrencySQL+" AS currency, COALESCE(SUM(cost), 0) AS spent").
				Where("time_stamp >= ? AND time_stamp < ?", time.Unix(w.start, 0).UTC(), time.Unix(w.end, 0).UTC()).
				Where(where).Where(column+" IN ?", columnKeys(w.scope, chunk)).
				Group(column + ", " + budget.CurrencySQL).Scan(&sums).Error; err != nil {
				return nil, err
			}
			for _, s := range sums {
				id := identityBudgetID{w.scope, s.OwnerID}
				out[id] = budget.AddCurrencies(out[id], map[string]float64{s.Currency: s.Spent / 10000.0})
			}
		}
	}
	return out, nil
}
