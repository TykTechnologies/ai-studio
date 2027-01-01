package models

import (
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

// FlagMaybePasted is the hub's flag of a file that changed in a session, if the
// new text may be one that the user pasted: the edge's FlagChanged of a sighting
// that is not sure. An alert has FlagChanged too once the change is sure.
const FlagMaybePasted = "changed_maybe_pasted"

var fileVersions = versionTable{
	kind: IntegrityInstructionFile, name: "instruction_file_versions", model: &InstructionFileVersion{},
	key:     fileKeyColumns,
	text:    2,
	spans:   fileSpans,
	seen:    fileSeen,
	reopens: func(flags []string) bool { return slices.Contains(flags, contextledger.FlagPath) },
	opens:   opensFileAlert,
	session: betterFileSession,
}

// fileKeyColumns are the columns of idx_instruction_file_versions_version, and
// fileKey their values of a version.
var fileKeyColumns = []string{"namespace", "name", "hash_version", "key_id", "content_hash"}

func fileKey(f *InstructionFileVersion) versionKey {
	return versionKey{f.Namespace, f.Name, int64(f.HashVersion), int64(f.KeyID), f.ContentHash}
}

// fileName is a file name whose versions can be compared, as toolKey is for tools.
type fileName struct {
	namespace, name string
	hashVersion     int16
	keyID           int32
}

// fileSeen updates a version seen later, and one that may have been pasted until
// now and turns out to be a file.
func fileSeen() clause.OnConflict {
	c := seenLater("instruction_file_versions", nil, fileKeyColumns...)
	for _, column := range []string{"last_app_id", "last_span_id", "last_seen_at"} {
		c.DoUpdates = append(c.DoUpdates, clause.Assignment{Column: clause.Column{Name: column}, Value: gorm.Expr(
			"CASE WHEN instruction_file_versions.last_seen_at < excluded.last_seen_at THEN excluded." + column + " ELSE instruction_file_versions." + column + " END")})
	}
	const sure = string(contextledger.ConfidenceHigh)
	c.DoUpdates = append(c.DoUpdates, clause.Assignment{Column: clause.Column{Name: "confidence"},
		Value: gorm.Expr("CASE WHEN instruction_file_versions.confidence = ? THEN instruction_file_versions.confidence ELSE excluded.confidence END", sure)})
	c.Where = clause.Where{Exprs: []clause.Expression{gorm.Expr("instruction_file_versions.last_seen_at < excluded.last_seen_at OR "+
		"(instruction_file_versions.confidence <> ? AND excluded.confidence = ?)", sure, sure)}}
	return c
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

func opensFileAlert(flags []string) bool {
	return contextledger.Alarming(flags) || slices.Contains(flags, FlagNotApproved) || slices.Contains(flags, FlagMaybePasted)
}

// seenFile is a version of an instruction file that a batch had.
type seenFile struct {
	InstructionFileVersion
	seenVersion
	key           versionKey
	sightingFlags []string // of all its sightings
	surer         bool     // its row must be written: it was not known to be a file
}

func (f *seenFile) sure() bool { return sureness(f.Confidence) > 0 }

// alarming are the flags its alert has. A text that may be pasted needs no
// approval.
func (f *seenFile) alarming(approvalRequired bool) []string {
	flags := mergeFlags(f.Flags, f.sightingFlags)
	if approvalRequired && f.sure() {
		flags = mergeFlags(flags, []string{FlagNotApproved})
	}
	return flags
}

// sightingFlags are the flags of a sighting. That a change is sure depends on the
// sighting, not on the version: a pasted text can be a file elsewhere.
func sightingFlags(s FileSighting) []string {
	if sureness(s.Confidence) > 0 || !slices.Contains(s.Flags, contextledger.FlagChanged) {
		return s.Flags
	}
	out := slices.DeleteFunc(slices.Clone(s.Flags), func(f string) bool { return f == contextledger.FlagChanged })
	return append(out, FlagMaybePasted)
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

// seenFiles are the versions the calls had, in the order of their keys. A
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
			f := &seenFile{
				InstructionFileVersion: InstructionFileVersion{Namespace: *c.Call.EdgeNamespace, Name: s.Name, HashVersion: s.HashVersion,
					KeyID: c.Call.KeyID, ContentHash: s.Hash, Confidence: s.Confidence, IntegrityVersion: versionOf(c, own, at)},
				seenVersion:   seenVersion{sessions: []IntegrityAlertSession{session}},
				sightingFlags: sightingFlags(s),
			}
			f.key = fileKey(&f.InstructionFileVersion)
			all = append(all, f)
		}
	}
	slices.SortStableFunc(all, func(a, b *seenFile) int {
		return cmp.Or(a.key.compare(b.key), a.FirstSeenAt.Compare(b.FirstSeenAt))
	})
	var out []*seenFile
	for _, f := range all {
		if n := len(out); n > 0 && out[n-1].key.compare(f.key) == 0 {
			first := out[n-1]
			first.seenAgain(&f.IntegrityVersion)
			if f.sure() {
				first.Confidence = f.Confidence
			}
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
// version nobody approved, unless the text may be pasted. A change to such a text
// has a flag of its own (FlagMaybePasted). A session with a version that has an alert already is
// added to it, whatever that session's own call says. An approved version has an
// alert only for the sessions that had it under a path that hides something. It
// is as StoreToolDefinitions in all else.
func StoreInstructionFiles(tx *gorm.DB, calls []*LedgerCallRows, now time.Time) (opened IntegrityOpened, err error) {
	seen := seenFiles(calls, now.UTC())
	if len(seen) == 0 {
		return opened, nil
	}
	if err := loadFiles(tx, seen); err != nil {
		return opened, err
	}
	var write []*seenFile // new, or LastSeenAt is out of date
	for _, f := range seen {
		// One the retention may delete is written in any case, for the lock.
		if f.ID == 0 || f.surer || f.outdated(f.storedAt) || mayExpire(f.storedAt, now) {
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
			return opened, err
		}
		// Another replica may have stored some of them, or approved one.
		if err := loadFiles(tx, write); err != nil {
			return opened, err
		}
	}
	return alertFiles(tx, slices.DeleteFunc(seen, func(f *seenFile) bool { return f.ID == 0 }), now)
}

// alertFiles raises the alerts of versions.
func alertFiles(tx *gorm.DB, seen []*seenFile, now time.Time) (opened IntegrityOpened, err error) {
	var pending, approved []*seenFile
	for _, f := range seen {
		if f.Status == IntegrityPending {
			pending = append(pending, f)
		} else {
			approved = append(approved, f)
		}
	}
	var alerts []*IntegrityAlert
	had := map[uint]versionSeen{}
	add := func(f *seenFile, flags []string, of []IntegrityAlertSession) {
		alerts = append(alerts, &IntegrityAlert{Kind: IntegrityInstructionFile, VersionID: f.ID, Status: IntegrityAlertOpen, Flags: flags,
			OpenedAt: f.LastSeenAt, LastSeenAt: f.LastSeenAt})
		had[f.ID] = versionSeen{f.Namespace, fileName{f.Namespace, f.Name, f.HashVersion, f.KeyID}, of}
	}
	if len(pending) > 0 {
		var required []bool // no row: off
		if err := tx.Model(&LedgerSettings{}).Where("id = ?", 1).Pluck("require_approved_files", &required).Error; err != nil {
			return opened, err
		}
		alerted, err := alertedFiles(tx, pending)
		if err != nil {
			return opened, err
		}
		for _, f := range pending {
			f.sightingFlags = f.alarming(slices.Contains(required, true))
		}
		pending = slices.DeleteFunc(pending, func(f *seenFile) bool {
			return !opensFileAlert(f.sightingFlags) && !alerted[f.ID]
		})
		versions := make([]uint, len(pending))
		for i, f := range pending {
			versions[i] = f.ID
		}
		by, err := fileVersions.approvedNow(tx, versions)
		if err != nil {
			return opened, err
		}
		for _, f := range pending {
			if by[f.ID] {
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
	return storeIntegrityAlerts(tx, fileVersions, alerts, had, now)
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
		keys := make([]versionKey, len(batch))
		for i, f := range batch {
			keys[i] = f.key
		}
		var rows []InstructionFileVersion
		if err := fileVersions.among(tx, keys).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			at, ok := slices.BinarySearchFunc(batch, fileKey(&r), func(f *seenFile, key versionKey) int { return f.key.compare(key) })
			if ok {
				f := batch[at]
				f.ID, f.Status, f.Flags, f.storedAt = r.ID, r.Status, r.Flags, r.LastSeenAt
				if f.surer = f.sure() && sureness(r.Confidence) == 0; !f.surer {
					f.Confidence = r.Confidence
				}
			}
		}
	}
	return nil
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
	keys := make(map[uint]versionKey, len(files))
	for i := range files {
		keys[files[i].ID] = fileKey(&files[i])
	}
	slices.SortFunc(files, func(a, b InstructionFileVersion) int { return keys[a.ID].compare(keys[b.ID]) })
	spans := make([]versionSpan, len(files))
	for i, f := range files {
		spans[i] = versionSpan{f.ID, f.LastAppID, f.LastSpanID}
	}
	return spans, nil
}
