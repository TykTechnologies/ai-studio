package models

import (
	"errors"
	"slices"
	"strings"
	"sync"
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
// have no repository: a checkout without a remote, or with one that is no address
// on a server, such as a directory.
func (r *VCSReport) BeforeSave(*gorm.DB) error {
	r.Type = vcsref.CleanType(r.Type)
	r.Revision, _ = vcsref.CleanRevision(r.Revision)
	r.Repository, _ = vcsref.CleanURL(r.Repository)
	return nil
}

const (
	// VCSReportLife is how long a report counts after it came, or after a call
	// of its session last needed it (SessionVCSReports).
	VCSReportLife = 8 * 24 * time.Hour
	// VCSReportKept is how long a report counts at least after the last call of its
	// session. The rest of its life keeps a session from writing for every call.
	VCSReportKept = 7 * 24 * time.Hour
	// MaxVCSReports is how many reports a user has per App. The client names the
	// sessions, so a further one takes the place of the user's oldest.
	MaxVCSReports = 1000
)

// SaveVCSReport stores r, received at now, in place of an earlier one of the
// session. One without a repository only removes that; one with an address that
// cannot be stored changes nothing.
func SaveVCSReport(db *gorm.DB, r VCSReport, now time.Time) error {
	if _, ok := vcsref.CleanURL(r.Repository); r.Repository != "" && !ok {
		return errRepositoryAddress
	}
	r.ID, r.ReceivedAt, r.ExpiresAt = 0, now.UTC(), now.UTC().Add(VCSReportLife)
	own := db.Where("app_id = ? AND user_id = ?", r.AppID, r.UserID)
	if r.Repository == "" {
		return own.Where("session_id = ?", r.SessionID).Delete(&VCSReport{}).Error
	}
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "app_id"}, {Name: "user_id"}, {Name: "session_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"type", "repository", "revision", "received_at", "expires_at"}),
	}).Create(&r).Error; err != nil {
		return err
	}
	var over []uint
	if err := db.Model(&VCSReport{}).Where("app_id = ? AND user_id = ?", r.AppID, r.UserID).
		Order("expires_at DESC, id DESC").Offset(MaxVCSReports).Limit(MaxVCSReports).Pluck("id", &over).Error; err != nil || len(over) == 0 {
		return err
	}
	return db.Where("id IN ?", over).Delete(&VCSReport{}).Error
}

// ReportedSession returns the session whose report says on what rec worked. ok is
// false if none can: the call says it itself, has no session, is the gateway's own,
// or nobody signed in, as only a signed-in user reports.
func ReportedSession(rec *LLMChatRecord) (key SessionKey, ok bool) {
	key, ok = SessionKeyOf(rec)
	return key, ok && key.UserID != 0 && rec.VCS.Repository == "" && !rec.InteractionType.OwnCall()
}

// SessionVCSReports returns the reports of sessions that count at now, and keeps
// them for as long as the sessions have calls.
func SessionVCSReports(db *gorm.DB, sessions []SessionKey, now time.Time) (map[SessionKey]vcsref.Reference, error) {
	now = now.UTC()
	out, ending, err := readVCSReports(db, sessions, now)
	if err != nil {
		return nil, err
	}
	for chunk := range slices.Chunk(ending, sessionChunk) {
		if err := db.Model(&VCSReport{}).Where("id IN ?", chunk).UpdateColumn("expires_at", now.Add(VCSReportLife)).Error; err != nil {
			return out, err
		}
	}
	return out, nil
}

// PeekVCSReports is SessionVCSReports for one who only looks: no report lasts
// longer for it.
func PeekVCSReports(db *gorm.DB, sessions []SessionKey, now time.Time) (map[SessionKey]vcsref.Reference, error) {
	out, _, err := readVCSReports(db, sessions, now.UTC())
	return out, err
}

// readVCSReports returns the reports of sessions that count at now, and the ids of
// those that end before VCSReportKept.
func readVCSReports(db *gorm.DB, sessions []SessionKey, now time.Time) (out map[SessionKey]vcsref.Reference, ending []uint, err error) {
	out = map[SessionKey]vcsref.Reference{}
	for chunk := range slices.Chunk(sessions, sessionChunk) {
		// Many users have the same session ids: name exactly the ones wanted.
		type owner struct{ app, user uint }
		ids := map[owner][]string{}
		for _, k := range chunk {
			o := owner{k.AppID, k.UserID}
			ids[o] = append(ids[o], k.SessionID)
		}
		var where []string
		var args []any
		for o, of := range ids {
			where = append(where, "app_id = ? AND user_id = ? AND session_id IN ?")
			args = append(args, o.app, o.user, of)
		}
		var found []VCSReport
		if err := db.Where("("+strings.Join(where, ") OR (")+")", args...).Where("expires_at > ?", now).Find(&found).Error; err != nil {
			return nil, nil, err
		}
		for _, r := range found {
			k := SessionKey{AppID: r.AppID, UserID: r.UserID, SessionID: r.SessionID}
			out[k] = vcsref.Reference{Type: r.Type, Repository: r.Repository, Revision: r.Revision}
			if r.ExpiresAt.Sub(now) < VCSReportKept {
				ending = append(ending, r.ID)
			}
		}
	}
	return out, ending, nil
}

// HasVCSReports reports whether any report counts at now.
func HasVCSReports(db *gorm.DB, now time.Time) (bool, error) {
	var found []uint
	err := db.Model(&VCSReport{}).Where("expires_at > ?", now.UTC()).Limit(1).Pluck("id", &found).Error
	return len(found) > 0, err
}

// vcsReportsEvery is how often a process looks whether there are any reports of
// working copies. While there are none, nothing else is asked.
const vcsReportsEvery = 5 * time.Second

// VCSReportsSeen remembers whether any report counts.
type VCSReportsSeen struct {
	// none is as last read, and at when that was asked. Until the first answer,
	// there can be some.
	mu   sync.Mutex
	none bool
	at   time.Time
}

// Any says whether there can be any. At most one caller every 5 seconds asks the
// database; the others get the last answer and do not wait for it.
func (s *VCSReportsSeen) Any(db *gorm.DB, now time.Time) (bool, error) {
	s.mu.Lock()
	last := !s.none
	if !s.at.IsZero() && now.Sub(s.at) < vcsReportsEvery {
		s.mu.Unlock()
		return last, nil
	}
	s.at = now // also if it fails: not one try for each call
	s.mu.Unlock()
	has, err := HasVCSReports(db, now)
	if err != nil {
		return last, err
	}
	s.mu.Lock()
	if has || s.at.Equal(now) { // a late "none" can be out of date
		s.none = !has
	}
	s.mu.Unlock()
	return has, nil
}

// PruneVCSReports deletes up to limit reports that do not count any more at now.
func PruneVCSReports(db *gorm.DB, now time.Time, limit int) (deleted int64, err error) {
	var ids []uint
	if err := db.Model(&VCSReport{}).Where("expires_at <= ?", now.UTC()).Order("expires_at").Limit(limit).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return 0, err
	}
	// Again: a call or a new report can have renewed one meanwhile.
	res := db.Where("id IN ? AND expires_at <= ?", ids, now.UTC()).Delete(&VCSReport{})
	return res.RowsAffected, res.Error
}

// DeleteUserVCSReports deletes the reports of a user, with the user.
func DeleteUserVCSReports(db *gorm.DB, userID uint) error {
	return db.Where("user_id = ?", userID).Delete(&VCSReport{}).Error
}

// deleteSessionVCSReports deletes the reports of an App's session, for an erasure.
//
// sessions are the ids that agent tracing has for it. It finds a session by App and
// declared id and not by user, so it has the calls of every user with that id, and
// all of them are erased: so are the reports of every user with it.
//
// A call can have another session id in its usage record, which is the one that
// counts for a report. Those of the calls with spans are looked up. There the record
// says whose session it is, and only that user's report goes.
func deleteSessionVCSReports(db *gorm.DB, appID uint, sessions []string, spans [][]byte) (int64, error) {
	byUser := map[uint][]string{}
	for chunk := range slices.Chunk(spans, purgeChunk) {
		var calls []struct {
			IdentityUserID uint
			SessionID      string
		}
		of, args := callSpansSQL(db, AgentTraceAppScope{AllApps: true}, "s.app_id = ? AND s.span_id IN ?", appID, chunk)
		if err := db.Raw(`WITH spans AS (`+of+`)
			SELECT DISTINCT r.identity_user_id, r.session_id FROM spans JOIN llm_chat_records r ON r.id = spans.call_id
			WHERE r.session_id <> '' AND r.identity_user_id IS NOT NULL`, args...).Scan(&calls).Error; err != nil {
			return 0, err
		}
		for _, c := range calls {
			byUser[c.IdentityUserID] = append(byUser[c.IdentityUserID], c.SessionID)
		}
	}
	res := db.Where("app_id = ? AND session_id IN ?", appID, sessions).Delete(&VCSReport{})
	total := res.RowsAffected
	if res.Error != nil {
		return total, res.Error
	}
	for user, ids := range byUser {
		for chunk := range slices.Chunk(ids, purgeChunk) {
			res := db.Where("app_id = ? AND user_id = ? AND session_id IN ?", appID, user, chunk).Delete(&VCSReport{})
			total += res.RowsAffected
			if res.Error != nil {
				return total, res.Error
			}
		}
	}
	return total, nil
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
