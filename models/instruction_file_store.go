package models

import (
	"bytes"
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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

// seenFile is a version with the sessions of a batch that had it.
type seenFile struct {
	InstructionFileVersion
	sightingFlags []string // of all its sightings
	sessions      []IntegrityAlertSession
	storedAt      time.Time // LastSeenAt of its row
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
		at := c.Call.CalledAt.UTC()
		if at.After(now) { // an edge whose clock is ahead
			at = now
		}
		for _, s := range c.Files {
			// That it changed says something of the session, not of the version.
			own := slices.DeleteFunc(slices.Clone(s.Flags), func(f string) bool { return f == contextledger.FlagChanged })
			all = append(all, &seenFile{
				InstructionFileVersion: InstructionFileVersion{Namespace: *c.Call.EdgeNamespace, Name: s.Name, HashVersion: s.HashVersion,
					KeyID: c.Call.KeyID, ContentHash: s.Hash,
					IntegrityVersion: IntegrityVersion{Status: IntegrityPending, Flags: own, FirstSeenAt: at, LastSeenAt: at,
						LastAppID: c.Call.AppID, LastSpanID: c.SpanID}},
				sightingFlags: s.Flags,
				sessions: []IntegrityAlertSession{{AppID: c.Call.AppID, UserID: c.Call.UserID, SessionID: c.Call.SessionID,
					AgentType: c.AgentType, SpanID: c.SpanID, IntegrityCaller: callerOf(c), PathHash: s.PathHash, Confidence: s.Confidence, SeenAt: at}},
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
			first.LastSeenAt, first.LastAppID, first.LastSpanID = f.LastSeenAt, f.LastAppID, f.LastSpanID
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
// added to it, whatever that session's own call says. It is as
// StoreToolDefinitions in all else.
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
		if f.ID == 0 || f.LastSeenAt.Sub(f.storedAt) >= integritySeenEvery {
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
		if err := tx.Clauses(seenLater("instruction_file_versions", []string{"last_seen_at", "last_app_id", "last_span_id"},
			"namespace", "name", "hash_version", "key_id", "content_hash")).CreateInBatches(rows, 100).Error; err != nil {
			return 0, err
		}
		// Another replica may have stored some of them, or approved one.
		if err := loadFiles(tx, write); err != nil {
			return 0, err
		}
	}
	pending := slices.DeleteFunc(seen, func(f *seenFile) bool { return f.ID == 0 || f.Status != IntegrityPending })
	if len(pending) == 0 {
		return 0, nil
	}
	var required []bool // no row: off
	if err := tx.Model(&LedgerSettings{}).Where("id = ?", 1).Pluck("require_approved_files", &required).Error; err != nil {
		return 0, err
	}
	alerted, err := alertedFiles(tx, pending)
	if err != nil {
		return 0, err
	}
	var alerts []*IntegrityAlert
	sessions := map[uint][]IntegrityAlertSession{}
	for _, f := range pending {
		flags := mergeFlags(f.Flags, f.sightingFlags)
		if slices.Contains(required, true) {
			flags = mergeFlags(flags, []string{FlagNotApproved})
		} else if !contextledger.Alarming(flags) && !alerted[f.ID] {
			continue
		}
		alerts = append(alerts, &IntegrityAlert{Kind: IntegrityInstructionFile, VersionID: f.ID, Status: IntegrityAlertOpen, Flags: flags,
			OpenedAt: f.LastSeenAt, LastSeenAt: f.LastSeenAt})
		sessions[f.ID] = f.sessions
	}
	approved := map[uint]bool{} // since they were loaded
	for batch := range slices.Chunk(alerts, integrityBatch) {
		versions := make([]uint, len(batch))
		for i, a := range batch {
			versions[i] = a.VersionID
		}
		var ids []uint
		if err := tx.Model(&InstructionFileVersion{}).Where("id IN ? AND status = ?", versions, IntegrityApproved).Pluck("id", &ids).Error; err != nil {
			return 0, err
		}
		for _, id := range ids {
			approved[id] = true
		}
	}
	alerts = slices.DeleteFunc(alerts, func(a *IntegrityAlert) bool { return approved[a.VersionID] })
	return storeIntegrityAlerts(tx, IntegrityInstructionFile, alerts, sessions)
}

// alertedFiles are the versions that have an alert, by their ids.
func alertedFiles(tx *gorm.DB, files []*seenFile) (map[uint]bool, error) {
	out := map[uint]bool{}
	for batch := range slices.Chunk(files, integrityBatch) {
		versions := make([]uint, len(batch))
		for i, f := range batch {
			versions[i] = f.ID
		}
		var ids []uint
		if err := tx.Model(&IntegrityAlert{}).Where("kind = ? AND version_id IN ?", IntegrityInstructionFile, versions).Pluck("version_id", &ids).Error; err != nil {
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
		for i, f := range batch {
			namespaces[i], names[i], hashes[i] = f.Namespace, f.Name, f.ContentHash
		}
		var rows []InstructionFileVersion
		if err := tx.Where("namespace IN ? AND name IN ? AND content_hash IN ?", distinct(namespaces), distinct(names), hashes).Find(&rows).Error; err != nil {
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
	res := db.Where("status = ? AND last_seen_at < ?", IntegrityPending, now.UTC().Add(-pendingPinRetention)).
		Where("NOT EXISTS (SELECT 1 FROM integrity_alerts a WHERE a.kind = ? AND a.version_id = instruction_file_versions.id)", IntegrityInstructionFile).
		Delete(&InstructionFileVersion{})
	return res.RowsAffected, res.Error
}

// forgetFileSpans is forgetIntegritySpans for the instruction files.
func forgetFileSpans(db *gorm.DB, appID uint, spanIDs [][]byte) error {
	var files []InstructionFileVersion
	for ids := range slices.Chunk(spanIDs, purgeChunk) {
		var rows []InstructionFileVersion
		if err := db.Where("last_app_id = ? AND last_span_id IN ?", appID, ids).Find(&rows).Error; err != nil {
			return err
		}
		files = append(files, rows...)
	}
	return forgetVersionSpans(db, files)
}

// forgetVersionSpans is forgetPinSpans for the instruction files.
func forgetVersionSpans(db *gorm.DB, files []InstructionFileVersion) error {
	slices.SortFunc(files, func(a, b InstructionFileVersion) int { return compareFiles(&a, &b) })
	for _, f := range files {
		if err := db.Model(&InstructionFileVersion{}).Where("id = ? AND last_app_id = ? AND last_span_id = ?", f.ID, f.LastAppID, f.LastSpanID).
			Updates(map[string]any{"last_app_id": 0, "last_span_id": nil}).Error; err != nil {
			return err
		}
	}
	return nil
}
