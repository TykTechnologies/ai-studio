package vendorusage

import (
	"slices"
	"strconv"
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

// Until is the last day on which the use of an actor can be that of an earlier
// account, now deleted. Without one it is false.
func (p *People) Until(actor string) (time.Time, bool) {
	gone, ok := p.deleted[strings.ToLower(actor)]
	return gone, ok
}

// OfUser is the condition on vendor_usage_days for the rows that can be a user's.
// UserID then says whether they are.
func OfUser(db *gorm.DB, user *models.User) (*gorm.DB, error) {
	var mapped []models.VendorIdentity
	if err := db.Where("user_id = ?", user.ID).Order("vendor, actor").Find(&mapped).Error; err != nil {
		return nil, err
	}
	var byEmail []string
	for _, v := range vendors {
		if !v.NoEmail {
			byEmail = append(byEmail, v.ID)
		}
	}
	q := db.Where("vendor IN ? AND actor = ?", byEmail, strings.ToLower(user.Email))
	for _, m := range mapped {
		if _, err := strconv.ParseUint(m.Actor, 10, 63); err == nil { // no pattern gets into the query
			q = q.Or("vendor = ? AND actor LIKE ?", m.Vendor, "%"+accountMark+m.Actor)
		}
	}
	return q, nil
}
