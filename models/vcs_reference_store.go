package models

import (
	"errors"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// errRepositoryAddress does not say which address: it can hold a credential.
var errRepositoryAddress = errors.New("not a repository address that can be stored")

// BeforeSave cleans the address, whoever writes the row.
func (r *VCSRepository) BeforeSave(*gorm.DB) error {
	clean, ok := vcsref.CleanURL(r.URL)
	if !ok {
		return errRepositoryAddress
	}
	r.URL, r.Type = clean, vcsref.CleanType(r.Type)
	return nil
}

// BeforeSave cleans what was reported, whoever writes the row. A report can
// have no repository: a checkout without a remote.
func (r *VCSReport) BeforeSave(*gorm.DB) error {
	r.Type = vcsref.CleanType(r.Type)
	r.Revision, _ = vcsref.CleanRevision(r.Revision)
	if r.Repository == "" {
		return nil
	}
	clean, ok := vcsref.CleanURL(r.Repository)
	if !ok {
		return errRepositoryAddress
	}
	r.Repository = clean
	return nil
}

// DeleteUserVCSReports deletes the reports of a user, with the user.
func DeleteUserVCSReports(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&VCSReport{}).Error
}

// VCSRepositoryIDs returns the ids of the repositories, by address, and creates
// those that are new. One that is known keeps the type it was first reported
// with. The references are clean (vcsref.Clean).
func VCSRepositoryIDs(db *gorm.DB, refs []vcsref.Reference) (map[string]uint, error) {
	types := map[string]string{}
	var urls []string
	for _, r := range refs {
		if _, ok := types[r.Repository]; !ok {
			types[r.Repository] = r.Type
			urls = append(urls, r.Repository)
		}
	}
	slices.Sort(urls) // one order for every writer
	out := make(map[string]uint, len(urls))
	find := func(urls []string) error {
		for chunk := range slices.Chunk(urls, sessionChunk) {
			var found []VCSRepository
			if err := db.Select("id", "url").Where("url IN ?", chunk).Find(&found).Error; err != nil {
				return err
			}
			for _, r := range found {
				out[r.URL] = r.ID
			}
		}
		return nil
	}
	if err := find(urls); err != nil {
		return nil, err
	}
	var rows []*VCSRepository
	var missing []string
	for _, u := range urls {
		if _, ok := out[u]; !ok {
			missing = append(missing, u)
			rows = append(rows, &VCSRepository{Type: types[u], URL: u, CreatedAt: time.Now().UTC()})
		}
	}
	if len(rows) == 0 {
		return out, nil
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 100).Error; err != nil {
		return nil, err
	}
	// Read back: another replica may have been first.
	return out, find(missing)
}
