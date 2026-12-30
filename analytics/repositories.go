package analytics

import (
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
// repository's id never changes, so only a new one costs a write.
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
