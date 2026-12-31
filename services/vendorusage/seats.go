package vendorusage

import (
	"math/big"
	"regexp"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Seat prices are what an administrator says a vendor's seats cost, for vendors
// that report it nowhere (Vendor.SeatPrice).

const (
	maxSeats = 1_000_000
	// maxSeatCost is the most that all seats of a vendor cost in a month. Their
	// cost in nanos has to fit.
	maxSeatCost = 1_000_000_000
)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}\z`)

// SeatPrices returns the prices of all vendors, the latest of each first.
func SeatPrices(db *gorm.DB) ([]models.VendorSeatPrice, error) {
	var out []models.VendorSeatPrice
	return out, db.Order("vendor, valid_from DESC").Find(&out).Error
}

// SetSeatPrice sets what the seats of a vendor cost from a day on, until the day of
// the next price. It returns the price that the day had, nil for none. Without
// seats, they cost nothing from then on.
func SetSeatPrice(db *gorm.DB, price models.VendorSeatPrice) (before, after *models.VendorSeatPrice, err error) {
	price.ID, price.ValidFrom, price.Currency = 0, dayOf(price.ValidFrom), strings.TrimSpace(price.Currency)
	v, ok := vendorByID(price.Vendor)
	all := new(big.Int).Mul(big.NewInt(price.PriceNanos), big.NewInt(int64(price.Seats)))
	switch {
	case !ok || !v.SeatPrice:
		return nil, nil, invalid("the seats of this vendor have no price here")
	case price.ValidFrom.Year() < 2020 || price.ValidFrom.Year() > 2100:
		return nil, nil, invalid("the day is out of range")
	case !currencyCode.MatchString(price.Currency):
		return nil, nil, invalid("the currency has to be a code of three capital letters, such as USD")
	case price.Seats < 0 || price.Seats > maxSeats:
		return nil, nil, invalid("the number of seats has to be 0 to %d", maxSeats)
	case price.PriceNanos < 0 || all.Cmp(new(big.Int).Mul(big.NewInt(maxSeatCost), big.NewInt(1e9))) > 0:
		return nil, nil, invalid("the price is out of range")
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		var old []models.VendorSeatPrice
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("vendor = ? AND valid_from = ?", price.Vendor, price.ValidFrom).Find(&old).Error; err != nil {
			return err
		}
		if len(old) > 0 {
			before = &old[0]
			price.ID, price.CreatedAt = before.ID, before.CreatedAt
		}
		after = &price
		return tx.Save(after).Error
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// DeleteSeatPrice removes a price. The one before it then goes on. It returns
// gorm.ErrRecordNotFound for one that does not exist.
func DeleteSeatPrice(db *gorm.DB, id uint) (*models.VendorSeatPrice, error) {
	var before models.VendorSeatPrice
	return &before, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&before, id).Error; err != nil {
			return err
		}
		return tx.Delete(&models.VendorSeatPrice{}, id).Error
	})
}

// PriceNanos is a price in nanos, false if it is no number that can be one.
func PriceNanos(price float64) (int64, bool) {
	if !(price >= 0 && price <= maxSeatCost) {
		return 0, false
	}
	n, err := nanos(big.NewRat(int64(price*1e4+0.5), 1e4))
	if err != nil {
		return 0, false
	}
	return *n, true
}

// SeatVendors are the vendors whose seats take a price.
func SeatVendors() []Vendor {
	var out []Vendor
	for _, v := range vendors {
		if v.SeatPrice {
			out = append(out, v)
		}
	}
	return out
}
