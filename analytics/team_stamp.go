package analytics

import (
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// teamStampTTL bounds how long a record keeps being attributed to an App's
// (or user's) previous team after it moves.
const teamStampTTL = time.Minute

// teamStamper attributes spend records to a team and a project before they
// are written: proxy and edge records follow their App's team and project,
// chat records (no App) follow the chatting user's budget team. A record
// that already names a project (an async native batch, a chat session's
// project) keeps it. Every record with a project gets that project's budget
// code as it is now, a snapshot that renaming the code later never rewrites.
// Proxy logs get their App's project. It runs on the analytics writer
// goroutine, off the request path, and caches lookups briefly, so an App
// pinned to another project charges it from at most teamStampTTL later.
type teamStamper struct {
	db    *gorm.DB
	mu    sync.Mutex
	apps  map[uint]stampEntry
	users map[uint]stampEntry
	// projects caches each project's budget code (deleted and archived
	// projects included; "" for an unknown ID).
	projects map[uint]codeEntry
	now      func() time.Time
	// swept is when expired entries were last dropped, so the caches hold
	// roughly the IDs seen in the last two TTLs rather than every ID ever.
	swept time.Time
}

type stampEntry struct {
	teamID *uint
	// projectID is the App's project; users have none.
	projectID *uint
	at        time.Time
}

type codeEntry struct {
	code string
	at   time.Time
}

func newTeamStamper(db *gorm.DB) *teamStamper {
	return &teamStamper{
		db:       db,
		apps:     map[uint]stampEntry{},
		users:    map[uint]stampEntry{},
		projects: map[uint]codeEntry{},
		now:      time.Now,
	}
}

// stamp sets rec.TeamID when the caller has not.
func (t *teamStamper) stamp(rec *models.LLMChatRecord) {
	t.stampBatch([]*models.LLMChatRecord{rec})
}

// stampBatch sets TeamID, ProjectID and BudgetCode on every record the
// caller has not stamped (see teamStamper). Cache misses are resolved
// together, so a batch costs a fixed handful of queries however many Apps,
// users and projects it carries.
func (t *teamStamper) stampBatch(records []*models.LLMChatRecord) {
	if t == nil || len(records) == 0 {
		return
	}
	now := t.now()

	// What the cache cannot answer.
	var missingApps, missingUsers []uint
	t.mu.Lock()
	seenApp, seenUser := map[uint]bool{}, map[uint]bool{}
	for _, rec := range records {
		if rec == nil {
			continue
		}
		switch {
		case rec.AppID != 0:
			if rec.TeamID != nil && rec.ProjectID != nil {
				continue
			}
			if !t.freshAppLocked(rec.AppID, now) && !seenApp[rec.AppID] {
				seenApp[rec.AppID] = true
				missingApps = append(missingApps, rec.AppID)
			}
		case rec.TeamID != nil:
		case rec.UserID != 0:
			if e, ok := t.users[rec.UserID]; (!ok || now.Sub(e.at) >= teamStampTTL) && !seenUser[rec.UserID] {
				seenUser[rec.UserID] = true
				missingUsers = append(missingUsers, rec.UserID)
			}
		}
	}
	t.mu.Unlock()

	appRefs, appErr := t.appRefs(missingApps)
	if appErr != nil {
		logger.Debugf("analytics: resolving teams and projects of %d apps: %v", len(missingApps), appErr)
	}
	userTeams := map[uint]*uint{}
	if len(missingUsers) > 0 {
		var err error
		if userTeams, err = models.ResolveBudgetTeams(t.db, missingUsers); err != nil {
			logger.Debugf("analytics: resolving teams of %d users: %v", len(missingUsers), err)
			userTeams = nil
		}
	}

	t.mu.Lock()
	t.sweepLocked(now)
	// Cache every answer, including "no team", so unknown IDs are not
	// looked up again on every batch. A failed lookup is not cached.
	if appErr == nil {
		for _, id := range missingApps {
			r := appRefs[id]
			t.apps[id] = stampEntry{teamID: r.TeamID, projectID: r.ProjectID, at: now}
		}
	}
	if userTeams != nil {
		for _, id := range missingUsers {
			t.users[id] = stampEntry{teamID: userTeams[id], at: now}
		}
	}
	for _, rec := range records {
		if rec == nil {
			continue
		}
		switch {
		case rec.AppID != 0:
			e := t.apps[rec.AppID]
			if rec.TeamID == nil {
				rec.TeamID = copyTeamID(e.teamID)
			}
			if rec.ProjectID == nil {
				rec.ProjectID = copyTeamID(e.projectID)
			}
		case rec.TeamID == nil && rec.UserID != 0:
			rec.TeamID = copyTeamID(t.users[rec.UserID].teamID)
		}
	}
	t.mu.Unlock()

	t.stampCodes(records, now)
}

// freshAppLocked reports whether the cache holds an unexpired entry for the
// App. t.mu is held.
func (t *teamStamper) freshAppLocked(appID uint, now time.Time) bool {
	e, ok := t.apps[appID]
	return ok && now.Sub(e.at) < teamStampTTL
}

// stampCodes sets BudgetCode on every record that has a project and no
// code yet, reading the codes the cache cannot answer in one go.
func (t *teamStamper) stampCodes(records []*models.LLMChatRecord, now time.Time) {
	var missing []uint
	seen := map[uint]bool{}
	t.mu.Lock()
	for _, rec := range records {
		if rec == nil || rec.ProjectID == nil || rec.BudgetCode != "" {
			continue
		}
		id := *rec.ProjectID
		if e, ok := t.projects[id]; (!ok || now.Sub(e.at) >= teamStampTTL) && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	t.mu.Unlock()

	codes, err := t.projectCodes(missing)
	if err != nil {
		logger.Debugf("analytics: resolving budget codes of %d projects: %v", len(missing), err)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil {
		for _, id := range missing {
			t.projects[id] = codeEntry{code: codes[id], at: now}
		}
	}
	for _, rec := range records {
		if rec == nil || rec.ProjectID == nil || rec.BudgetCode != "" {
			continue
		}
		rec.BudgetCode = t.projects[*rec.ProjectID].code
	}
}

// stampLogs sets ProjectID on every proxy log the caller has not stamped,
// from its App (see teamStamper), sharing the App cache with stampBatch.
func (t *teamStamper) stampLogs(logs []*models.ProxyLog) {
	if t == nil || len(logs) == 0 {
		return
	}
	now := t.now()
	var missing []uint
	seen := map[uint]bool{}
	t.mu.Lock()
	for _, l := range logs {
		if l == nil || l.ProjectID != nil || l.AppID == 0 {
			continue
		}
		if !t.freshAppLocked(l.AppID, now) && !seen[l.AppID] {
			seen[l.AppID] = true
			missing = append(missing, l.AppID)
		}
	}
	t.mu.Unlock()

	refs, err := t.appRefs(missing)
	if err != nil {
		logger.Debugf("analytics: resolving projects of %d apps: %v", len(missing), err)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	t.sweepLocked(now)
	if err == nil {
		for _, id := range missing {
			r := refs[id]
			t.apps[id] = stampEntry{teamID: r.TeamID, projectID: r.ProjectID, at: now}
		}
	}
	for _, l := range logs {
		if l == nil || l.ProjectID != nil || l.AppID == 0 {
			continue
		}
		l.ProjectID = copyTeamID(t.apps[l.AppID].projectID)
	}
}

// sweepLocked drops expired entries at most once per TTL. t.mu is held.
func (t *teamStamper) sweepLocked(now time.Time) {
	if now.Sub(t.swept) < teamStampTTL {
		return
	}
	for id, e := range t.apps {
		if now.Sub(e.at) >= teamStampTTL {
			delete(t.apps, id)
		}
	}
	for id, e := range t.users {
		if now.Sub(e.at) >= teamStampTTL {
			delete(t.users, id)
		}
	}
	for id, e := range t.projects {
		if now.Sub(e.at) >= teamStampTTL {
			delete(t.projects, id)
		}
	}
	t.swept = now
}

// appRef is what a record takes from its App.
type appRef struct {
	TeamID    *uint
	ProjectID *uint
}

// appRefs reads the team and project of each App, deleted ones included
// (their late records still belong to them), in bounded IN lists.
func (t *teamStamper) appRefs(ids []uint) (map[uint]appRef, error) {
	out := make(map[uint]appRef, len(ids))
	for start := 0; start < len(ids); start += stampChunk {
		end := start + stampChunk
		if end > len(ids) {
			end = len(ids)
		}
		var apps []models.App
		if err := t.db.Unscoped().Select("id", "team_id", "project_id").Where("id IN ?", ids[start:end]).Find(&apps).Error; err != nil {
			return nil, err
		}
		for _, a := range apps {
			out[a.ID] = appRef{TeamID: a.TeamID, ProjectID: a.ProjectID}
		}
	}
	return out, nil
}

// projectCodes reads the budget code of each project, deleted ones included,
// in bounded IN lists.
func (t *teamStamper) projectCodes(ids []uint) (map[uint]string, error) {
	out := make(map[uint]string, len(ids))
	for start := 0; start < len(ids); start += stampChunk {
		end := start + stampChunk
		if end > len(ids) {
			end = len(ids)
		}
		var projects []models.Project
		if err := t.db.Unscoped().Select("id", "budget_code").Where("id IN ?", ids[start:end]).Find(&projects).Error; err != nil {
			return nil, err
		}
		for _, p := range projects {
			out[p.ID] = p.BudgetCode
		}
	}
	return out, nil
}

// stampChunk bounds the IDs in one IN list (SQLite allows 999 variables).
const stampChunk = 500

// copyTeamID gives each record its own pointer, so no two records (or the
// cache) share one. It copies project IDs too.
func copyTeamID(id *uint) *uint {
	if id == nil {
		return nil
	}
	v := *id
	return &v
}
