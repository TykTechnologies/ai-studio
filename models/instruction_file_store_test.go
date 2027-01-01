package models_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func migrateFiles(t *testing.T, db *gorm.DB) {
	t.Helper()
	migrateIntegrity(t, db)
	require.NoError(t, db.AutoMigrate(&models.InstructionFileVersion{}, &models.LedgerSettings{}))
}

// fileCall is a call of a session that had version v of CLAUDE.md.
func fileCall(session string, v byte, at time.Time, flags ...string) *models.LedgerCallRows {
	c := toolCall(session, 0, at)
	c.Tools = nil
	c.Files = []models.FileSighting{{Name: "CLAUDE.md", HashVersion: 1, Hash: hash(v), PathHash: hash(200), Flags: flags, Confidence: "high"}}
	return c
}

func (i integrity) files(now time.Time, calls ...*models.LedgerCallRows) (opened int64) {
	i.t.Helper()
	var all models.IntegrityOpened
	require.NoError(i.t, i.db.Transaction(func(tx *gorm.DB) (err error) {
		all, err = models.StoreInstructionFiles(tx, calls, now)
		return err
	}))
	return int64(len(all.Alerts))
}

func (i integrity) file(v byte) (f models.InstructionFileVersion) {
	i.t.Helper()
	require.NoError(i.t, i.db.Where("content_hash = ?", hash(v)).Order("id").First(&f).Error)
	return f
}

func (i integrity) approveFile(v byte) {
	i.t.Helper()
	require.NoError(i.t, i.db.Model(&models.InstructionFileVersion{}).Where("id = ?", i.file(v).ID).Update("status", models.IntegrityApproved).Error)
}

func TestStoreInstructionFiles_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)

		// Nothing is wrong with a new file, or with what Codex combines.
		assert.Zero(t, i.files(now, fileCall("a", 1, now.Add(-time.Minute)), fileCall("b", 1, now.Add(time.Hour)),
			fileCall("b", 2, now, contextledger.FlagCombined, contextledger.FlagCut)))
		first := i.file(1)
		assert.Equal(t, []any{"CLAUDE.md", int16(1), int32(1), models.IntegrityPending, uint(1), []byte("b-------")},
			[]any{first.Name, first.HashVersion, first.KeyID, first.Status, first.LastAppID, first.LastSpanID})
		assert.True(t, first.FirstSeenAt.Equal(now.Add(-time.Minute)))
		assert.True(t, first.LastSeenAt.Equal(now))
		assert.Equal(t, []string{contextledger.FlagCombined, contextledger.FlagCut}, i.file(2).Flags)
		assert.Empty(t, i.alerts())

		// A change in a session is the session's: the version has no flag. A
		// session has one row, the surest.
		unsure := fileCall("c", 3, now.Add(-time.Second), contextledger.FlagChanged)
		unsure.Files[0].Confidence = "low"
		assert.EqualValues(t, 1, i.files(now, unsure, fileCall("c", 3, now, contextledger.FlagChanged)))
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, []any{models.IntegrityInstructionFile, i.file(3).ID, models.IntegrityAlertOpen, []string{contextledger.FlagChanged, models.FlagMaybePasted}},
			[]any{alerts[0].Kind, alerts[0].VersionID, alerts[0].Status, alerts[0].Flags})
		assert.Nil(t, alerts[0].PreviousVersionID)
		assert.Empty(t, i.file(3).Flags)
		var s models.IntegrityAlertSession
		require.NoError(t, db.First(&s).Error)
		assert.Equal(t, []any{"c", "claude_code", []byte("c-------"), hash(200), "high"}, []any{s.SessionID, s.AgentType, s.SpanID, s.PathHash, s.Confidence})
		confidence := func(session string) (out string) {
			require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Where("session_id = ?", session).Pluck("confidence", &out).Error)
			return out
		}
		for _, step := range [][2]string{{"low", "low"}, {"high", "high"}, {"low", "high"}} { // also when it comes later
			c := fileCall("later", 3, now)
			c.Files[0].Confidence = step[0]
			c.SpanID = []byte("later" + step[0] + "---")[:8]
			c.Files[0].Flags = []string{contextledger.FlagChanged}
			i.files(now, c)
			assert.Equal(t, step[1], confidence("later"))
			var row models.IntegrityAlertSession
			require.NoError(t, db.Where("session_id = ?", "later").First(&row).Error)
			assert.Equal(t, []byte("later" + step[1] + "---")[:8], row.SpanID, "the call that had it for sure")
		}

		// Hidden text, also in a version that is known.
		assert.EqualValues(t, 1, i.files(now, fileCall("d", 4, now, contextledger.FlagTags)))
		assert.Zero(t, i.files(now, fileCall("e", 4, now, contextledger.FlagTags)))
		alerts = i.alerts()
		require.Len(t, alerts, 2)
		assert.Equal(t, []string{"d", "e"}, i.sessions(alerts[1].ID))

		// An approval makes no other version an alert.
		i.approveFile(1)
		assert.Zero(t, i.files(now, fileCall("f", 1, now, contextledger.FlagChanged), fileCall("f", 2, now), fileCall("f", 5, now)))

		// Only the setting does, from the next sighting on. What an alert says
		// grows; an approved version has none.
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RetentionDays: 7}).Error)
		assert.Zero(t, i.files(now, fileCall("f", 5, now)))
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("require_approved_files", true).Error)
		require.Len(t, i.alerts(), 2)
		assert.EqualValues(t, 1, i.files(now, fileCall("g", 1, now), fileCall("g", 4, now, contextledger.FlagTags), fileCall("g", 5, now)))
		alerts = i.alerts()
		require.Len(t, alerts, 3)
		assert.Equal(t, []string{models.FlagNotApproved, contextledger.FlagTags}, alerts[1].Flags)
		assert.Equal(t, []string{models.FlagNotApproved}, alerts[2].Flags)
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("require_approved_files", false).Error)
		assert.Zero(t, i.files(now, fileCall("h", 6, now)))

		// The same content under another name, key or rules, or in another
		// namespace, is another version.
		other := "team-a"
		for n, change := range []func(*models.LedgerCallRows){
			func(c *models.LedgerCallRows) { c.Files[0].Name = "AGENTS.md" },
			func(c *models.LedgerCallRows) { c.Call.KeyID = 2 },
			func(c *models.LedgerCallRows) { c.Files[0].HashVersion = 2 },
			func(c *models.LedgerCallRows) { c.Call.EdgeNamespace = &other },
		} {
			c := fileCall("i", 1, now)
			change(c)
			i.files(now, c)
			var count int64
			require.NoError(t, db.Model(&models.InstructionFileVersion{}).Where("content_hash = ?", hash(1)).Count(&count).Error)
			assert.EqualValues(t, n+2, count)
		}
	})
}

// A version that changed in one session has an alert. Every later session with
// the version is added to it, though nothing changed in that one; a version
// without an alert gets none.
func TestStoreInstructionFiles_LaterSessionsJoinTheAlert_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		later := now.Add(24 * time.Hour)

		assert.EqualValues(t, 1, i.files(now, fileCall("a", 1, now, contextledger.FlagChanged), fileCall("a", 2, now)))
		assert.Zero(t, i.files(later, fileCall("b", 1, later), fileCall("b", 2, later)))
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, []string{"a", "b"}, i.sessions(alerts[0].ID))
		assert.Equal(t, []string{contextledger.FlagChanged}, alerts[0].Flags)
		assert.True(t, alerts[0].LastSeenAt.Equal(later), "%s", alerts[0].LastSeenAt)

		// Not once it is approved.
		i.approveFile(1)
		assert.Zero(t, i.files(later, fileCall("c", 1, later)))
		assert.Equal(t, []string{"a", "b"}, i.sessions(alerts[0].ID))
	})
}

// An approval is of the content. A path that hides something raises an alert
// for an approved file too, and again after the alert was closed.
func TestStoreInstructionFiles_HidingPath_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		in := func(session string, path byte, flags ...string) *models.LedgerCallRows {
			c := fileCall(session, 1, now, flags...)
			c.Files[0].PathHash = hash(path)
			return c
		}
		assert.Zero(t, i.files(now, in("clean", 1)))
		i.approveFile(1)

		assert.EqualValues(t, 1, i.files(now, in("clean", 1), in("a", 2, contextledger.FlagPath, contextledger.FlagTags)))
		alerts := i.alerts()
		require.Len(t, alerts, 1)
		assert.Equal(t, []any{i.file(1).ID, models.IntegrityAlertOpen, []string{contextledger.FlagPath}},
			[]any{alerts[0].VersionID, alerts[0].Status, alerts[0].Flags}, "the content is approved")
		assert.Equal(t, models.IntegrityApproved, i.file(1).Status)
		assert.Empty(t, i.file(1).Flags, "it says nothing of the content")
		assert.Zero(t, i.files(now, in("b", 2, contextledger.FlagPath), in("clean", 1)))
		assert.Zero(t, i.files(now, in("a", 2, contextledger.FlagPath)))
		require.Len(t, i.alerts(), 1)
		assert.Equal(t, []string{"a", "b"}, i.sessions(alerts[0].ID), "not those with a clean path")

		// Whoever closes the alert has not approved the path.
		closed := now.Add(time.Minute)
		require.NoError(t, db.Model(&alerts[0]).Updates(map[string]any{"status": models.IntegrityAlertApproved, "closed_by": 7, "closed_at": closed}).Error)
		now = now.Add(2 * time.Minute)
		assert.Zero(t, i.files(now, in("c", 1)))
		assert.Equal(t, models.IntegrityAlertApproved, i.alerts()[0].Status)
		assert.EqualValues(t, 1, i.files(now, in("c", 2, contextledger.FlagPath), in("d", 3, contextledger.FlagPath)))
		assert.Zero(t, i.files(now, in("e", 2, contextledger.FlagPath)))
		again := i.alerts()
		require.Len(t, again, 1)
		assert.Equal(t, []any{alerts[0].ID, models.IntegrityAlertOpen, uint(0), (*time.Time)(nil)},
			[]any{again[0].ID, again[0].Status, again[0].ClosedBy, again[0].ClosedAt})
		assert.True(t, again[0].OpenedAt.Equal(now), "%s", again[0].OpenedAt)
		assert.Equal(t, []string{"a", "b", "c", "d", "e"}, i.sessions(alerts[0].ID))
	})
}

// A session's row keeps the path that hides something and the best confidence,
// in whichever order they come, in one batch or several.
func TestStoreInstructionFiles_SessionKeepsHidingPath_Postgres(t *testing.T) {
	type sighting struct {
		path       byte
		confidence string
		hiding     bool
	}
	hiding, hidingSure := sighting{5, "low", true}, sighting{6, "high", true}
	clean, pasted := sighting{4, "high", false}, sighting{3, "low", false}
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		for n, c := range []struct {
			seen  []sighting
			paths []byte // any of them
		}{
			{[]sighting{hiding, clean}, []byte{5}}, {[]sighting{clean, hiding}, []byte{5}},
			{[]sighting{pasted, hiding, clean, pasted}, []byte{5}}, {[]sighting{clean, pasted, hiding}, []byte{5}},
			{[]sighting{hiding, hidingSure, clean}, []byte{5, 6}}, {[]sighting{hidingSure, clean, hiding}, []byte{5, 6}},
			{[]sighting{pasted, clean}, []byte{4}}, {[]sighting{clean, pasted}, []byte{4}},
		} {
			for _, together := range []bool{true, false} {
				session := fmt.Sprint(n, "-", together)
				var calls []*models.LedgerCallRows
				hides := false
				for k, s := range c.seen {
					flags := []string{contextledger.FlagTags}
					if s.hiding {
						flags, hides = append(flags, contextledger.FlagPath), true
					}
					call := fileCall(session, 1, now.Add(time.Duration(k-10)*time.Second), flags...)
					call.SpanID = []byte{s.path, 0, 0, 0, 0, 0, 0, 1}
					call.Files[0].PathHash, call.Files[0].Confidence = hash(s.path), s.confidence
					calls = append(calls, call)
				}
				if together {
					i.files(now, calls...)
				} else {
					for _, call := range calls {
						i.files(now, call)
					}
				}
				var row models.IntegrityAlertSession
				require.NoError(t, db.Where("session_id = ?", session).Take(&row).Error)
				assert.Equal(t, []any{"high", hides}, []any{row.Confidence, row.HidingPath}, session)
				assert.Contains(t, c.paths, row.PathHash[0], session)
				assert.Equal(t, row.PathHash[0], row.SpanID[0], "%s: the call of that path", session)
			}
		}
		assert.Len(t, i.alerts(), 1)
	})
}

// Also when two replicas store them at once.
func TestStoreInstructionFiles_HidingPathReplicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	i.files(now, fileCall("first", 1, now, contextledger.FlagTags))
	for n := range 30 {
		session := fmt.Sprint("s", n)
		hiding, clean := fileCall(session, 1, now, contextledger.FlagPath), fileCall(session, 1, now)
		hiding.Files[0].PathHash, hiding.Files[0].Confidence = hash(5), "low"
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for k, call := range []*models.LedgerCallRows{hiding, clean} {
			wg.Go(func() {
				errs[k] = db.Transaction(func(tx *gorm.DB) error {
					_, err := models.StoreInstructionFiles(tx, []*models.LedgerCallRows{call}, now)
					return err
				})
			})
		}
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		var row models.IntegrityAlertSession
		require.NoError(t, db.Where("session_id = ?", session).Take(&row).Error)
		require.Equal(t, []any{hash(5), true, "high"}, []any{row.PathHash, row.HidingPath, row.Confidence}, session)
	}
}

// An approval in one namespace leaves the file waiting in another, and what one
// sees raises nothing in another.
func TestStoreInstructionFiles_Namespaces_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RetentionDays: 7, RequireApprovedFiles: true}).Error)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		in := func(namespace, session string, flags ...string) *models.LedgerCallRows {
			c := fileCall(session, 1, now, flags...)
			c.Call.EdgeNamespace = &namespace
			return c
		}
		assert.EqualValues(t, 2, i.files(now, in("a", "a1"), in("b", "b1")))
		var a, b models.InstructionFileVersion
		require.NoError(t, db.Where("namespace = ?", "a").Take(&a).Error)
		require.NoError(t, db.Where("namespace = ?", "b").Take(&b).Error)
		require.NoError(t, db.Model(&a).Update("status", models.IntegrityApproved).Error)
		assert.Zero(t, i.files(now, in("a", "a2", contextledger.FlagTags), in("b", "b2")))
		alerts := i.alerts()
		require.Len(t, alerts, 2)
		sessions := map[uint][]string{}
		for _, alert := range alerts {
			sessions[alert.VersionID] = i.sessions(alert.ID)
			assert.Equal(t, []string{models.FlagNotApproved}, alert.Flags)
		}
		assert.Equal(t, map[uint][]string{a.ID: {"a1"}, b.ID: {"b1", "b2"}}, sessions)

		unknown := in("", "c", contextledger.FlagTags)
		unknown.Call.EdgeNamespace = nil
		assert.Zero(t, i.files(now, unknown), "no namespace is known")
		assert.Len(t, i.alerts(), 2)
	})
}

// A file that is approved while a batch with it is stored has no alert.
func TestStoreInstructionFiles_ApprovedMeanwhile(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	i.files(now, fileCall("a", 1, now))
	id, approved := i.file(1).ID, false
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("approve", func(tx *gorm.DB) {
		if tx.Statement.Table == "ledger_settings" && !approved { // the versions are loaded
			approved = true
			assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE instruction_file_versions SET status = 'approved' WHERE id = ?", id).Error)
		}
	}))
	assert.Zero(t, i.files(now, fileCall("b", 1, now, contextledger.FlagTags)))
	require.NoError(t, db.Callback().Query().Remove("approve"))
	assert.True(t, approved)
	assert.Empty(t, i.alerts())
}

// Replicas that store the same files at once, in batches of another order, each
// with something else to say of them, neither fail nor lose a flag.
func TestStoreInstructionFiles_Replicas_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	migrateFiles(t, db)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const files = 200
	flags := []string{contextledger.FlagBidi, contextledger.FlagTags, contextledger.FlagHidden, contextledger.FlagChanged}
	batch := func(session, flag string, reverse bool) *models.LedgerCallRows {
		c := fileCall(session, 1, now)
		c.Files = nil
		for n := range files {
			if reverse {
				n = files - 1 - n
			}
			c.Files = append(c.Files, models.FileSighting{Name: fmt.Sprint(n, ".md"), HashVersion: 1, Hash: hash(1), PathHash: hash(2), Flags: []string{flag}, Confidence: "high"})
		}
		return c
	}
	i.files(now, batch("first", contextledger.FlagBidi, false))
	var wg sync.WaitGroup
	errs := make([]error, len(flags))
	for r, flag := range flags {
		wg.Go(func() {
			errs[r] = db.Transaction(func(tx *gorm.DB) error {
				_, err := models.StoreInstructionFiles(tx, []*models.LedgerCallRows{batch(fmt.Sprint("s", r), flag, r%2 == 0)}, now)
				return err
			})
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	alerts := i.alerts()
	require.Len(t, alerts, files)
	for _, a := range alerts {
		// The version keeps the first flags; changed is known only from its session.
		assert.ElementsMatch(t, flags, a.Flags)
	}
	var sessions int64
	require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Count(&sessions).Error)
	assert.EqualValues(t, files*(len(flags)+1), sessions)

	// Closed alerts open again once, whichever replica sees the hiding path first.
	require.NoError(t, db.Model(&models.IntegrityAlert{}).Where("1 = 1").Update("status", models.IntegrityAlertApproved).Error)
	opened := make([]models.IntegrityOpened, len(flags))
	for r := range flags {
		wg.Go(func() {
			errs[r] = db.Transaction(func(tx *gorm.DB) (err error) {
				opened[r], err = models.StoreInstructionFiles(tx, []*models.LedgerCallRows{batch(fmt.Sprint("p", r), contextledger.FlagPath, r%2 == 0)}, now)
				return err
			})
		})
	}
	wg.Wait()
	var total int64
	for r, err := range errs {
		require.NoError(t, err)
		total += int64(len(opened[r].Alerts))
	}
	assert.EqualValues(t, files, total)
}

func TestInstructionFiles_PruneAndErase_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...)) // where the traces are
		require.NoError(t, db.AutoMigrate(&models.LedgerSettings{}))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		old := now.AddDate(0, 0, -100)
		i.files(now, fileCall("a", 1, old), fileCall("b", 2, old), fileCall("c", 3, old, contextledger.FlagTags), fileCall("d", 4, now))
		i.approveFile(1)
		n, err := models.PruneInstructionFiles(db, now)
		require.NoError(t, err)
		assert.EqualValues(t, 1, n)
		var left int64
		require.NoError(t, db.Model(&models.InstructionFileVersion{}).Where("content_hash <> ?", hash(2)).Count(&left).Error)
		assert.EqualValues(t, 3, left)

		_, err = models.PurgeAgentTraceContent(db, 1, [][]byte{[]byte("c-------")})
		require.NoError(t, err)
		assert.Empty(t, i.file(3).LastSpanID)
		assert.Zero(t, i.file(3).LastAppID)
		assert.Equal(t, []byte("d-------"), i.file(4).LastSpanID)
	})
}

// A session in a file's alert is erased and expires as one in a tool's.
func TestInstructionFiles_EraseSessions_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, db.AutoMigrate(&models.LedgerSettings{}))
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		call := func(session string, at time.Time, caller models.IntegrityCaller) *models.LedgerCallRows {
			c := fileCall(session, 1, at, contextledger.FlagTags)
			c.IntegrityCaller = caller
			return c
		}
		i.files(now, call("child", now, models.IntegrityCaller{TraceSession: "root"}), call("jane", now, models.IntegrityCaller{EndUser: "jane"}),
			call("old", now.Add(-time.Hour), models.IntegrityCaller{}), call("stays", now, models.IntegrityCaller{}))
		alert := i.alerts()[0].ID
		require.Equal(t, []string{"child", "jane", "old", "stays"}, i.sessions(alert))

		require.NoError(t, db.Create(&models.AgentTraceSession{ID: "s-root", AppID: 1, ExternalID: "root", Source: "declared", Status: "closed",
			StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now}).Error)
		_, err := models.PurgeAgentTraceSession(db, 1, "s-root")
		require.NoError(t, err)
		_, err = models.PurgeIntegritySessionsOfEndUser(db, models.AgentTraceAppScope{AllApps: true}, "jane")
		require.NoError(t, err)
		_, err = models.PruneIntegritySessions(db, now.Add(-time.Minute))
		require.NoError(t, err)
		assert.Equal(t, []string{"stays"}, i.sessions(alert))
		assert.NotEmpty(t, i.file(1).LastSpanID)

		_, err = models.PruneIntegritySessions(db, now.Add(time.Minute))
		require.NoError(t, err)
		assert.Empty(t, i.sessions(alert))
		assert.Empty(t, i.file(1).LastSpanID)
		assert.Len(t, i.alerts(), 1)
	})
}

// Texts that may be pasted, in any number, leave nothing behind after the
// retention: only what hides something or is a change has an alert, and that goes too.
func TestInstructionFiles_PastedTextsGo_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		old := now.AddDate(0, 0, -100)
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RequireApprovedFiles: true}).Error)
		tables := func() (out [3]int64) {
			for n, table := range []string{"instruction_file_versions", "integrity_alerts", "integrity_alert_sessions"} {
				require.NoError(t, db.Table(table).Count(&out[n]).Error)
			}
			return out
		}
		assert.EqualValues(t, 2, i.files(now, fileCall("a", 1, old), fileCall("a", 2, old, contextledger.FlagTags)))
		i.files(now, fileCall("a", 3, now))
		i.approveFile(3) // the others are changes to it
		before := tables()
		assert.Equal(t, [3]int64{3, 3, 3}, before)

		const pastes, changes = 1100, 50 // more than two batches
		c := fileCall("b", 0, old)
		c.Files = nil
		for n := range pastes {
			f := models.FileSighting{Name: "CLAUDE.md", HashVersion: 1, Hash: slices.Concat([]byte{byte(n >> 8), byte(n)}, hash(9)[2:]), PathHash: hash(200),
				Flags: []string{contextledger.FlagChanged}, Confidence: "low"}
			if n%2 == 0 {
				f.Flags = []string{contextledger.FlagHidden}
			} else if n > changes*2 {
				f.Flags = nil
			}
			c.Files = append(c.Files, f)
		}
		const alerts = pastes/2 + changes
		assert.EqualValues(t, alerts, i.files(now, c), "those that hide text or are a change")
		assert.Equal(t, [3]int64{3 + pastes, 3 + alerts, 3 + alerts}, tables())
		count := map[string]int{}
		for _, a := range i.alerts()[3:] {
			count[fmt.Sprint(a.Flags)]++
		}
		assert.Equal(t, map[string]int{"[hidden_characters]": pastes / 2, "[changed_maybe_pasted]": changes}, count)
		n, err := models.PruneInstructionFiles(db, now)
		require.NoError(t, err)
		assert.EqualValues(t, pastes, n)
		assert.Equal(t, before, tables())
		assert.EqualValues(t, 1, i.file(1).ID, "a file, with an open alert")
	})
}

// A text that may be pasted and turns out to be a file is one from then on,
// in whatever order that is stored.
func TestInstructionFiles_SeenSurely_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		old := now.AddDate(0, 0, -100)
		low := func(session string, at time.Time, flags ...string) *models.LedgerCallRows {
			c := fileCall(session, 1, at, flags...)
			c.Files[0].Confidence = "low"
			return c
		}
		assert.Zero(t, i.files(now, low("a", old)))
		assert.Equal(t, "low", i.file(1).Confidence)
		assert.Zero(t, i.files(now, fileCall("b", 1, old.Add(-time.Minute)))) // earlier, and within the hour
		f := i.file(1)
		assert.Equal(t, "high", f.Confidence)
		assert.Equal(t, old, f.LastSeenAt.UTC())
		assert.Equal(t, []byte("a-------"), f.LastSpanID)
		assert.Zero(t, i.files(now, low("c", old.Add(2*time.Hour))))
		assert.Equal(t, "high", i.file(1).Confidence)
		assert.Equal(t, old.Add(2*time.Hour), i.file(1).LastSeenAt.UTC())
		assert.EqualValues(t, 1, i.files(now, fileCall("d", 1, old.Add(3*time.Hour), contextledger.FlagChanged)))
		i.files(now, fileCall("e", 2, now))
		i.approveFile(2) // the other is a change to it
		n, err := models.PruneInstructionFiles(db, now)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Len(t, i.alerts(), 1)
	})
}

// A change to a text that may be pasted has an alert that says so. Another one
// is not opened when the change turns out to be sure, or in another session.
func TestStoreInstructionFiles_MaybePasted_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, RequireApprovedFiles: true}).Error)
		low := func(session string, v byte, flags ...string) *models.LedgerCallRows {
			c := fileCall(session, v, now, flags...)
			c.Files[0].Confidence = "low"
			return c
		}
		flags := func(n int) [][]string {
			var out [][]string
			for _, a := range i.alerts() {
				out = append(out, a.Flags)
			}
			require.Len(t, out, n)
			return out
		}

		assert.Empty(t, contextledger.KnownFlags([]string{models.FlagMaybePasted}), "no edge can send it")
		assert.Zero(t, i.files(now, low("a", 1)), "no change, and it needs no approval")
		assert.EqualValues(t, 1, i.files(now, low("a", 2, contextledger.FlagChanged)))
		assert.Zero(t, i.files(now, low("b", 2, contextledger.FlagChanged)))
		assert.Equal(t, [][]string{{models.FlagMaybePasted}}, flags(1))
		assert.Equal(t, []string{"a", "b"}, i.sessions(i.alerts()[0].ID))
		assert.Empty(t, i.file(2).Flags, "the version has none")
		require.NoError(t, db.Model(&models.LedgerSettings{ID: 1}).Update("require_approved_files", false).Error)

		// That the version is a file elsewhere does not make this change sure.
		assert.Zero(t, i.files(now, fileCall("c", 2, now)))
		assert.Equal(t, "high", i.file(2).Confidence)
		assert.Zero(t, i.files(now, low("d", 2, contextledger.FlagChanged)))
		assert.Equal(t, []string{models.FlagMaybePasted}, flags(1)[0])
		assert.Zero(t, i.files(now, fileCall("a", 2, now, contextledger.FlagChanged)))
		assert.Equal(t, []string{contextledger.FlagChanged, models.FlagMaybePasted}, flags(1)[0])

		// In one batch, the sure sighting is another session's and no change.
		assert.EqualValues(t, 1, i.files(now, low("g", 5, contextledger.FlagChanged), fileCall("h", 5, now)))
		assert.Equal(t, []string{models.FlagMaybePasted}, flags(2)[1])

		// What it hides counts as before, and an approved version has no alert.
		assert.EqualValues(t, 1, i.files(now, low("a", 3, contextledger.FlagChanged, contextledger.FlagHidden)))
		assert.Equal(t, []string{models.FlagMaybePasted, contextledger.FlagHidden}, flags(3)[2])
		i.files(now, fileCall("e", 4, now))
		i.approveFile(4)
		assert.Zero(t, i.files(now, low("e", 4, contextledger.FlagChanged)))
		flags(3)
	})
}

// A closed alert goes with its last session. What was approved stays so.
func TestInstructionFiles_ClosedAlertsGo_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateFiles(t, db)
		i := integrity{t, db}
		now := time.Now().UTC().Truncate(time.Microsecond)
		i.files(now, fileCall("a", 1, now, contextledger.FlagTags), fileCall("a", 2, now, contextledger.FlagTags))
		i.see(now, toolCall("a", 1, now, contextledger.FlagTags))
		closed := i.file(1).ID
		i.approveFile(1)
		require.NoError(t, db.Model(&models.IntegrityAlert{}).Where("kind = ? AND version_id = ? OR kind = ?", models.IntegrityInstructionFile, closed, models.IntegrityToolDefinition).
			Update("status", models.IntegrityAlertApproved).Error)
		prune := func() {
			_, err := models.PruneInstructionFiles(db, now)
			require.NoError(t, err)
		}
		prune()
		assert.Len(t, i.alerts(), 3, "it has a session")
		require.NoError(t, db.Where("1 = 1").Delete(&models.IntegrityAlertSession{}).Error)
		prune()
		left := i.alerts()
		require.Len(t, left, 2)
		for _, a := range left {
			assert.False(t, a.Kind == models.IntegrityInstructionFile && a.VersionID == closed)
		}
		assert.Equal(t, models.IntegrityApproved, i.file(1).Status)
		assert.Zero(t, i.files(now, fileCall("b", 1, now, contextledger.FlagChanged)), "still approved")
	})
}

// The retention and calls that store the same old texts at once get along: a
// text that is seen again keeps its alert and all of its sessions.
func TestInstructionFiles_PruneWhileStored_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	migrateFiles(t, db)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.AddDate(0, 0, -100)
	const texts = 30
	calls := func(session string, at time.Time) (out []*models.LedgerCallRows) {
		for v := range texts {
			c := fileCall(session, byte(v+1), at, contextledger.FlagTags)
			c.Files[0].Confidence = "low"
			out = append(out, c)
		}
		return out
	}
	for round := range 10 {
		i.files(now, calls("a", old)...)
		var g errgroup.Group
		for _, session := range []string{"b", "c"} {
			g.Go(func() error {
				return db.Transaction(func(tx *gorm.DB) error {
					_, err := models.StoreInstructionFiles(tx, calls(session, now), now)
					return err
				})
			})
		}
		g.Go(func() error { _, err := models.PruneInstructionFiles(db, now); return err })
		require.NoError(t, g.Wait())
		alerts := i.alerts()
		require.Len(t, alerts, texts, "%d", round)
		for _, a := range alerts {
			assert.Subset(t, i.sessions(a.ID), []string{"b", "c"})
		}
		for _, table := range []any{&models.IntegrityAlertSession{}, &models.IntegrityAlert{}, &models.InstructionFileVersion{}} {
			require.NoError(t, db.Where("1 = 1").Delete(table).Error)
		}
	}
}

// The retention can delete a closed alert while a call is stored that has its
// version. What the call has to say is not lost, and one with nothing to say
// opens no alert.
func TestInstructionFiles_AlertGoesWhileStored_Postgres(t *testing.T) {
	for name, tc := range map[string]struct {
		approved bool
		flag     string
		after    string // the first statement on integrity_alerts of this kind
		alerts   int
	}{
		"hides something":      {true, contextledger.FlagPath, "create", 1},
		"nothing worth a look": {false, contextledger.FlagCombined, "row", 0},
	} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.OpenPostgres(t, 2)
			migrateFiles(t, db)
			i := integrity{t, db}
			now := time.Now().UTC().Truncate(time.Microsecond)
			i.files(now, fileCall("a", 1, now, contextledger.FlagChanged))
			if tc.approved {
				i.approveFile(1)
			}
			require.NoError(t, db.Exec("DELETE FROM integrity_alert_sessions").Error)
			require.NoError(t, db.Exec("UPDATE integrity_alerts SET status = ?", models.IntegrityAlertApproved).Error)

			pruned := false
			prune := func(kind string) func(*gorm.DB) {
				return func(tx *gorm.DB) {
					if pruned || kind != tc.after || tx.Statement.Table != "integrity_alerts" {
						return
					}
					pruned = true
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					_, err := models.PruneInstructionFiles(db.WithContext(ctx), now) // on a connection of its own
					assert.NoError(t, err)
				}
			}
			require.NoError(t, db.Callback().Create().After("gorm:create").Register("prune", prune("create")))
			require.NoError(t, db.Callback().Row().After("gorm:row").Register("prune", prune("row")))
			assert.EqualValues(t, tc.alerts, i.files(now, fileCall("b", 1, now, tc.flag)))
			assert.True(t, pruned)
			alerts := i.alerts()
			require.Len(t, alerts, tc.alerts)
			for _, a := range alerts {
				assert.Equal(t, models.IntegrityAlertOpen, a.Status)
				assert.Equal(t, []string{"b"}, i.sessions(a.ID))
			}
		})
	}
}

// The retention can delete an old version while a call as old is stored that has
// it. The alert of that call is then of a version that is there.
func TestInstructionFiles_VersionGoesWhileStored_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 2)
	migrateFiles(t, db)
	i := integrity{t, db}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.AddDate(0, 0, -100)
	i.files(now, fileCall("a", 1, old))
	before, pruned := i.file(1).ID, false
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("prune", func(tx *gorm.DB) {
		if pruned || tx.Statement.Table != "instruction_file_versions" {
			return
		}
		pruned = true
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		n, err := models.PruneInstructionFiles(db.WithContext(ctx), now) // on a connection of its own
		assert.NoError(t, err)
		assert.EqualValues(t, 1, n)
	}))
	assert.EqualValues(t, 1, i.files(now, fileCall("b", 1, old.Add(time.Minute), contextledger.FlagChanged)))
	assert.True(t, pruned)
	f := i.file(1)
	assert.NotEqual(t, before, f.ID)
	alerts := i.alerts()
	require.Len(t, alerts, 1)
	assert.Equal(t, f.ID, alerts[0].VersionID)
}
