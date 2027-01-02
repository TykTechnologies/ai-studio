// Package vendorusage imports what the vendors of coding agents report about
// their use and cost, one UTC day at a time (Enterprise, TAS-112).
//
// The leading replica runs the import. A day is stored whole or not at all: an
// answer that is not as expected stops the import with an error that the
// administrators see, so a day without rows was a day without use. See Known.
package vendorusage

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

var (
	// ErrNotReady: the vendor does not have the whole day yet.
	ErrNotReady = errors.New("the vendor does not have the whole day yet")
	// ErrNoData: the vendor says that it has no data of the day, which does not
	// mean that nothing was used.
	ErrNoData = errors.New("the vendor has no data of this day")
)

// Vendor is one vendor's usage API. A new one is added to vendors.
type Vendor struct {
	ID   string // VendorConnector.Vendor
	Name string
	// Config are the settings that a connector takes besides the key.
	Config []Field
	// KeyHelp says which key is needed, and Notes what the vendor cannot
	// report. Both are shown to administrators.
	KeyHelp string
	Notes   []string
	// CheckKey refuses a key that cannot be one of the vendor. It must not
	// repeat the key in its error.
	CheckKey func(key string) error

	// NoEmail: the vendor reports user names, so an administrator says who they
	// are. See identities.go.
	NoEmail bool

	// APICost: the cost is that of the vendor's API keys. A gateway's own key can be
	// among them, whose calls are in the gateway's records too.
	APICost bool

	// SeatPrice: the vendor has seats and reports nowhere what they cost, so an
	// administrator enters it. See seats.go.
	SeatPrice bool
	// SeatNote is shown where the price is entered. It is set for a vendor whose
	// reports do not tell who uses a seat: the cost of its seats is then nobody's.
	SeatNote string

	URL string
	// Interval is the least time between two requests.
	Interval time.Duration
	// Delay is how long after a day's end the vendor can take to have all of it.
	Delay time.Duration
	// Unsaid: the answer does not say whether it has the whole day, so a new day
	// is not read before Delay. Otherwise Fetch returns ErrNotReady.
	Unsaid bool
	// Oldest is the first day that can be read today.
	Oldest func(today time.Time) time.Time
	// Corrected is the first day whose numbers can still change.
	Corrected func(today time.Time) time.Time

	// Fetch reads a day. It sets everything of a row but the connector, the
	// vendor and the day.
	Fetch func(ctx context.Context, a *Account, day time.Time) ([]models.VendorUsageDay, error)
	// Keep returns what is stored for a day that is read again, from what is stored
	// now and what Fetch returned. Without it, that is what Fetch returned. After a
	// change of the account, a day is read as a new one.
	Keep func(stored, fetched []models.VendorUsageDay) []models.VendorUsageDay
	// Test makes the smallest requests that tell whether Fetch would work.
	Test func(ctx context.Context, a *Account, day time.Time) error
}

// Field is a setting of a connector. It is stored in clear and returned, so
// Pattern must be narrow: a credential is refused in any case.
type Field struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Help  string `json:"help"`
	// Switch is a setting that is "on" or left out. All others are required.
	Switch bool `json:"switch"`
	// Account is a setting that says which account of the vendor is read. Two
	// connectors with the same one would count everything twice. Upper and lower case
	// are the same.
	Account bool           `json:"account"`
	Pattern *regexp.Regexp `json:"-"`
}

var vendors = []Vendor{anthropic, chatGPT, grok, copilot, openAIPlatform}

// Vendors are the vendors that a connector can be made for.
func Vendors() []Vendor { return slices.Clone(vendors) }

// ByID returns a vendor that a connector can be made for.
func ByID(id string) (Vendor, bool) { return vendorByID(id) }

func vendorByID(id string) (Vendor, bool) {
	i := slices.IndexFunc(vendors, func(v Vendor) bool { return v.ID == id })
	if i < 0 {
		return Vendor{}, false
	}
	return vendors[i], true
}

func dayOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
