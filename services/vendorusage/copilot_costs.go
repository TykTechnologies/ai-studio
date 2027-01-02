package vendorusage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// What GitHub bills an organization for Copilot, if the connector may read it.
// GitHub bills the organization and not its users, so each day's amount is shared
// out: seats over their holders, AI credits by what each user used.
const (
	costsField = "costs"
	// gitHubCurrency is what GitHub bills in. Its answers don't name a currency.
	gitHubCurrency = "USD"
	seatsPage      = 100
)

var copilotCosts = Field{
	Key: costsField, Label: "Also read what GitHub bills", Switch: true, Pattern: regexp.MustCompile(`^on\z`),
	Help: "Seats and AI credits in money, shared out over the users. For this, the token also needs the organization permission Administration (read), which only an organization administrator can give. " +
		"It lets the token read much more than costs, such as the settings and members of the organization. Without this setting, the connector works as before. A new connector starts with the costs of about four weeks. If you turn this on later, they start with about the last week.",
}

// copilotSeat is the holder of a seat, whose actor is "" if GitHub names none.
type copilotSeat struct {
	actor string
	plan  string
	since time.Time
}

func copilotCostRows(ctx context.Context, a *Account, day time.Time, use []models.VendorUsageDay) ([]models.VendorUsageDay, error) {
	if a.seats == nil {
		seats, err := copilotSeats(ctx, a)
		if err != nil {
			return nil, fmt.Errorf("seats: %w", err)
		}
		a.seats = &seats // of now: GitHub has no earlier ones
	}
	billed, err := copilotSeatCosts(ctx, a, day)
	if err != nil {
		return nil, fmt.Errorf("billing usage: %w", err)
	}
	seats := map[string]int64{}
	for _, plan := range slices.Sorted(maps.Keys(billed)) {
		var holders []string
		for _, s := range *a.seats {
			if !dayOf(s.since).After(day) && (plan == "" || s.plan == plan) {
				holders = append(holders, s.actor)
			}
		}
		even := make([]int64, len(holders))
		for i := range even {
			even[i] = 1
		}
		Share(seats, billed[plan], holders, even)
	}
	credits, err := copilotCreditCost(ctx, a, day)
	if err != nil {
		return nil, fmt.Errorf("billing of AI credits: %w", err)
	}
	var users []string
	var used []int64
	for _, u := range use {
		if u.CostNanos != nil && *u.CostNanos > 0 {
			users, used = append(users, u.Actor), append(used, *u.CostNanos)
		}
	}
	byUse := map[string]int64{}
	Share(byUse, credits, users, used)
	return append(costRows(models.VendorProductCopilotSeats, seats), costRows(models.VendorProductCopilotCredits, byUse)...), nil
}

// keepSeatHolders leaves the seats of a day with those who have them already, since
// GitHub lists only today's holders. What the seats cost now is shared out as it
// was. Somebody with a seat who had no part gets theirs, and the others share the
// rest: GitHub did not bill their plan yet when the day was read first.
func keepSeatHolders(stored, fetched []models.VendorUsageDay) []models.VendorUsageDay {
	isSeat := func(r models.VendorUsageDay) bool {
		return r.Product == models.VendorProductCopilotSeats && r.CostNanos != nil
	}
	// Somebody can have another user name by now.
	id := func(actor string) string {
		if _, id := splitAccount(actor); id != "" {
			return id
		}
		return actor
	}
	names, had := map[string]string{}, map[string]bool{}
	var rest int64
	for _, r := range fetched {
		if isSeat(r) {
			names[id(r.Actor)] = r.Actor
			rest += *r.CostNanos
		}
	}
	var who []string
	var parts []int64
	for _, r := range stored {
		if !isSeat(r) {
			continue
		}
		if *r.CostNanos < 0 {
			return fetched // no share of anything
		}
		had[id(r.Actor)] = true
		who, parts = append(who, cmp.Or(names[id(r.Actor)], r.Actor)), append(parts, *r.CostNanos)
	}
	if len(who) == 0 {
		return fetched
	}
	var out []models.VendorUsageDay
	seats := map[string]int64{}
	for _, r := range fetched {
		if !isSeat(r) {
			out = append(out, r)
		} else if r.Actor != "" && !had[id(r.Actor)] && *r.CostNanos > 0 {
			seats[r.Actor] = *r.CostNanos
			rest -= *r.CostNanos
		}
	}
	Share(seats, rest, who, parts)
	return append(out, costRows(models.VendorProductCopilotSeats, seats)...)
}

// costRows has no row for nothing. What is nobody's is unattributed.
func costRows(product string, costs map[string]int64) []models.VendorUsageDay {
	var out []models.VendorUsageDay
	for _, actor := range slices.Sorted(maps.Keys(costs)) {
		cost := costs[actor]
		if cost == 0 {
			continue
		}
		row := models.VendorUsageDay{Product: product, ActorType: models.VendorActorUser, Actor: actor, Currency: gitHubCurrency, CostNanos: &cost}
		if actor == "" {
			row.ActorType = models.VendorActorUnattributed
		}
		out = append(out, row)
	}
	return out
}

// Share adds an amount to those in who, by weight, so that the parts are the
// amount exactly. Without anyone it is that of "".
func Share(to map[string]int64, amount int64, who []string, weights []int64) {
	total := new(big.Int)
	for _, w := range weights {
		total.Add(total, big.NewInt(w))
	}
	if total.Sign() <= 0 {
		to[""] += amount
		return
	}
	// Each gets the difference of two rounded running totals.
	sum, before := new(big.Int), int64(0)
	for i, name := range who {
		sum.Add(sum, big.NewInt(weights[i]))
		upTo := new(big.Int).Mul(sum, big.NewInt(amount))
		now := upTo.Quo(upTo, total).Int64()
		to[name] += now - before
		before = now
	}
}

func copilotSeats(ctx context.Context, a *Account) ([]copilotSeat, error) {
	out, seen, read := []copilotSeat{}, map[int64]bool{}, int64(0)
	for page := 1; page <= maxPages; page++ {
		var answer struct {
			Total value[int64] `json:"total_seats"`
			Seats value[[]struct {
				Since    value[time.Time] `json:"created_at"`
				Plan     value[string]    `json:"plan_type"`
				Assignee value[struct {
					ID    value[int64]  `json:"id"`
					Login value[string] `json:"login"`
				}] `json:"assignee"`
			}] `json:"seats"`
		}
		q := url.Values{"per_page": {strconv.Itoa(seatsPage)}, "page": {strconv.Itoa(page)}}
		if err := gitHubBilling(ctx, a, "/orgs/%s/copilot/billing/seats", q, &answer); err != nil {
			return nil, err
		}
		s := &shape{}
		total, seats := must(s, answer.Total, "total_seats"), must(s, answer.Seats, "seats")
		for _, seat := range seats {
			holder := copilotSeat{since: must(s, seat.Since, "seats.created_at"), plan: strings.ToLower(must(s, seat.Plan, "seats.plan_type"))}
			if who := optional(s, seat.Assignee, "seats.assignee"); !seat.Assignee.null {
				id, login := must(s, who.ID, "seats.assignee.id"), must(s, who.Login, "seats.assignee.login")
				if id <= 0 || login == "" || strings.Contains(login, accountMark) {
					s.fail("seats.assignee is not a user")
				}
				if seen[id] {
					continue // moved to another page meanwhile
				}
				seen[id] = true
				holder.actor = fit(accountActor(login, id))
			}
			out = append(out, holder)
		}
		if s.err != nil {
			return nil, s.err
		}
		if read += int64(len(seats)); read >= total {
			slices.SortFunc(out, func(a, b copilotSeat) int { return cmp.Compare(a.actor, b.actor) })
			return out, nil
		}
		if len(seats) == 0 {
			return nil, errors.New("the answer is not as expected: there are fewer seats than total_seats")
		}
	}
	return nil, fmt.Errorf("there are more than %d pages", maxPages)
}

type gitHubBilled struct {
	Date    value[string]      `json:"date"`
	Product value[string]      `json:"product"`
	SKU     value[string]      `json:"sku"`
	Unit    value[string]      `json:"unitType"`
	Net     value[json.Number] `json:"netAmount"`
}

func (b gitHubBilled) copilot(s *shape) bool {
	return strings.EqualFold(must(s, b.Product, "usageItems.product"), copilotProduct)
}

func billedOn(day time.Time) url.Values {
	y, m, d := day.Date()
	return url.Values{"year": {strconv.Itoa(y)}, "month": {strconv.Itoa(int(m))}, "day": {strconv.Itoa(d)}}
}

// copilotSeatCosts is what the seats of each plan cost on a day, after discounts.
// "" is a plan that is not known. The answer has all products of GitHub, with
// names of repositories, of which nothing is kept.
func copilotSeatCosts(ctx context.Context, a *Account, day time.Time) (map[string]int64, error) {
	var answer struct {
		Items value[[]gitHubBilled] `json:"usageItems"`
	}
	if err := gitHubBilling(ctx, a, "/organizations/%s/settings/billing/usage", billedOn(day), &answer); err != nil {
		return nil, err
	}
	s, sums := &shape{}, map[string]*big.Rat{}
	for _, item := range must(s, answer.Items, "usageItems") {
		if !item.copilot(s) || !strings.HasPrefix(must(s, item.Date, "usageItems.date"), day.Format(time.DateOnly)) {
			continue
		}
		// AI credits have a report of their own, and must not count twice.
		if unit := must(s, item.Unit, "usageItems.unitType"); !strings.EqualFold(strings.ReplaceAll(unit, "-", ""), "UserMonths") {
			continue
		}
		plan, sku := "", strings.ToLower(must(s, item.SKU, "usageItems.sku"))
		for _, p := range []string{"business", "enterprise"} {
			if strings.Contains(sku, p) {
				plan = p
			}
		}
		if sums[plan] == nil {
			sums[plan] = new(big.Rat)
		}
		sums[plan].Add(sums[plan], number(s, must(s, item.Net, "usageItems.netAmount"), "usageItems.netAmount"))
	}
	if s.err != nil {
		return nil, s.err
	}
	out := map[string]int64{}
	for plan, sum := range sums {
		n, err := nanos(sum)
		if err != nil {
			return nil, err
		}
		out[plan] = *n
	}
	return out, nil
}

// copilotCreditCost is what the organization's AI credits of a day cost, after
// discounts.
func copilotCreditCost(ctx context.Context, a *Account, day time.Time) (int64, error) {
	var answer struct {
		Period value[struct {
			Year  value[int] `json:"year"`
			Month value[int] `json:"month"`
			Day   value[int] `json:"day"`
		}] `json:"timePeriod"`
		Items value[[]gitHubBilled] `json:"usageItems"`
	}
	if err := gitHubBilling(ctx, a, "/organizations/%s/settings/billing/ai_credit/usage", billedOn(day), &answer); err != nil {
		return 0, err
	}
	s, sum := &shape{}, new(big.Rat)
	// The rows have no date.
	of := must(s, answer.Period, "timePeriod")
	y, m, d := day.Date()
	if must(s, of.Year, "timePeriod.year") != y || must(s, of.Month, "timePeriod.month") != int(m) || must(s, of.Day, "timePeriod.day") != d {
		s.fail("the costs are not of the day that was asked for")
	}
	for _, item := range must(s, answer.Items, "usageItems") {
		if item.copilot(s) {
			sum.Add(sum, number(s, must(s, item.Net, "usageItems.netAmount"), "usageItems.netAmount"))
		}
	}
	if s.err != nil {
		return 0, s.err
	}
	n, err := nanos(sum)
	if err != nil {
		return 0, err
	}
	return *n, nil
}

func gitHubBilling(ctx context.Context, a *Account, path string, q url.Values, answer any) error {
	body, err := gitHubGet(ctx, a, path, q, `there is no such organization, or the token may not read what GitHub bills it. For that it needs the organization permission Administration (read). To import without costs, turn off "`+copilotCosts.Label+`"`)
	if err != nil {
		return err
	}
	return decode(body, answer)
}
