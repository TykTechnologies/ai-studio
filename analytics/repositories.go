package analytics

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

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

	// reports says whether any report counts, as last read, and reportsAt when
	// that was asked. Until the first answer, there can be some.
	mu        sync.Mutex
	reports   bool
	reportsAt time.Time
}

// reportsEvery is how often a process looks whether there are any reports of
// working copies. While there are none, storing calls costs no other query.
const reportsEvery = 5 * time.Second

// hasReports says whether there can be any. At most one caller every 5 seconds
// asks the database; the others go by the last answer and don't wait for it.
func (s *repositories) hasReports(now time.Time) (bool, error) {
	s.mu.Lock()
	last := s.reports
	if !s.reportsAt.IsZero() && now.Sub(s.reportsAt) < reportsEvery {
		s.mu.Unlock()
		return last, nil
	}
	s.reportsAt = now // also if it fails: not one try for each call
	s.mu.Unlock()
	has, err := models.HasVCSReports(s.db, now)
	if err != nil {
		return last, err
	}
	s.mu.Lock()
	if has || s.reportsAt.Equal(now) { // a late "none" can be out of date
		s.reports = has
	}
	s.mu.Unlock()
	return has, nil
}

func newRepositories(db *gorm.DB) *repositories {
	return &repositories{db: db, reports: true, ids: lrucache.New[uint](maxCachedRepositories)}
}

// stamp sets the columns of records. When the repositories cannot be read or
// written, the records are stored without: that is no reason to lose spend.
func (s *repositories) stamp(records ...*models.LLMChatRecord) {
	s.fromReports(records)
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

// fromReports gives the calls of a session that did not say on what they worked
// the working copy that tyk-ai reported for it (models.VCSReport).
func (s *repositories) fromReports(records []*models.LLMChatRecord) {
	session := func(rec *models.LLMChatRecord) (models.SessionKey, bool) {
		key, ok := models.SessionKeyOf(rec)
		// Only a signed-in user reports.
		return key, ok && key.UserID != 0 && rec.VCS.Repository == "" && !rec.InteractionType.OwnCall()
	}
	var keys []models.SessionKey
	seen := map[models.SessionKey]bool{}
	for _, rec := range records {
		if key, ok := session(rec); ok && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return
	}
	now := time.Now()
	has, err := s.hasReports(now)
	var reports map[models.SessionKey]vcsref.Reference
	if has {
		reports, err = models.SessionVCSReports(s.db, keys, now)
	}
	if err != nil {
		logger.Log.Warn().Str("error", sanitizeError(err)).Int("sessions", len(keys)).
			Msg("Reports of working copies not read; calls of these sessions may be stored without a repository")
	}
	for _, rec := range records {
		if key, ok := session(rec); ok {
			rec.VCS = reports[key]
		}
	}
}

// repositoriesGoneError is what hold returns when repositories were deleted since
// their ids were read, or, with err, when it could not find out.
type repositoriesGoneError struct {
	ids map[uint]bool
	err error
}

func (e *repositoriesGoneError) Error() string {
	if e.err != nil {
		return "holding repositories: " + e.err.Error()
	}
	return fmt.Sprintf("%d repositories were deleted since their ids were read", len(e.ids))
}

func (e *repositoriesGoneError) Unwrap() error { return e.err }

// hold keeps the repositories with ids, those of the records that tx stored
// (repositoryIDs), until tx ends.
func (s *repositories) hold(tx *gorm.DB, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	held, err := models.HoldVCSRepositories(tx, ids)
	gone := map[uint]bool{}
	for _, id := range ids {
		if err != nil || !held[id] {
			gone[id] = true
		}
	}
	if len(gone) > 0 {
		return &repositoriesGoneError{ids: gone, err: err}
	}
	return nil
}

// store runs fn, which stores records and calls hold in one transaction. If a
// repository is gone, it is created again; if one is gone again, or they cannot be
// held, its records are stored without it: that is no reason to lose spend. Each
// further round has fewer repositories, so it ends. fn can run several times: it
// assigns the ids of all other rows it stores anew.
func (s *repositories) store(records []*models.LLMChatRecord, fn func() error) error {
	err := fn()
	for first := true; ; first = false {
		var gone *repositoriesGoneError
		if !errors.As(err, &gone) {
			return err
		}
		for _, r := range records {
			if r == nil {
				continue
			}
			r.ID = 0 // the insert was rolled back
			if r.VCSRepositoryID != nil && gone.ids[*r.VCSRepositoryID] {
				s.ids.Remove(r.VCS.Repository)
				r.VCSRepositoryID, r.VCSRevision = nil, ""
			}
		}
		if gone.err != nil {
			logger.Log.Warn().Str("error", sanitizeError(gone.err)).Int("repositories", len(gone.ids)).
				Msg("Repositories not held; their calls are stored without one")
		} else if first {
			s.stamp(records...)
		}
		err = fn()
	}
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
