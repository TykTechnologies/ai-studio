package models

import (
	"bytes"
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// FileSighting is a version of an instruction file that a call had.
type FileSighting struct {
	Name           string // the base name
	HashVersion    int16
	Hash, PathHash []byte
	Flags          []string
	Confidence     string // contextledger.Confidence
}

// FlagNotApproved is the hub's flag of a file that nobody approved while
// LedgerSettings.RequireApprovedFiles is on.
const FlagNotApproved = "not_approved"

var fileVersions = versionTable{
	kind: IntegrityInstructionFile, name: "instruction_file_versions", model: &InstructionFileVersion{},
	key:     []string{"namespace", "name", "hash_version", "key_id", "content_hash"},
	text:    2,
	spans:   fileSpans,
	reopens: func(flags []string) bool { return slices.Contains(flags, contextledger.FlagPath) },
	session: betterFileSession,
}

// betterFileSession updates the row of a session that has one already: when the
// file may have been pasted at first and turns out to be the file, and when its
// path hides something. A path that hides something stays in the row, with its
// call.
func betterFileSession() clause.OnConflict {
	of := func(column string) clause.Assignment {
		return clause.Assignment{Column: clause.Column{Name: column},
			Value: gorm.Expr("CASE WHEN integrity_alert_sessions.hiding_path THEN integrity_alert_sessions." + column + " ELSE excluded." + column + " END")}
	}
	const sure = string(contextledger.ConfidenceHigh)
	return clause.OnConflict{Columns: []clause.Column{{Name: "alert_id"}, {Name: "app_id"}, {Name: "user_id"}, {Name: "session_id"}},
		DoUpdates: clause.Set{of("path_hash"), of("span_id"), of("seen_at"),
			{Column: clause.Column{Name: "hiding_path"}, Value: gorm.Expr("integrity_alert_sessions.hiding_path OR excluded.hiding_path")},
			{Column: clause.Column{Name: "confidence"}, Value: gorm.Expr("CASE WHEN integrity_alert_sessions.confidence = ? THEN integrity_alert_sessions.confidence ELSE excluded.confidence END", sure)}},
		Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("(excluded.hiding_path AND NOT integrity_alert_sessions.hiding_path) OR "+
			"(integrity_alert_sessions.confidence <> ? AND excluded.confidence = ?)", sure, sure)}}}
}

// seenFile is a version of an instruction file that a batch had.
type seenFile struct {
	InstructionFileVersion
	seenVersion
	sightingFlags []string // of all its sightings
}

// hidingPaths are the sessions that had it under a path that hides something.
func (f *seenFile) hidingPaths() (out []IntegrityAlertSession) {
	for _, s := range f.sessions {
		if s.HidingPath {
			out = append(out, s)
		}
	}
	return out
}

func compareFiles(a, b *InstructionFileVersion) int {
	return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.HashVersion, b.HashVersion), cmp.Compare(a.KeyID, b.KeyID),
		bytes.Compare(a.ContentHash, b.ContentHash))
}

// seenFiles are the versions the calls had, in the order of compareFiles. A
// call whose namespace is not known has none.
func seenFiles(calls []*LedgerCallRows, now time.Time) []*seenFile {
	var all []*seenFile
	for _, c := range calls {
		if c.Call.EdgeNamespace == nil {
			continue
		}
		at := seenAt(c, now)
		for _, s := range c.Files {
			// That it changed says something of the session, and what its path
			// hides of the path, not of the version.
			own := slices.DeleteFunc(slices.Clone(s.Flags), func(f string) bool { return f == contextledger.FlagChanged || f == contextledger.FlagPath })
			session := sessionOf(c, at)
			session.PathHash, session.Confidence, session.HidingPath = s.PathHash, s.Confidence, slices.Contains(s.Flags, contextledger.FlagPath)
			all = append(all, &seenFile{
				InstructionFileVersion: InstructionFileVersion{Namespace: *c.Call.EdgeNamespace, Name: s.Name, HashVersion: s.HashVersion,
					KeyID: c.Call.KeyID, ContentHash: s.Hash, IntegrityVersion: versionOf(c, own, at)},
				seenVersion:   seenVersion{sessions: []IntegrityAlertSession{session}},
				sightingFlags: s.Flags,
			})
		}
	}
	slices.SortStableFunc(all, func(a, b *seenFile) int {
		return cmp.Or(compareFiles(&a.InstructionFileVersion, &b.InstructionFileVersion), a.FirstSeenAt.Compare(b.FirstSeenAt))
	})
	var out []*seenFile
	for _, f := range all {
		if n := len(out); n > 0 && compareFiles(&out[n-1].InstructionFileVersion, &f.InstructionFileVersion) == 0 {
			first := out[n-1]
			first.seenAgain(&f.IntegrityVersion)
			first.sightingFlags = mergeFlags(first.sightingFlags, f.sightingFlags)
			first.sessions = append(first.sessions, f.sessions...)
			continue
		}
		out = append(out, f)
	}
	return out
}

// StoreInstructionFiles keeps the versions of the calls' instruction files
// inside tx, and raises an alert for each version nobody approved that hides
// text or changed in a session; with LedgerSettings.RequireApprovedFiles, for each
// version nobody approved. A session with a version that has an alert already is
// added to it, whatever that session's own call says. An approved version has an
// alert only for the sessions that had it under a path that hides something. It
// is as StoreToolDefinitions in all else.
func StoreInstructionFiles(tx *gorm.DB, calls []*LedgerCallRows, now time.Time) (opened int64, err error) {
	seen := seenFiles(calls, now.UTC())
	if len(seen) == 0 {
		return 0, nil
	}
	if err := loadFiles(tx, seen); err != nil {
		return 0, err
	}
	var write []*seenFile // new, or LastSeenAt is out of date
	for _, f := range seen {
		if f.ID == 0 || f.outdated(f.storedAt) {
			write = append(write, f)
		}
	}
	if len(write) > 0 {
		rows := make([]*InstructionFileVersion, len(write))
		for i, f := range write {
			row := f.InstructionFileVersion
			row.ID = 0 // the version tells which row it is
			rows[i] = &row
		}
		if err := fileVersions.store(tx, rows); err != nil {
			return 0, err
		}
		// Another replica may have stored some of them, or approved one.
		if err := loadFiles(tx, write); err != nil {
			return 0, err
		}
	}
	return alertFiles(tx, slices.DeleteFunc(seen, func(f *seenFile) bool { return f.ID == 0 }))
}

// alertFiles raises the alerts of versions.
func alertFiles(tx *gorm.DB, seen []*seenFile) (opened int64, err error) {
	var pending, approved []*seenFile
	for _, f := range seen {
		if f.Status == IntegrityPending {
			pending = append(pending, f)
		} else {
			approved = append(approved, f)
		}
	}
	var alerts []*IntegrityAlert
	sessions := map[uint][]IntegrityAlertSession{}
	add := func(f *seenFile, flags []string, of []IntegrityAlertSession) {
		alerts = append(alerts, &IntegrityAlert{Kind: IntegrityInstructionFile, VersionID: f.ID, Status: IntegrityAlertOpen, Flags: flags,
			OpenedAt: f.LastSeenAt, LastSeenAt: f.LastSeenAt})
		sessions[f.ID] = of
	}
	if len(pending) > 0 {
		var required []bool // no row: off
		if err := tx.Model(&LedgerSettings{}).Where("id = ?", 1).Pluck("require_approved_files", &required).Error; err != nil {
			return 0, err
		}
		alerted, err := alertedFiles(tx, pending)
		if err != nil {
			return 0, err
		}
		pending = slices.DeleteFunc(pending, func(f *seenFile) bool {
			f.sightingFlags = mergeFlags(f.Flags, f.sightingFlags)
			if slices.Contains(required, true) {
				f.sightingFlags = mergeFlags(f.sightingFlags, []string{FlagNotApproved})
				return false
			}
			return !contextledger.Alarming(f.sightingFlags) && !alerted[f.ID]
		})
		now, err := approvedFiles(tx, pending) // since they were loaded
		if err != nil {
			return 0, err
		}
		for _, f := range pending {
			if now[f.ID] {
				approved = append(approved, f)
			} else {
				add(f, f.sightingFlags, f.sessions)
			}
		}
	}
	for _, f := range approved {
		if of := f.hidingPaths(); len(of) > 0 {
			add(f, []string{contextledger.FlagPath}, of)
		}
	}
	return storeIntegrityAlerts(tx, fileVersions, alerts, sessions)
}

// approvedFiles are the versions that are approved by now, by their ids.
func approvedFiles(tx *gorm.DB, files []*seenFile) (map[uint]bool, error) {
	return fileIDs(files, func(versions []uint) *gorm.DB {
		return tx.Model(&InstructionFileVersion{}).Select("id").Where("id IN ? AND status = ?", versions, IntegrityApproved)
	})
}

// alertedFiles are the versions that have an alert, by their ids.
func alertedFiles(tx *gorm.DB, files []*seenFile) (map[uint]bool, error) {
	return fileIDs(files, func(versions []uint) *gorm.DB {
		return tx.Model(&IntegrityAlert{}).Select("version_id").Where("kind = ? AND version_id IN ?", IntegrityInstructionFile, versions)
	})
}

// fileIDs are the ids that a query finds of files.
func fileIDs(files []*seenFile, query func(versions []uint) *gorm.DB) (map[uint]bool, error) {
	out := map[uint]bool{}
	for batch := range slices.Chunk(files, integrityBatch) {
		versions := make([]uint, len(batch))
		for i, f := range batch {
			versions[i] = f.ID
		}
		var ids []uint
		if err := query(versions).Scan(&ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			out[id] = true
		}
	}
	return out, nil
}

// loadFiles gives each version its row's id, status, flags and time, if it has
// a row.
func loadFiles(tx *gorm.DB, seen []*seenFile) error {
	for batch := range slices.Chunk(seen, integrityBatch) {
		namespaces, names, hashes := make([]string, len(batch)), make([]string, len(batch)), make([][]byte, len(batch))
		versions, keys := make([]int16, len(batch)), make([]int32, len(batch))
		for i, f := range batch {
			namespaces[i], names[i], hashes[i], versions[i], keys[i] = f.Namespace, f.Name, f.ContentHash, f.HashVersion, f.KeyID
		}
		var rows []InstructionFileVersion
		if err := tx.Where("namespace IN ? AND name IN ? AND hash_version IN ? AND key_id IN ? AND content_hash IN ?",
			distinct(namespaces), distinct(names), distinct(versions), distinct(keys), hashes).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			at, ok := slices.BinarySearchFunc(batch, &r, func(f *seenFile, r *InstructionFileVersion) int { return compareFiles(&f.InstructionFileVersion, r) })
			if ok {
				f := batch[at]
				f.ID, f.Status, f.Flags, f.storedAt = r.ID, r.Status, r.Flags, r.LastSeenAt
			}
		}
	}
	return nil
}

// PruneInstructionFiles deletes versions as PruneToolDefinitionPins does.
func PruneInstructionFiles(db *gorm.DB, now time.Time) (int64, error) {
	return fileVersions.prune(db, now)
}

func fileSpans(queries []*gorm.DB) ([]versionSpan, error) {
	var files []InstructionFileVersion
	for _, q := range queries {
		var rows []InstructionFileVersion
		if err := q.Find(&rows).Error; err != nil {
			return nil, err
		}
		files = append(files, rows...)
	}
	slices.SortFunc(files, func(a, b InstructionFileVersion) int { return compareFiles(&a, &b) })
	spans := make([]versionSpan, len(files))
	for i, f := range files {
		spans[i] = versionSpan{f.ID, f.LastAppID, f.LastSpanID}
	}
	return spans, nil
}
