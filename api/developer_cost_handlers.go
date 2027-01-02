package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/developercosts"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What coding agents cost per developer (Enterprise, TAS-116): through gateways,
// and what the vendors report and bill beside that.

const (
	maxDeveloperCostsPage = 200
	maxSeatPriceBody      = 64 << 10
	nanosPerUnit          = 1e9
)

// DeveloperCostAmount is an amount of money. Those in two currencies are never added.
type DeveloperCostAmount struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

// DeveloperCostCredits is a quantity in a vendor's own unit, which is not money.
type DeveloperCostCredits struct {
	Vendor     string  `json:"vendor"`
	VendorName string  `json:"vendor_name"`
	Amount     float64 `json:"amount"`
}

// DeveloperCosts are costs by where they come from, with one amount per currency.
type DeveloperCosts struct {
	// Gateway is what went through gateways.
	Gateway []DeveloperCostAmount `json:"gateway"`
	// Billed is what vendors bill beside that: seats, and use on their plans.
	Billed []DeveloperCostAmount `json:"billed"`
	// Total is gateway and billed.
	Total []DeveloperCostAmount `json:"total"`
	// API is what vendors report of use with their API keys. It is not in the total,
	// because a gateway's own key can be among them.
	API     []DeveloperCostAmount  `json:"api"`
	Credits []DeveloperCostCredits `json:"credits"`
}

// DeveloperCostRow is a developer, a team, or costs that are no Studio user's.
type DeveloperCostRow struct {
	UserID uint   `json:"user_id,omitempty"`
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
	// TeamID and TeamName are of the team that pays for the developer, or of the
	// team. 0 is no team.
	TeamID   uint   `json:"team_id"`
	TeamName string `json:"team_name,omitempty"`
	// Users is how many developers with costs the team has.
	Users int `json:"users,omitempty"`
	// Kind is set for costs that are no Studio user's: actor (a user or key of the
	// vendor), deleted (deleted users), no_user (gateway calls without a user),
	// unused_seats, or unnamed (the vendor does not say whose).
	Kind       string `json:"kind,omitempty"`
	Vendor     string `json:"vendor,omitempty"`
	VendorName string `json:"vendor_name,omitempty"`
	ActorType  string `json:"actor_type,omitempty"`
	Actor      string `json:"actor,omitempty"`
	DeveloperCosts
}

// DeveloperCostProgress is how far the calls through gateways are counted, which a
// background job does every few minutes.
type DeveloperCostProgress struct {
	// CountedFrom is the first UTC day that is counted, as 2026-12-31, and CountedAt
	// when new calls were last counted. Both are null before the first time.
	CountedFrom *string    `json:"counted_from"`
	CountedAt   *time.Time `json:"counted_at"`
	// Complete is false until the calls from before the upgrade are counted.
	Complete bool `json:"complete"`
	// Recounting: the days before counted_from still have the costs from before a
	// price change.
	Recounting bool `json:"recounting"`
}

// DeveloperCostReport is a page of the costs per developer, per team, or of nobody.
type DeveloperCostReport struct {
	Data []DeveloperCostRow `json:"data"`
	// Total is that of all developers and of what is nobody's, whatever the filters.
	Total    DeveloperCosts        `json:"total"`
	Progress DeveloperCostProgress `json:"progress"`
	Meta     CodingSessionPageMeta `json:"meta"`
	// Developers and Unmatched are how many rows group_by developer and unmatched
	// have without a filter.
	Developers int `json:"developers"`
	Unmatched  int `json:"unmatched"`
	// Duplicates are vendor usage connectors with the same account: the costs that they
	// import are in the report more than once.
	Duplicates []VendorConnectorDuplicate `json:"duplicates"`
}

// DeveloperCostEntry is one thing that makes up someone's costs.
type DeveloperCostEntry struct {
	// Day is the UTC day, as 2026-12-31. For the product seat it is the first of the
	// days in the month that the amount is for.
	Day string `json:"day"`
	// Vendor is "" for calls through a gateway.
	Vendor     string `json:"vendor"`
	VendorName string `json:"vendor_name"`
	Product    string `json:"product"`
	// Currency can also be credits, a quantity in the vendor's own unit.
	Currency string `json:"currency"`
	// Amount is null if the vendor reports no cost.
	Amount *float64 `json:"amount"`
	// InTotal is whether the amount is in the total. See DeveloperCosts.
	InTotal bool `json:"in_total"`
	// Calculated: Studio shared out an amount that is billed for all.
	Calculated   bool   `json:"calculated"`
	Requests     *int64 `json:"requests"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
}

// DeveloperCostEntries is a page of them, newest first.
type DeveloperCostEntries struct {
	Data []DeveloperCostEntry  `json:"data"`
	Meta CodingSessionPageMeta `json:"meta"`
}

func costAmounts(a developercosts.Amounts) []DeveloperCostAmount {
	out := []DeveloperCostAmount{}
	for _, currency := range a.Currencies() {
		out = append(out, DeveloperCostAmount{Currency: currency, Amount: a[currency] / nanosPerUnit})
	}
	return out
}

func vendorUsageName(id string) string {
	if v, ok := vendorusage.ByID(id); ok {
		return v.Name
	}
	return id
}

func developerCosts(c *developercosts.Costs) DeveloperCosts {
	out := DeveloperCosts{Gateway: costAmounts(c.Gateway), Billed: costAmounts(c.Billed), Total: costAmounts(c.Total()), API: costAmounts(c.API), Credits: []DeveloperCostCredits{}}
	for _, vendor := range c.Credits.Currencies() {
		out.Credits = append(out.Credits, DeveloperCostCredits{Vendor: vendor, VendorName: vendorUsageName(vendor), Amount: c.Credits[vendor] / nanosPerUnit})
	}
	return out
}

// developerCostRequest checks the edition, the permission besides that of the route,
// the range and the page. It answers and returns false if one is not right.
func developerCostRequest(c *gin.Context) (from, to time.Time, page, size int, ok bool) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	if p := authz.Read("analytics"); !authz.Can(c, p) {
		c.JSON(http.StatusForbidden, authz.Denied(p))
		return
	}
	from, to, err := getDateRange(c)
	if err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	from, to = models.UTCDay(from), models.UTCDay(to)
	if !from.Before(to) {
		analyticsBadRequest(c, "end_date must not be before start_date")
		return
	}
	if to.Sub(from) > developercosts.RetentionDays*24*time.Hour {
		analyticsBadRequest(c, "the range can have at most "+strconv.Itoa(developercosts.RetentionDays)+" days")
		return
	}
	page, err = strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 1_000_000 {
		analyticsBadRequest(c, "Invalid page")
		return
	}
	size, err = strconv.Atoi(c.DefaultQuery("page_size", "25"))
	if err != nil || size < 1 || size > maxDeveloperCostsPage {
		analyticsBadRequest(c, "page_size must be 1 to "+strconv.Itoa(maxDeveloperCostsPage))
		return
	}
	return from, to, page, size, true
}

func developerCostError(c *gin.Context, err error) {
	logger.Errorf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the costs could not be read")
}

func costRowsPage[T any](all []T, page, size int) []T {
	start := min((page-1)*size, len(all))
	return all[start:min(start+size, len(all))]
}

// @Summary What coding agents cost per developer
// @Description Costs of UTC days per developer, per team, or that are no Studio user's: calls through gateways, and what the vendors report and bill beside that (Enterprise). A user counts for the team that pays for the user. Currencies are never converted or added. Nothing of it counts against a budget. Needs permission to read the analytics too.
// @Tags Analytics
// @Produce json
// @Param start_date query string true "First day (YYYY-MM-DD)"
// @Param end_date query string true "Last day (YYYY-MM-DD), at most 400 days in all"
// @Param group_by query string false "developer (default), team or unmatched"
// @Param search query string false "Part of the name or address of a developer, of the name of a team, or of a vendor's user or key"
// @Param team_id query int false "Only developers of this team, 0 for those without one"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "Rows per page (default 25, at most 200)"
// @Success 200 {object} DeveloperCostReport
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/developer-costs [get]
// @Security BearerAuth
func (a *API) getDeveloperCosts(c *gin.Context) {
	from, to, page, size, ok := developerCostRequest(c)
	if !ok {
		return
	}
	search, team := strings.ToLower(strings.TrimSpace(c.Query("search"))), int64(-1)
	if text := c.Query("team_id"); text != "" {
		id, err := strconv.ParseUint(text, 10, 32)
		if err != nil {
			analyticsBadRequest(c, "Invalid team_id")
			return
		}
		team = int64(id)
	}
	groupBy := c.DefaultQuery("group_by", "developer")
	if !slices.Contains([]string{"developer", "team", "unmatched"}, groupBy) {
		analyticsBadRequest(c, "group_by must be developer, team or unmatched")
		return
	}
	db := a.service.DB.WithContext(c.Request.Context())
	report, err := developercosts.Read(db, from, to, time.Now())
	if err != nil {
		developerCostError(c, err)
		return
	}
	connectors, err := vendorusage.List(db)
	if err != nil {
		developerCostError(c, err)
		return
	}
	found := func(texts ...string) bool {
		for _, text := range texts {
			if strings.Contains(strings.ToLower(text), search) {
				return true
			}
		}
		return false
	}
	teams := map[uint]string{}
	for _, t := range report.Teams {
		teams[t.ID] = t.Name
	}
	var rows []DeveloperCostRow
	switch groupBy {
	case "developer":
		for i := range report.Developers {
			if d := &report.Developers[i]; found(d.Name, d.Email) && (team < 0 || int64(d.TeamID) == team) {
				rows = append(rows, DeveloperCostRow{UserID: d.UserID, Name: d.Name, Email: d.Email, TeamID: d.TeamID, TeamName: teams[d.TeamID], DeveloperCosts: developerCosts(&d.Costs)})
			}
		}
	case "team":
		for i := range report.Teams {
			if t := &report.Teams[i]; found(t.Name) {
				rows = append(rows, DeveloperCostRow{TeamID: t.ID, TeamName: t.Name, Users: t.Users, DeveloperCosts: developerCosts(&t.Costs)})
			}
		}
	case "unmatched":
		for i := range report.Unmatched {
			if u := &report.Unmatched[i]; found(u.Actor) {
				row := DeveloperCostRow{Kind: u.Kind, Vendor: u.Vendor, ActorType: u.ActorType, Actor: u.Actor, DeveloperCosts: developerCosts(&u.Costs)}
				if u.Vendor != "" {
					row.VendorName = vendorUsageName(u.Vendor)
				}
				rows = append(rows, row)
			}
		}
	}
	out := DeveloperCostReport{Data: append([]DeveloperCostRow{}, costRowsPage(rows, page, size)...), Total: developerCosts(&report.Total),
		Progress:   DeveloperCostProgress{CountedAt: report.Progress.At, Complete: report.Progress.Filled, Recounting: report.Progress.Recounting},
		Meta:       CodingSessionPageMeta{TotalCount: int64(len(rows)), Page: page, PageSize: size},
		Developers: len(report.Developers), Unmatched: len(report.Unmatched), Duplicates: vendorConnectorDuplicates(connectors)}
	if report.Progress.From != nil {
		day := report.Progress.From.Format(time.DateOnly)
		out.Progress.CountedFrom = &day
	}
	c.JSON(http.StatusOK, out)
}

// @Summary What makes up someone's costs
// @Description What was counted and imported for a developer, or for a user or key of a vendor that is no Studio user's, by UTC day, newest first (Enterprise). Needs permission to read the analytics too.
// @Tags Analytics
// @Produce json
// @Param start_date query string true "First day (YYYY-MM-DD)"
// @Param end_date query string true "Last day (YYYY-MM-DD), at most 400 days in all"
// @Param user_id query int false "The Studio user. Otherwise give vendor, actor_type and actor"
// @Param vendor query string false "Vendor"
// @Param actor_type query string false "Kind of the vendor's user or key"
// @Param actor query string false "The vendor's user or key"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "Entries per page (default 25, at most 200)"
// @Success 200 {object} DeveloperCostEntries
// @Failure 400 {object} models.ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/developer-costs/entries [get]
// @Security BearerAuth
func (a *API) getDeveloperCostEntries(c *gin.Context) {
	from, to, page, size, ok := developerCostRequest(c)
	if !ok {
		return
	}
	db := a.service.DB.WithContext(c.Request.Context())
	var rows []developercosts.Row
	var err error
	if text := c.Query("user_id"); text != "" {
		id, parseErr := strconv.ParseUint(text, 10, 32)
		if parseErr != nil || id == 0 {
			analyticsBadRequest(c, "Invalid user_id")
			return
		}
		var user models.User
		if err = db.Select("id", "email").First(&user, id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(c, http.StatusNotFound, "Not Found", "there is no such user")
			return
		}
		if err == nil {
			rows, err = developercosts.UserRows(db, &user, from, to, time.Now())
		}
	} else {
		who := developercosts.Nobody{Kind: developercosts.NobodyActor, Vendor: c.Query("vendor"), ActorType: c.Query("actor_type"), Actor: c.Query("actor")}
		if who.Vendor == "" || who.ActorType == "" || who.Actor == "" {
			analyticsBadRequest(c, "give user_id, or vendor, actor_type and actor")
			return
		}
		rows, err = developercosts.UnmatchedRows(db, who, from, to, time.Now())
	}
	if err != nil {
		developerCostError(c, err)
		return
	}
	out := DeveloperCostEntries{Data: []DeveloperCostEntry{}, Meta: CodingSessionPageMeta{TotalCount: int64(len(rows)), Page: page, PageSize: size}}
	for _, r := range costRowsPage(rows, page, size) {
		e := DeveloperCostEntry{Day: r.Day.Format(time.DateOnly), Vendor: r.Vendor, Product: r.Product, Currency: r.Currency,
			InTotal: r.InTotal(), Calculated: r.Calculated(), Requests: r.Requests, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens}
		if r.Vendor != "" {
			e.VendorName = vendorUsageName(r.Vendor)
		}
		if r.Nanos != nil {
			amount := float64(*r.Nanos) / nanosPerUnit
			e.Amount = &amount
		}
		out.Data = append(out.Data, e)
	}
	c.JSON(http.StatusOK, out)
}

// VendorSeatPrice is what the seats of a vendor cost from a day on, until the next
// one of the vendor.
type VendorSeatPrice struct {
	ID     uint   `json:"id"`
	Vendor string `json:"vendor"`
	// ValidFrom is a UTC day, as 2026-12-31.
	ValidFrom string `json:"valid_from"`
	// Price is that of one seat for a month.
	Price    float64 `json:"price"`
	Currency string  `json:"currency"`
	Seats    int     `json:"seats"`
}

// VendorSeatPriceVendor is a vendor whose seats take a price.
type VendorSeatPriceVendor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Note is set for a vendor that does not report who uses a seat. The cost of its
	// seats is listed without a user.
	Note string `json:"note,omitempty"`
}

// VendorSeatPricesResponse is the answer of GET /vendor-seat-prices.
type VendorSeatPricesResponse struct {
	Data    []VendorSeatPrice       `json:"data"`
	Vendors []VendorSeatPriceVendor `json:"vendors"`
}

// VendorSeatPriceInput is the body of PUT /vendor-seat-prices.
type VendorSeatPriceInput struct {
	Vendor string `json:"vendor"`
	// ValidFrom is a UTC day, as 2026-12-31.
	ValidFrom string `json:"valid_from"`
	// Price is that of one seat for a month. Digits after the fourth are rounded.
	Price *float64 `json:"price"`
	// Currency is a code of three capital letters.
	Currency string `json:"currency"`
	// Seats is how many are paid for. With 0, they cost nothing from that day on.
	Seats *int `json:"seats"`
}

// @Summary List the prices of vendors' seats
// @Description What administrators entered, for vendors that report nowhere what their seats cost (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Success 200 {object} VendorSeatPricesResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /vendor-seat-prices [get]
// @Security BearerAuth
func (a *API) listVendorSeatPrices(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	prices, err := vendorusage.SeatPrices(a.service.DB.WithContext(c.Request.Context()))
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	out := VendorSeatPricesResponse{Data: []VendorSeatPrice{}, Vendors: []VendorSeatPriceVendor{}}
	for _, p := range prices {
		out.Data = append(out.Data, VendorSeatPrice{ID: p.ID, Vendor: p.Vendor, ValidFrom: p.ValidFrom.Format(time.DateOnly), Price: float64(p.PriceNanos) / nanosPerUnit, Currency: p.Currency, Seats: p.Seats})
	}
	for _, v := range vendorusage.SeatVendors() {
		out.Vendors = append(out.Vendors, VendorSeatPriceVendor{ID: v.ID, Name: v.Name, Note: v.SeatNote})
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Set the price of a vendor's seats
// @Description From a day on, until the next price of the vendor. A price for the same day is replaced (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Param price body VendorSeatPriceInput true "Price"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /vendor-seat-prices [put]
// @Security BearerAuth
func (a *API) setVendorSeatPrice(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	var in VendorSeatPriceInput
	if !identityBody(c, maxSeatPriceBody, &in, "the price could not be read") {
		return
	}
	day, err := time.Parse(time.DateOnly, in.ValidFrom)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "valid_from has to be a day, as 2026-12-31")
		return
	}
	if in.Price == nil || in.Seats == nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "price and seats are required")
		return
	}
	nanos, ok := vendorusage.PriceNanos(*in.Price)
	if !ok {
		jsonError(c, http.StatusBadRequest, "Bad Request", "the price is out of range")
		return
	}
	before, after, err := vendorusage.SetSeatPrice(a.service.DB.WithContext(c.Request.Context()),
		models.VendorSeatPrice{Vendor: in.Vendor, ValidFrom: day, PriceNanos: nanos, Currency: in.Currency, Seats: *in.Seats})
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	change := audit.Change{ID: strconv.FormatUint(uint64(after.ID), 10), New: after}
	if before != nil {
		change.Old = before
	}
	audit.ReportChange(c, change)
	c.Status(http.StatusNoContent)
}

// @Summary Delete a price of a vendor's seats
// @Description The price before it then goes on (Enterprise).
// @Tags vendor-usage
// @Param id path int true "Price"
// @Success 204
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-seat-prices/{id} [delete]
// @Security BearerAuth
func (a *API) deleteVendorSeatPrice(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	var before *models.VendorSeatPrice
	if err == nil {
		before, err = vendorusage.DeleteSeatPrice(a.service.DB.WithContext(c.Request.Context()), uint(id))
	} else {
		err = gorm.ErrRecordNotFound
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "there is no such price")
		return
	}
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: strconv.FormatUint(uint64(before.ID), 10), Old: before})
	c.Status(http.StatusNoContent)
}
