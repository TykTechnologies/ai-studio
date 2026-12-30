package analytics

import (
	"errors"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/lrucache"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// maxCachedRepositories bounds the repository ids kept in memory. Clients name
// the repositories.
const maxCachedRepositories = 10_000

// repositories sets the repository and revision of chat records before they are
// written (vcs_repository_id, vcs_revision), from what their caller said. A
// repository's id never changes, so only a new one costs a write. But one that
// nothing refers to is deleted some day, so what stores the records runs in store.
type repositories struct {
	db  *gorm.DB
	ids *lrucache.Cache[uint]
}

func newRepositories(db *gorm.DB) *repositories {
	return &repositories{db: db, ids: lrucache.New[uint](maxCachedRepositories)}
}

// stamp sets the columns of records. When the repositories cannot be read or
// written, the records are stored without: that is no reason to lose spend.
func (s *repositories) stamp(records ...*models.LLMChatRecord) {
	found := map[string]uint{}
	var missing []vcsref.Reference
	for _, rec := range records {
		if rec == nil || rec.VCS.Repository == "" {
			continue
		}
		if _, ok := found[rec.VCS.Repository]; ok {
			continue
		}
		if id, ok := s.ids.Get(rec.VCS.Repository); ok {
			found[rec.VCS.Repository] = id
		} else {
			missing = append(missing, rec.VCS)
		}
	}
	if len(missing) > 0 {
		ids, err := models.VCSRepositoryIDs(s.db, missing)
		if err != nil {
			logger.Log.Warn().Str("error", sanitizeError(err)).Int("repositories", len(missing)).
				Msg("Repositories not recorded; their calls are stored without one")
		}
		for repository, id := range ids {
			s.ids.Add(repository, id)
			found[repository] = id
		}
	}
	for _, rec := range records {
		if rec == nil {
			continue
		}
		if id, ok := found[rec.VCS.Repository]; ok {
			rec.VCSRepositoryID, rec.VCSRevision = &id, rec.VCS.Revision
		}
	}
}

// errRepositoryGone is what hold returns when a repository was deleted since its
// id was read.
var errRepositoryGone = errors.New("a repository was deleted since its id was read")

// hold keeps the repositories of records, which tx stored, until tx ends.
func (s *repositories) hold(tx *gorm.DB, records []*models.LLMChatRecord) error {
	ids := repositoryIDs(records)
	if len(ids) == 0 {
		return nil
	}
	held, err := models.HoldVCSRepositories(tx, ids)
	if err != nil {
		return err
	}
	if len(held) < len(ids) {
		return errRepositoryGone
	}
	return nil
}

// store runs fn, which stores records and calls hold in one transaction. If a
// repository is gone, it is created again; if that happens twice, the records are
// stored without repositories, which is no reason to lose spend.
func (s *repositories) store(records []*models.LLMChatRecord, fn func() error) error {
	err := fn()
	for again := true; errors.Is(err, errRepositoryGone); again = false {
		for _, r := range records {
			if r != nil {
				s.ids.Remove(r.VCS.Repository)
				r.ID, r.VCSRepositoryID, r.VCSRevision = 0, nil, "" // the insert was rolled back
			}
		}
		if again {
			s.stamp(records...)
		}
		err = fn()
	}
	return err
}

// repositoryIDs are the repositories of records, sorted.
func repositoryIDs(records []*models.LLMChatRecord) (ids []uint) {
	for _, r := range records {
		if r != nil && r.VCSRepositoryID != nil {
			ids = append(ids, *r.VCSRepositoryID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
