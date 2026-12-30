package models

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// errRepositoryAddress does not say which address: it can hold a credential.
var errRepositoryAddress = errors.New("not a repository address that can be stored")

// repositoryBatch is how many repositories one step of PruneVCSRepositories
// looks at.
const repositoryBatch = 500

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

// HoldVCSRepositories returns which of the repositories, by id, are stored, and
// keeps PruneVCSRepositories from deleting them until tx ends. Who writes a
// reference to one calls it in the same transaction: an id read before can be of
// a repository that is gone by now.
func HoldVCSRepositories(tx *gorm.DB, ids []uint) (map[uint]bool, error) {
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return nil, errors.New("repositories can only be held in a transaction")
	}
	held := make(map[uint]bool, len(ids))
	if len(ids) > 0 && tx.Dialector.Name() != "postgres" {
		// SQLite has no row locks. A write, of no row too, keeps every other writer
		// out until tx ends.
		if err := tx.Exec("UPDATE vcs_repositories SET id = id WHERE 0").Error; err != nil {
			return nil, err
		}
	}
	for chunk := range slices.Chunk(ids, repositoryBatch) {
		var found []uint
		if err := tx.Model(&VCSRepository{}).Clauses(clause.Locking{Strength: "KEY SHARE"}).Where("id IN ?", chunk).Pluck("id", &found).Error; err != nil {
			return nil, err
		}
		for _, id := range found {
			held[id] = true
		}
	}
	return held, nil
}

// unreferenced are the repositories that no chat record, session or daily
// summary names. Any other table that gets a repository_id belongs here too.
func unreferenced(db *gorm.DB) *gorm.DB {
	q := db.Model(&VCSRepository{})
	for _, column := range []string{"llm_chat_records.vcs_repository_id", "work_unit_repositories.repository_id", "repository_usage_daily.repository_id"} {
		table, _, _ := strings.Cut(column, ".")
		q = q.Where("NOT EXISTS (SELECT 1 FROM " + table + " WHERE " + column + " = vcs_repositories.id)")
	}
	return q
}

// PruneVCSRepositories deletes the repositories created before a time that
// nothing refers to, and returns how many. Clients name repositories, so the
// addresses must not stay longer than the calls they came with. A call for one
// that arrives meanwhile keeps it, or has it created again
// (HoldVCSRepositories). It finds calls by ChatRecordVCSIndex, so run it only when
// that is there (ConcurrentIndexReady). After each batch it asks next, unless that
// is nil, whether to go on.
func PruneVCSRepositories(db *gorm.DB, before time.Time, next func() bool) (deleted int64, err error) {
	for last := uint(0); last == 0 || next == nil || next(); {
		var ids, unused []uint
		if err := db.Model(&VCSRepository{}).Where("id > ? AND created_at < ?", last, before.UTC()).Order("id").Limit(repositoryBatch).Pluck("id", &ids).Error; err != nil {
			return deleted, err
		}
		if len(ids) == 0 {
			return deleted, nil
		}
		last = ids[len(ids)-1]
		if err := unreferenced(db).Where("id IN ?", ids).Pluck("id", &unused).Error; err != nil {
			return deleted, err
		}
		if len(unused) == 0 {
			continue
		}
		var n int64
		if err := db.Transaction(func(tx *gorm.DB) error {
			if tx.Dialector.Name() == "postgres" {
				// One that is held is in use. The delete looks for references
				// again, with the locks.
				locked := []uint{}
				if err := tx.Model(&VCSRepository{}).Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
					Where("id IN ?", unused).Order("id").Pluck("id", &locked).Error; err != nil {
					return err
				}
				unused = locked
			}
			res := unreferenced(tx).Where("id IN ?", unused).Delete(&VCSRepository{})
			n = res.RowsAffected
			return res.Error
		}); err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}
