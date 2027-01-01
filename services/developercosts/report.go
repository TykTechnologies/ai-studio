package developercosts

import (
	"cmp"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Amounts are nano units by currency. They are never added across currencies. An
// int64 would end at 9.2 billion units, which a company can reach in currencies such
// as IDR or VND. Below 9 million units, they are exact.
type Amounts map[string]float64

func (a *Amounts) add(currency string, nanos float64) {
	if *a == nil {
		*a = Amounts{}
	}
	(*a)[currency] += nanos
}

func (a *Amounts) addAll(b Amounts) {
	for currency, nanos := range b {
		a.add(currency, nanos)
	}
}

// Costs are what someone's coding agents cost.
type Costs struct {
	// Gateway is what went through gateways.
	Gateway Amounts
	// Billed is what vendors bill beside that: seats, and use on their plans.
	Billed Amounts
	// API is what vendors report of use with their API keys. A gateway's own key
	// can be among those, whose calls are in Gateway already, so it is not in
	// Total.
	API Amounts
	// Credits are quantities in a vendor's own unit, by vendor. They are not money.
	Credits Amounts
}

// Total is Gateway and Billed.
func (c *Costs) Total() Amounts {
	var out Amounts
	out.addAll(c.Gateway)
	out.addAll(c.Billed)
	return out
}

func (c *Costs) add(o *Costs) {
	c.Gateway.addAll(o.Gateway)
	c.Billed.addAll(o.Billed)
	c.API.addAll(o.API)
	c.Credits.addAll(o.Credits)
}

// addVendor adds what a vendor reports in one currency.
func (c *Costs) addVendor(vendor, currency string, nanos float64) {
	v, _ := vendorusage.ByID(vendor)
	switch {
	case currency == vendorusage.Credits:
		c.Credits.add(vendor, nanos)
	case v.APICost:
		c.API.add(currency, nanos)
	default:
		c.Billed.add(currency, nanos)
	}
}

// Developer is a live Studio user with costs. TeamID is the team that pays for the
// user (models.ResolveBudgetTeams), 0 for none.
type Developer struct {
	UserID      uint
	Name, Email string
	TeamID      uint
	Costs
}

// Team is the costs of a team's users. ID is 0 for those without one.
type Team struct {
	ID    uint
	Name  string
	Users int
	Costs
}

// Kinds of Nobody.
const (
	NobodyActor       = "actor"        // a vendor's user or key that is no Studio user's
	NobodyDeleted     = "deleted"      // deleted users, together
	NobodyNoUser      = "no_user"      // calls through a gateway without a user
	NobodyUnusedSeats = "unused_seats" // seats that no user is known for
	NobodyUnnamed     = "unnamed"      // the vendor does not say whose it is
)

// Nobody is who has costs without being a live Studio user. Vendor is set except
// for deleted users and calls without a user, and ActorType and Actor for
// NobodyActor only (see models.VendorUsageDay).
type Nobody struct{ Kind, Vendor, ActorType, Actor string }

// Unmatched are the costs of Nobody.
type Unmatched struct {
	Nobody
	Costs
}

// Progress is how far the gateways' costs are counted.
type Progress struct {
	// From is the first day that is counted, and At when new calls were last
	// counted. Both are nil before the first time.
	From, At *time.Time
	// Filled is false until the calls from before the upgrade are counted.
	// Recounting: those from before From still have the costs of older prices.
	Filled, Recounting bool
}

// Report is what coding agents cost in a range of UTC days. Total is the sum of
// Developers and Unmatched, and Teams have the same as Developers.
type Report struct {
	Developers []Developer
	Teams      []Team
	Unmatched  []Unmatched
	Total      Costs
	Progress   Progress
}

// ReadProgress returns how far the gateways' costs are counted.
func ReadProgress(db *gorm.DB, today time.Time) (Progress, error) {
	var st []models.AgentSpendState
	if err := db.Limit(1).Find(&st, models.AgentSpendStateID).Error; err != nil || len(st) == 0 || st[0].CountedFrom == nil {
		return Progress{}, err
	}
	from := models.UTCDay(*st[0].CountedFrom)
	back := !from.After(oldest(today))
	return Progress{From: &from, At: st[0].CountedAt, Filled: st[0].FilledAt != nil, Recounting: st[0].FilledAt != nil && !back}, nil
}

// Read makes the report of the UTC days in [from, to). Seats cost nothing after
// today.
func Read(db *gorm.DB, from, to, today time.Time) (*Report, error) {
	b := &builder{db: db, from: from, to: to, users: map[uint]*Costs{}, nobody: map[Nobody]*Costs{}}
	progress, err := ReadProgress(db, today)
	if err != nil {
		return nil, err
	}
	if err := b.gateway(); err != nil {
		return nil, err
	}
	if err := b.vendors(); err != nil {
		return nil, err
	}
	seats, err := seatCosts(db, from, to, today)
	if err != nil {
		return nil, err
	}
	for _, s := range seats {
		b.of(s.user, s.nobody).Billed.add(s.Currency, float64(s.Nanos))
	}
	r, err := b.report()
	if err != nil {
		return nil, err
	}
	r.Progress = progress
	return r, nil
}

type builder struct {
	db       *gorm.DB
	from, to time.Time
	users    map[uint]*Costs // of a Studio user, who can be deleted
	nobody   map[Nobody]*Costs
}

// of returns the costs of a user, or of who if user is 0.
func (b *builder) of(user uint, who Nobody) *Costs {
	if user != 0 {
		if b.users[user] == nil {
			b.users[user] = &Costs{}
		}
		return b.users[user]
	}
	if b.nobody[who] == nil {
		b.nobody[who] = &Costs{}
	}
	return b.nobody[who]
}

// gatewayNanos converts a cost of the chat records, or a sum of them. An edge's can
// be anything; what no sum could hold counts as 0.
func gatewayNanos(cost float64) float64 {
	n := math.Round(cost * 1e5)
	if !(math.Abs(n) < 1e300) { // NaN too
		return 0
	}
	return n
}

func (b *builder) gateway() error {
	var rows []models.AgentSpendDay
	if err := b.db.Model(&models.AgentSpendDay{}).Select("user_id, currency, SUM(cost) AS cost").
		Where("day >= ? AND day < ?", b.from, b.to).Group("user_id, currency").Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		b.of(row.UserID, Nobody{Kind: NobodyNoUser}).Gateway.add(row.Currency, gatewayNanos(row.Cost))
	}
	return nil
}

// vendorRow is what an actor cost at a vendor, on Day or, if that is zero, in all.
type vendorRow struct {
	Vendor, ActorType, Actor, Currency string
	Day                                time.Time
	Nanos                              int64
}

func (r *vendorRow) who() Nobody {
	if r.ActorType == models.VendorActorUnattributed {
		return Nobody{Kind: NobodyUnnamed, Vendor: r.Vendor}
	}
	return Nobody{Kind: NobodyActor, Vendor: r.Vendor, ActorType: r.ActorType, Actor: r.Actor}
}

func (b *builder) vendors() error {
	const columns, sum = "vendor, actor_type, actor, currency", ", CAST(SUM(cost_nanos) AS BIGINT) AS nanos"
	query := func() *gorm.DB {
		return b.db.Model(&models.VendorUsageDay{}).Where("day >= ? AND day < ? AND cost_nanos IS NOT NULL", b.from, b.to)
	}
	var rows []vendorRow
	if err := query().Select(columns + sum).Group(columns).Find(&rows).Error; err != nil {
		return err
	}
	actors := map[string][]string{} // by vendor
	for _, r := range rows {
		if r.ActorType == models.VendorActorUser {
			actors[r.Vendor] = append(actors[r.Vendor], r.Actor)
		}
	}
	people, last := map[string]*vendorusage.People{}, b.to.AddDate(0, 0, -1)
	// An address can have passed from a deleted account to another one within the
	// range. Those rows are read by day.
	passed := map[string]map[string]bool{}
	for vendor, all := range actors {
		slices.Sort(all)
		all = slices.Compact(all)
		p, err := vendorusage.LoadPeople(b.db, vendor, all)
		if err != nil {
			return err
		}
		people[vendor], passed[vendor] = p, map[string]bool{}
		var some []string
		for _, actor := range all {
			if gone, ok := p.Until(actor); ok && !gone.Before(b.from) && gone.Before(last) {
				some = append(some, actor)
				passed[vendor][actor] = true
			}
		}
		for chunk := range slices.Chunk(some, 500) {
			var days []vendorRow
			if err := query().Where("vendor = ? AND actor_type = ? AND actor IN ?", vendor, models.VendorActorUser, chunk).
				Select(columns + ", day" + sum).Group(columns + ", day").Find(&days).Error; err != nil {
				return err
			}
			rows = append(rows, days...)
		}
	}
	for _, r := range rows {
		day, user := r.Day, uint(0)
		if r.ActorType == models.VendorActorUser {
			if day.IsZero() {
				if passed[r.Vendor][r.Actor] {
					continue
				}
				day = last
			}
			user = people[r.Vendor].UserID(r.Actor, day)
		}
		b.of(user, r.who()).addVendor(r.Vendor, r.Currency, float64(r.Nanos))
	}
	return nil
}

// report puts the names to the costs.
func (b *builder) report() (*Report, error) {
	ids := make([]uint, 0, len(b.users))
	for id := range b.users {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	live := map[uint]models.User{}
	for some := range slices.Chunk(ids, 500) {
		var users []models.User
		if err := b.db.Select("id", "name", "email").Where("id IN ?", some).Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			live[u.ID] = u
		}
	}
	for _, id := range ids {
		if _, ok := live[id]; !ok {
			b.of(0, Nobody{Kind: NobodyDeleted}).add(b.users[id])
		}
	}
	ids = slices.DeleteFunc(ids, func(id uint) bool { _, ok := live[id]; return !ok })
	teamOf, err := models.ResolveBudgetTeams(b.db, ids)
	if err != nil {
		return nil, err
	}
	r, teams := &Report{}, map[uint]*Team{}
	for _, id := range ids {
		u, team := live[id], uint(0)
		if t := teamOf[id]; t != nil {
			team = *t
		}
		r.Developers = append(r.Developers, Developer{UserID: id, Name: u.Name, Email: u.Email, TeamID: team, Costs: *b.users[id]})
		if teams[team] == nil {
			teams[team] = &Team{ID: team}
		}
		teams[team].Users++
		teams[team].add(b.users[id])
		r.Total.add(b.users[id])
	}
	var groups []models.Group
	if err := b.db.Select("id", "name").Find(&groups).Error; err != nil {
		return nil, err
	}
	for _, g := range groups {
		if teams[g.ID] != nil {
			teams[g.ID].Name = g.Name
		}
	}
	for _, t := range teams {
		r.Teams = append(r.Teams, *t)
	}
	for who, costs := range b.nobody {
		r.Unmatched = append(r.Unmatched, Unmatched{Nobody: who, Costs: *costs})
		r.Total.add(costs)
	}
	by := mostFirst(r.Total)
	slices.SortFunc(r.Developers, func(a, b Developer) int {
		return cmp.Or(by(&a.Costs, &b.Costs), strings.Compare(a.Name, b.Name), cmp.Compare(a.UserID, b.UserID))
	})
	slices.SortFunc(r.Teams, func(a, b Team) int {
		return cmp.Or(by(&a.Costs, &b.Costs), strings.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(r.Unmatched, func(a, b Unmatched) int {
		return cmp.Or(by(&a.Costs, &b.Costs), strings.Compare(a.Kind, b.Kind), strings.Compare(a.Vendor, b.Vendor), strings.Compare(a.ActorType, b.ActorType), strings.Compare(a.Actor, b.Actor))
	})
	return r, nil
}

// Currencies are those of amounts, US dollars first.
func (a Amounts) Currencies() []string {
	out := make([]string, 0, len(a))
	for currency := range a {
		out = append(out, currency)
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(btoi(b == "USD"), btoi(a == "USD")), strings.Compare(a, b))
	})
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// mostFirst orders by the total in the first currency of all, then in the next,
// and then by what is not in the total.
func mostFirst(all Costs) func(a, b *Costs) int {
	total, api := all.Total().Currencies(), all.API.Currencies()
	return func(a, b *Costs) int {
		for _, currency := range total {
			if c := cmp.Compare(b.Gateway[currency]+b.Billed[currency], a.Gateway[currency]+a.Billed[currency]); c != 0 {
				return c
			}
		}
		for _, currency := range api {
			if c := cmp.Compare(b.API[currency], a.API[currency]); c != 0 {
				return c
			}
		}
		return 0
	}
}

// ProductSeat is the Row.Product of a seat at the price an administrator entered.
const ProductSeat = "seat"

// Row is one line of what makes up someone's costs.
type Row struct {
	// Day is the UTC day, or for ProductSeat the first of the days in a month.
	Day time.Time
	// Vendor is "" for calls through a gateway.
	Vendor, Product, Currency           string
	Requests, InputTokens, OutputTokens *int64
	// Nanos is nil if the vendor reports no cost.
	Nanos *int64
}

// InTotal is whether the row is in Costs.Total.
func (r *Row) InTotal() bool {
	v, _ := vendorusage.ByID(r.Vendor)
	return r.Nanos != nil && r.Currency != vendorusage.Credits && (r.Product == ProductSeat || !v.APICost)
}

// Calculated is whether the row is a part of what the vendor bills for all.
func (r *Row) Calculated() bool {
	return r.Product == ProductSeat || slices.Contains(models.VendorCostProducts, r.Product)
}

type seatRow struct {
	Day              time.Time
	Vendor, Currency string
	Nanos            int64
	user             uint
	nobody           Nobody
}

// seatCosts shares out what seats cost at the prices that administrators entered,
// one row per month, price and person. Each user who was active at the vendor in the
// month gets one seat, and what is left is NobodyUnusedSeats. With more users than
// seats, they share all of it. If the vendor's reports do not tell who uses a seat
// (Vendor.SeatNote), all of it is NobodyUnusedSeats.
func seatCosts(db *gorm.DB, from, to, today time.Time) ([]seatRow, error) {
	if tomorrow := models.UTCDay(today).AddDate(0, 0, 1); to.After(tomorrow) {
		to = tomorrow
	}
	var prices []models.VendorSeatPrice
	if err := db.Order("vendor, valid_from").Find(&prices).Error; err != nil {
		return nil, err
	}
	var out []seatRow
	active := map[string]map[time.Time]*monthUsers{} // by vendor and month
	for i, p := range prices {
		vendor, _ := vendorusage.ByID(p.Vendor)
		start, end := latest(models.UTCDay(p.ValidFrom), from), to
		if i+1 < len(prices) && prices[i+1].Vendor == p.Vendor {
			end = earliest(end, models.UTCDay(prices[i+1].ValidFrom))
		}
		for start.Before(end) {
			month := monthOf(start)
			next := month.AddDate(0, 1, 0)
			stop := earliest(end, next)
			amount := partOfMonth(p.PriceNanos, p.Seats, start.Day()-1, dayInMonth(month, stop), dayInMonth(month, next))
			if amount != 0 {
				if active[p.Vendor] == nil && vendor.SeatNote == "" {
					users, err := activeUsers(db, p.Vendor, from, to)
					if err != nil {
						return nil, err
					}
					active[p.Vendor] = users
				}
				out = append(out, active[p.Vendor][month].share(p, start, amount)...)
			}
			start = stop
		}
	}
	return out, nil
}

func monthOf(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func dayInMonth(month, day time.Time) int { return int(day.Sub(month) / (24 * time.Hour)) }

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// partOfMonth is what seats cost on the days [from, to) of a month of so many
// days. The parts of a month add up to its price exactly.
func partOfMonth(price int64, seats, from, to, days int) int64 {
	until := func(day int) int64 {
		n := new(big.Int).Mul(big.NewInt(price), big.NewInt(int64(seats)))
		n.Mul(n, big.NewInt(int64(day)))
		return n.Quo(n, big.NewInt(int64(days))).Int64()
	}
	return until(to) - until(from)
}

// monthUsers are a vendor's active users in a month, nil for none.
type monthUsers struct {
	actors []string
	users  map[string]uint // the Studio user of each, 0 for none
}

// activeUsers returns the active users of the whole months that [from, to) is in.
func activeUsers(db *gorm.DB, vendor string, from, to time.Time) (map[time.Time]*monthUsers, error) {
	const month = "SUBSTR(CAST(day AS TEXT), 1, 7)"
	var rows []struct{ Actor, Last string }
	if err := db.Model(&models.VendorUsageDay{}).Select("actor, MAX(CAST(day AS TEXT)) AS last").
		Where("vendor = ? AND actor_type = ? AND day >= ? AND day < ? AND product NOT IN ?", vendor, models.VendorActorUser,
			monthOf(from), monthOf(to.AddDate(0, 0, -1)).AddDate(0, 1, 0), models.VendorCostProducts).
		Group("actor, " + month).Order("actor").Find(&rows).Error; err != nil {
		return nil, err
	}
	actors := make([]string, len(rows))
	for i, r := range rows {
		actors[i] = r.Actor
	}
	people, err := vendorusage.LoadPeople(db, vendor, slices.Compact(actors))
	if err != nil {
		return nil, err
	}
	out := map[time.Time]*monthUsers{}
	for _, r := range rows {
		last, err := time.Parse(time.DateOnly, r.Last[:min(len(r.Last), len(time.DateOnly))])
		if err != nil {
			return nil, err
		}
		m := out[monthOf(last)]
		if m == nil {
			m = &monthUsers{users: map[string]uint{}}
			out[monthOf(last)] = m
		}
		m.actors = append(m.actors, r.Actor)
		m.users[r.Actor] = people.UserID(r.Actor, last)
	}
	return out, nil
}

func (m *monthUsers) share(p models.VendorSeatPrice, day time.Time, amount int64) []seatRow {
	if m == nil {
		m = &monthUsers{}
	}
	who := append(slices.Clone(m.actors), "") // "" is nobody
	weights := make([]int64, len(who))
	for i := range m.actors {
		weights[i] = 1
	}
	weights[len(m.actors)] = int64(max(p.Seats-len(m.actors), 0))
	parts := map[string]int64{}
	vendorusage.Share(parts, amount, who, weights)
	var out []seatRow
	for _, actor := range who {
		if parts[actor] == 0 {
			continue
		}
		row := seatRow{Day: day, Vendor: p.Vendor, Currency: p.Currency, Nanos: parts[actor], user: m.users[actor],
			nobody: Nobody{Kind: NobodyActor, Vendor: p.Vendor, ActorType: models.VendorActorUser, Actor: actor}}
		if actor == "" {
			row.nobody = Nobody{Kind: NobodyUnusedSeats, Vendor: p.Vendor}
		}
		out = append(out, row)
	}
	return out
}

// maxRowNanos is about the most that an int64 holds. What someone costs in a day is
// far below it in any currency.
const maxRowNanos = 9.2e18

// UserRows returns what makes up a live user's costs in [from, to), newest first.
// It is a few lines for each day at most.
func UserRows(db *gorm.DB, user *models.User, from, to, today time.Time) ([]Row, error) {
	var spent []models.AgentSpendDay
	if err := db.Where("user_id = ? AND day >= ? AND day < ?", user.ID, from, to).Find(&spent).Error; err != nil {
		return nil, err
	}
	var out []Row
	for _, s := range spent {
		nanos := int64(max(min(gatewayNanos(s.Cost), maxRowNanos), -maxRowNanos))
		out = append(out, Row{Day: models.UTCDay(s.Day), Currency: s.Currency, Requests: &s.Requests, Nanos: &nanos})
	}
	mine, err := vendorusage.OfUser(db, user)
	if err != nil {
		return nil, err
	}
	imported, err := vendorRows(db, mine, user.ID, from, to, today, func(s *seatRow) bool { return s.user == user.ID })
	if err != nil {
		return nil, err
	}
	return newestFirst(append(out, imported...)), nil
}

// UnmatchedRows is UserRows for a NobodyActor.
func UnmatchedRows(db *gorm.DB, who Nobody, from, to, today time.Time) ([]Row, error) {
	theirs := db.Where("vendor = ? AND actor_type = ? AND actor = ?", who.Vendor, who.ActorType, who.Actor)
	out, err := vendorRows(db, theirs, 0, from, to, today, func(s *seatRow) bool { return s.user == 0 && s.nobody == who })
	return newestFirst(out), err
}

// vendorRows are what vendors report of a user, or of 0 for nobody, among the rows
// that a condition finds, and the seats.
func vendorRows(db, among *gorm.DB, user uint, from, to, today time.Time, seat func(*seatRow) bool) ([]Row, error) {
	var found []models.VendorUsageDay
	if err := db.Where(among).Where("day >= ? AND day < ?", from, to).Order("vendor, actor").Find(&found).Error; err != nil {
		return nil, err
	}
	actors, people := map[string][]string{}, map[string]*vendorusage.People{}
	for _, r := range found {
		if r.ActorType == models.VendorActorUser {
			actors[r.Vendor] = append(actors[r.Vendor], r.Actor)
		}
	}
	for vendor, all := range actors {
		p, err := vendorusage.LoadPeople(db, vendor, slices.Compact(all))
		if err != nil {
			return nil, err
		}
		people[vendor] = p
	}
	var out []Row
	for _, r := range found {
		whose := uint(0)
		if r.ActorType == models.VendorActorUser {
			whose = people[r.Vendor].UserID(r.Actor, r.Day)
		}
		if whose == user {
			out = append(out, Row{Day: models.UTCDay(r.Day), Vendor: r.Vendor, Product: r.Product, Currency: r.Currency,
				Requests: r.Requests, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, Nanos: r.CostNanos})
		}
	}
	seats, err := seatCosts(db, from, to, today)
	if err != nil {
		return nil, err
	}
	for i := range seats {
		if s := &seats[i]; seat(s) {
			out = append(out, Row{Day: s.Day, Vendor: s.Vendor, Product: ProductSeat, Currency: s.Currency, Nanos: &s.Nanos})
		}
	}
	return out, nil
}

func newestFirst(rows []Row) []Row {
	slices.SortStableFunc(rows, func(a, b Row) int {
		return cmp.Or(b.Day.Compare(a.Day), strings.Compare(a.Vendor, b.Vendor), strings.Compare(a.Product, b.Product), strings.Compare(a.Currency, b.Currency))
	})
	return rows
}
