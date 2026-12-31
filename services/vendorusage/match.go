package vendorusage

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// People says whose the use is that a vendor reports, by email address or, for a
// vendor without them, by the mapping of an administrator.
type People struct {
	noEmail bool
	mapped  map[string]uint // by the vendor's id
	live    map[string]uint
	// deleted is the last day on which an earlier account with the address, now
	// deleted, still existed.
	deleted map[string]time.Time
}

// lookupBatch is how many values one query has at most.
const lookupBatch = 500

// LoadPeople reads who these users of a vendor are (VendorUsageDay.Actor). Those
// who are not found match nobody.
func LoadPeople(db *gorm.DB, vendor string, actors []string) (*People, error) {
	p := &People{live: map[string]uint{}, deleted: map[string]time.Time{}}
	if v, ok := vendorByID(vendor); ok && v.NoEmail {
		p.noEmail, p.mapped = true, map[string]uint{}
		var rows []models.VendorIdentity
		if err := db.Where("vendor = ?", vendor).Find(&rows).Error; err != nil {
			return nil, err
		}
		users, err := liveUsers(db, rows)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if users[r.UserID] != nil {
				p.mapped[r.Actor] = r.UserID
			}
		}
		return p, nil
	}
	for some := range slices.Chunk(actors, lookupBatch) {
		lower := make([]string, len(some))
		for i, e := range some {
			lower[i] = strings.ToLower(e)
		}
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

// UserID is the live account that the use of an actor on a day belongs to, or 0.
// Up to the day on which an earlier account with the address was deleted it can be
// that person's, so it is nobody's.
func (p *People) UserID(actor string, day time.Time) uint {
	if p.noEmail {
		_, id := splitAccount(actor)
		return p.mapped[id]
	}
	email := strings.ToLower(actor)
	if gone, ok := p.deleted[email]; ok && !dayOf(day).After(gone) {
		return 0
	}
	return p.live[email]
}
