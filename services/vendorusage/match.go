package vendorusage

import (
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// People says whose the use is that a vendor reports for an email address.
type People struct {
	live map[string]uint
	// deleted is the last day on which an earlier account with the address, now
	// deleted, still existed.
	deleted map[string]time.Time
}

// LoadPeople reads the accounts with these addresses. Others of
// VendorUsageDay.Actor match nobody.
func LoadPeople(db *gorm.DB, emails []string) (*People, error) {
	p := &People{live: map[string]uint{}, deleted: map[string]time.Time{}}
	const batch = 500
	for len(emails) > 0 {
		n := min(batch, len(emails))
		lower := make([]string, n)
		for i, e := range emails[:n] {
			lower[i] = strings.ToLower(e)
		}
		emails = emails[n:]
		var users []models.User
		if err := db.Unscoped().Select("id", "email", "deleted_at").Where("LOWER(email) IN ?", lower).Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			email := strings.ToLower(u.Email)
			if u.DeletedAt.Valid {
				if day := dayOf(u.DeletedAt.Time); day.After(p.deleted[email]) {
					p.deleted[email] = day
				}
				continue
			}
			if other, ok := p.live[email]; ok && other != u.ID {
				p.live[email] = 0 // two that differ in case only: nobody
				continue
			}
			p.live[email] = u.ID
		}
	}
	return p, nil
}

// UserID is the live account that the use of an address on a day belongs to, or 0.
// Up to the day on which an earlier account with the address was deleted it can be
// that person's, so it is nobody's.
func (p *People) UserID(email string, day time.Time) uint {
	email = strings.ToLower(email)
	if gone, ok := p.deleted[email]; ok && !dayOf(day).After(gone) {
		return 0
	}
	return p.live[email]
}
