package vendorusage

import (
	"cmp"
	"encoding/csv"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Vendors that report no email address (Vendor.NoEmail) have user names, which
// their owners can change and others can then take. So VendorUsageDay.Actor is
// "name#id" with the vendor's own id, and an administrator maps the id alone
// (VendorIdentity.Actor) to a Studio user.

// accountMark is between the name and the id. No user name has it.
const accountMark = "#"

func accountActor(name string, id int64) string {
	return strings.ToLower(name) + accountMark + strconv.FormatInt(id, 10)
}

// splitAccount returns the name and the id in an actor, "" and "" for another.
func splitAccount(actor string) (name, id string) {
	i := strings.LastIndex(actor, accountMark)
	if i < 0 {
		return "", ""
	}
	return actor[:i], actor[i+1:]
}

// VendorAccount is a user of a vendor that reports no email addresses.
type VendorAccount struct {
	// ID is the vendor's id of the user, and Name the last user name with use,
	// "" for none.
	ID, Name string
	// LastDay is the last day with use, as 2026-12-31, "" for none.
	LastDay string
	// User is the Studio user, nil if none is set.
	User *models.User
}

// ErrNoAccount: the vendor's user was not in any usage and is not mapped.
var ErrNoAccount = errors.New("the vendor has not reported any use of this user")

func identityVendor(vendor string) error {
	if v, ok := vendorByID(vendor); !ok || !v.NoEmail {
		return invalid("the users of this vendor are not mapped")
	}
	return nil
}

// Accounts returns the users of a vendor by their names, with the Studio user
// that each is mapped to.
func Accounts(db *gorm.DB, vendor string) ([]VendorAccount, error) {
	if err := identityVendor(vendor); err != nil {
		return nil, err
	}
	var used []struct{ Actor, Last string }
	if err := db.Model(&models.VendorUsageDay{}).Select("actor, COALESCE(CAST(MAX(CASE WHEN product IN ? THEN NULL ELSE day END) AS TEXT), '') AS last", models.VendorCostProducts).
		Where("vendor = ? AND actor_type = ?", vendor, models.VendorActorUser).Group("actor").Scan(&used).Error; err != nil {
		return nil, err
	}
	accounts := map[string]*VendorAccount{}
	of := func(id string) *VendorAccount {
		if accounts[id] == nil {
			accounts[id] = &VendorAccount{ID: id}
		}
		return accounts[id]
	}
	for _, u := range used {
		name, id := splitAccount(u.Actor)
		if id == "" {
			continue
		}
		last := u.Last[:min(len(u.Last), len("2026-12-31"))]
		// Renamed on a day that was read twice, both have the day: any of them.
		if a := of(id); last > a.LastDay || last == a.LastDay && name > a.Name {
			a.Name, a.LastDay = name, last
		}
	}
	var mapped []models.VendorIdentity
	if err := db.Where("vendor = ?", vendor).Find(&mapped).Error; err != nil {
		return nil, err
	}
	users, err := liveUsers(db, mapped)
	if err != nil {
		return nil, err
	}
	for _, m := range mapped {
		of(m.Actor).User = users[m.UserID]
	}
	out := make([]VendorAccount, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, *a)
	}
	slices.SortFunc(out, func(a, b VendorAccount) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return out, nil
}

func liveUsers(db *gorm.DB, mapped []models.VendorIdentity) (map[uint]*models.User, error) {
	out := map[uint]*models.User{}
	for some := range slices.Chunk(mapped, lookupBatch) {
		ids := make([]uint, 0, len(some))
		for _, m := range some {
			ids = append(ids, m.UserID)
		}
		var users []models.User
		if err := db.Select("id", "name", "email").Where("id IN ?", ids).Find(&users).Error; err != nil {
			return nil, err
		}
		for i := range users {
			out[users[i].ID] = &users[i]
		}
	}
	return out, nil
}

// MapAccount sets the Studio user of a vendor's user, by the address of a live
// account. It returns the mapping before, nil for none, and after.
func MapAccount(db *gorm.DB, vendor, id, email string) (before, after *models.VendorIdentity, err error) {
	if err := identityVendor(vendor); err != nil {
		return nil, nil, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		if known, err := hasAccount(tx, vendor, id); err != nil {
			return err
		} else if !known {
			return ErrNoAccount
		}
		users, err := usersByEmail(tx, []string{email})
		if err != nil {
			return err
		}
		user, err := users.one(email)
		if err != nil {
			return err
		}
		was, now, err := mapAccounts(tx, vendor, map[string]uint{id: user})
		if err != nil {
			return err
		}
		if old, ok := was[id]; ok {
			before = &old
		}
		row := now[id]
		after = &row
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// hasAccount: the vendor's user is mapped or was in any usage.
func hasAccount(tx *gorm.DB, vendor, id string) (bool, error) {
	if _, err := strconv.ParseUint(id, 10, 63); err != nil {
		return false, nil // no pattern gets into the query
	}
	var mapped []models.VendorIdentity
	if err := tx.Where("vendor = ? AND actor = ?", vendor, id).Limit(1).Find(&mapped).Error; err != nil || len(mapped) > 0 {
		return err == nil, err
	}
	var used []models.VendorUsageDay
	err := tx.Select("id").Where("vendor = ? AND actor_type = ? AND actor LIKE ?", vendor, models.VendorActorUser, "%"+accountMark+id).Limit(1).Find(&used).Error
	return len(used) > 0, err
}

// UnmapAccount removes a mapping. It returns ErrNoAccount if there is none.
func UnmapAccount(db *gorm.DB, vendor, id string) (*models.VendorIdentity, error) {
	if err := identityVendor(vendor); err != nil {
		return nil, err
	}
	var gone []models.VendorIdentity
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("vendor = ? AND actor = ?", vendor, id).Find(&gone).Error; err != nil {
			return err
		}
		if len(gone) == 0 {
			return ErrNoAccount
		}
		return tx.Delete(&gone[0]).Error
	})
	if err != nil {
		return nil, err
	}
	return &gone[0], nil
}

// emailUsers are the live accounts by address in lower case.
type emailUsers map[string][]uint

// usersByEmail reads them, and keeps them from being deleted until the
// transaction ends (Service.DeleteUser).
func usersByEmail(tx *gorm.DB, emails []string) (emailUsers, error) {
	lower := make([]string, 0, len(emails))
	for _, e := range emails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			lower = append(lower, e)
		}
	}
	slices.Sort(lower)
	out := emailUsers{}
	for some := range slices.Chunk(slices.Compact(lower), lookupBatch) {
		var users []models.User
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).Select("id", "email").Where("LOWER(email) IN ?", some).Order("id").Find(&users).Error; err != nil {
			return nil, err
		}
		for _, u := range users {
			email := strings.ToLower(u.Email)
			out[email] = append(out[email], u.ID)
		}
	}
	return out, nil
}

func (e emailUsers) one(email string) (uint, error) {
	switch users := e[strings.ToLower(strings.TrimSpace(email))]; len(users) {
	case 0:
		return 0, invalid("no Studio user has this email address")
	case 1:
		return users[0], nil
	}
	return 0, invalid("two Studio users have this email address, in upper and lower case")
}

// mapAccounts sets the Studio users of a vendor's users, and returns the
// mappings of these users before and after.
func mapAccounts(tx *gorm.DB, vendor string, users map[string]uint) (before, after map[string]models.VendorIdentity, err error) {
	ids := slices.Sorted(maps.Keys(users))
	read := func() (map[string]models.VendorIdentity, error) {
		out := map[string]models.VendorIdentity{}
		for some := range slices.Chunk(ids, lookupBatch) {
			var rows []models.VendorIdentity
			if err := tx.Where("vendor = ? AND actor IN ?", vendor, some).Find(&rows).Error; err != nil {
				return nil, err
			}
			for _, r := range rows {
				out[r.Actor] = r
			}
		}
		return out, nil
	}
	if before, err = read(); err != nil {
		return nil, nil, err
	}
	var rows []models.VendorIdentity
	for _, id := range ids {
		if old, ok := before[id]; !ok || old.UserID != users[id] {
			rows = append(rows, models.VendorIdentity{Vendor: vendor, Actor: id, UserID: users[id]})
		}
	}
	if len(rows) == 0 {
		return before, before, nil
	}
	if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "vendor"}, {Name: "actor"}}, DoUpdates: clause.AssignmentColumns([]string{"user_id", "updated_at"})}).
		CreateInBatches(rows, insertBatch).Error; err != nil {
		return nil, nil, err
	}
	after, err = read()
	return before, after, err
}

// ImportResult is what a CSV file did.
type ImportResult struct {
	// Mapped is how many mappings are new or have another user, and Unchanged
	// how many were there already.
	Mapped, Unchanged int
	// Refused are the lines that were left out.
	Refused []RefusedLine
	// Before and After are the Studio users of the vendor's users that changed.
	Before, After map[string]uint
}

// RefusedLine is a line of a CSV file that was left out, counted from 1.
type RefusedLine struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// MaxImportLines is the most lines of a CSV file with mappings.
const MaxImportLines = 20000

// ImportAccounts maps a vendor's users by their names. The file has a line with
// the names of the columns, of which username and email are read. A line that
// cannot be used is left out, and the others count.
func ImportAccounts(db *gorm.DB, vendor string, file io.Reader) (*ImportResult, error) {
	if err := identityVendor(vendor); err != nil {
		return nil, err
	}
	lines, err := readAccounts(file)
	if err != nil {
		return nil, err
	}
	out := &ImportResult{Refused: []RefusedLine{}, Before: map[string]uint{}, After: map[string]uint{}}
	err = db.Transaction(func(tx *gorm.DB) error {
		accounts, err := Accounts(tx, vendor)
		if err != nil {
			return err
		}
		ids := map[string][]string{}
		for _, a := range accounts {
			if a.Name != "" {
				ids[a.Name] = append(ids[a.Name], a.ID)
			}
		}
		var emails []string
		for _, l := range lines {
			if len(ids[l.name]) == 1 {
				emails = append(emails, l.email)
			}
		}
		people, err := usersByEmail(tx, emails)
		if err != nil {
			return err
		}
		users := map[string]uint{}
		for _, l := range lines {
			refuse := func(reason string) { out.Refused = append(out.Refused, RefusedLine{Line: l.line, Reason: reason}) }
			switch len(ids[l.name]) {
			case 0:
				refuse("the vendor has not reported any use of this user name")
				continue
			case 1:
			default:
				refuse("two users of the vendor had this user name one after the other: map them one by one")
				continue
			}
			id := ids[l.name][0]
			if _, ok := users[id]; ok {
				refuse("this user name is in the file before")
				continue
			}
			user, err := people.one(l.email)
			if err != nil {
				refuse(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
				continue
			}
			users[id] = user
		}
		before, after, err := mapAccounts(tx, vendor, users)
		if err != nil {
			return err
		}
		for id, now := range after {
			old, ok := before[id]
			if ok && old.UserID == now.UserID {
				out.Unchanged++
				continue
			}
			if ok {
				out.Before[id] = old.UserID
			}
			out.Mapped++
			out.After[id] = now.UserID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

type accountLine struct {
	line        int
	name, email string
}

func readAccounts(file io.Reader) ([]accountLine, error) {
	r := csv.NewReader(file)
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	head, err := r.Read()
	if err != nil {
		return nil, invalid("the file is not a CSV file")
	}
	for i, h := range head {
		head[i] = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff")))
	}
	name, email := slices.Index(head, "username"), slices.Index(head, "email")
	if name < 0 || email < 0 {
		return nil, invalid("the first line must name the columns, with username and email among them")
	}
	var out []accountLine
	for {
		record, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			var parse *csv.ParseError
			if errors.As(err, &parse) {
				return nil, invalid("line %d is not CSV", parse.Line)
			}
			return nil, invalid("the file could not be read, or is too large")
		}
		if len(out) == MaxImportLines {
			return nil, invalid("the file has more than %d lines", MaxImportLines)
		}
		line, _ := r.FieldPos(0)
		l := accountLine{line: line}
		if name < len(record) {
			l.name = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(record[name]), "@"))
		}
		if email < len(record) {
			l.email = strings.TrimSpace(record[email])
		}
		out = append(out, l)
	}
}
