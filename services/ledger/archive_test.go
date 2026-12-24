package ledger

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// told keeps the notifications.
type told struct {
	mu   sync.Mutex
	ids  []string
	text []string
	fail error
}

func (n *told) NotifyDirect(id, _, _, content string, to uint) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if to != models.NotifyAdmins {
		return errors.New("not to the administrators")
	}
	n.ids, n.text = append(n.ids, id), append(n.text, content)
	return n.fail
}

func (n *told) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.ids)
}

// theSink sets the build's sink for a test.
func theSink(t *testing.T, s ArchiveSink) {
	before := archiveSink
	t.Cleanup(func() { archiveSink = before })
	archiveSink = s
}

func noSink(context.Context, ArchiveJob) (ArchivedDay, error) { return ArchivedDay{}, nil }

func testArchive() models.LedgerArchive {
	return models.LedgerArchive{Bucket: "ledger", Prefix: "/raw/", Region: "eu-west-1", Endpoint: "https://s3.example.com/", PathStyle: true,
		AccessKeyID: "$SECRET/ARCHIVE_ID", SecretAccessKey: "$SECRET/ARCHIVE_KEY"}
}

// withSecrets stores the secrets of testArchive.
func withSecrets(t *testing.T, db *gorm.DB) {
	t.Helper()
	secrets.SetEncryptionKey("a key for tests of this package!")
	secrets.SetDBRef(db)
	t.Cleanup(func() { secrets.SetDBRef(nil) })
	for name, value := range map[string]string{"ARCHIVE_ID": "the-id", "ARCHIVE_KEY": "the-key"} {
		require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: name, Value: value}))
	}
}

func setArchive(t *testing.T, db *gorm.DB, a models.LedgerArchive) models.LedgerArchive {
	t.Helper()
	_, after, err := Save(db, true, 1, Optional{Archive: &a})
	require.NoError(t, err)
	got, err := models.ParseLedgerArchive(after.Archive)
	require.NoError(t, err)
	if got == nil {
		return models.LedgerArchive{}
	}
	return *got
}

// The endpoint is under the same policy as an LLM's.
func TestCheckArchiveEndpoint(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	t.Setenv(netguard.EnvAllowedHosts, "")
	check := func(endpoint string) error {
		a := testArchive()
		a.Prefix, a.Endpoint = "raw", endpoint
		return checkArchive(a)
	}
	internal := []string{"http://169.254.169.254", "http://127.0.0.1:9000", "https://10.0.0.5", "http://192.168.1.2:9000", "http://[::1]:9000"}
	for _, e := range internal {
		assert.ErrorContains(t, check(e), "internal address", e)
	}
	require.NoError(t, check("https://s3.example.com"))

	t.Setenv(netguard.EnvAllowedInternalHosts, "10.0.0.5")
	require.NoError(t, check("https://10.0.0.5"))
	require.Error(t, check("http://127.0.0.1:9000"), "only the host that is named")

	t.Setenv(netguard.EnvAllowInternal, "true")
	for _, e := range internal {
		assert.NoError(t, check(e), e)
	}

	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	t.Setenv(netguard.EnvAllowedHosts, "s3.example.com")
	require.NoError(t, check("https://s3.example.com"))
	require.ErrorContains(t, check("https://s3.example.org"), netguard.EnvAllowedHosts)
}

func TestSettingsArchive_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		a := testArchive()
		theSink(t, nil)
		_, _, err := Save(db, true, 1, Optional{Archive: &a})
		require.ErrorIs(t, err, ErrInvalidSettings)
		require.ErrorContains(t, err, errNoSink.Error())

		archiveSink = noSink
		got := setArchive(t, db, a)
		assert.NotEmpty(t, got.ID)
		want := a
		want.ID, want.Prefix, want.Endpoint = got.ID, "raw", "https://s3.example.com"
		assert.Equal(t, want, got)

		used := func() (names []string) {
			require.NoError(t, db.Model(&models.SecretReference{}).Where("object_type = ?", models.SecretRefObjectLedgerArchive).
				Order("secret_name").Pluck("secret_name", &names).Error)
			return names
		}
		assert.Equal(t, []string{"ARCHIVE_ID", "ARCHIVE_KEY"}, used())
		require.NoError(t, models.BackfillSecretReferences(db))
		assert.Equal(t, []string{"ARCHIVE_ID", "ARCHIVE_KEY"}, used())

		// It keeps its id in another bucket, and stays when a save does not name it.
		a.Bucket, a.ID = "other", "chosen by the caller"
		assert.Equal(t, got.ID, setArchive(t, db, a).ID)
		_, after, err := Save(db, false, 1, Optional{})
		require.NoError(t, err)
		assert.Contains(t, after.Archive, `"other"`)

		for name, change := range map[string]func(*models.LedgerArchive){
			"no bucket":              func(a *models.LedgerArchive) { a.Bucket = "" },
			"a bucket with a path":   func(a *models.LedgerArchive) { a.Bucket = "a/b/c" },
			"no region":              func(a *models.LedgerArchive) { a.Region = "" },
			"a key as a value":       func(a *models.LedgerArchive) { a.SecretAccessKey = "the-key" },
			"an id as a value":       func(a *models.LedgerArchive) { a.AccessKeyID = "the-id" },
			"no key":                 func(a *models.LedgerArchive) { a.SecretAccessKey = "" },
			"an environment setting": func(a *models.LedgerArchive) { a.SecretAccessKey = "$ENV/KEY" },
			"a prefix that climbs":   func(a *models.LedgerArchive) { a.Prefix = "a/../b" },
			"an endpoint with a key": func(a *models.LedgerArchive) { a.Endpoint = "https://id:key@s3.example.com" },
			"an endpoint's path":     func(a *models.LedgerArchive) { a.Endpoint = "https://s3.example.com/x" },
			"another scheme":         func(a *models.LedgerArchive) { a.Endpoint = "file:///tmp" },
		} {
			bad := testArchive()
			change(&bad)
			_, _, err := Save(db, true, 1, Optional{Archive: &bad})
			require.ErrorIs(t, err, ErrInvalidSettings, name)
			assert.ErrorContains(t, err, "archive.", name)
			assert.NotContains(t, err.Error(), "the-", "%s: no value", name)
		}

		// One that cannot be read is switched off like any other, also without a
		// sink. Nothing else is saved before that.
		require.NoError(t, db.Exec("UPDATE ledger_settings SET archive = 'broken'").Error)
		theSink(t, nil)
		_, _, err = Save(db, true, 1, Optional{})
		require.ErrorIs(t, err, ErrInvalidSettings)
		_, after, err = Save(db, true, 1, Optional{Archive: &models.LedgerArchive{}})
		require.NoError(t, err)
		assert.Empty(t, after.Archive)
		assert.Empty(t, used())
	})
}

// expired is a database with an expired day of two calls, and the pass that
// removes it.
func expired(t *testing.T, e pgtest.Engine, db *gorm.DB, a *archiver) (day time.Time, pass func() error) {
	t.Helper()
	a.now = time.Now
	if a.then == nil {
		a.then = beforeDayGoes
	}
	day = today().AddDate(0, 0, -10)
	if e == pgtest.Postgres {
		oldPartitions(t, db, -10, -10) // with a call
		store(t, db, callAt(day.Add(2*time.Hour), 1))
		m, err := newMaintainer(db, leading(), a.beforeDay)
		require.NoError(t, err)
		return day, func() error { return m.Pass(t.Context()) }
	}
	store(t, db, callAt(day.Add(time.Hour), 2), callAt(day.Add(2*time.Hour), 1))
	s := &sweeper{db: db, leader: leading(), now: time.Now, beforeDay: a.beforeDay}
	return day, func() error { return s.sweep(t.Context()) }
}

func calls(t *testing.T, db *gorm.DB) (calls, blocks int64) {
	t.Helper()
	require.NoError(t, db.Table("ledger_calls").Count(&calls).Error)
	require.NoError(t, db.Table("ledger_blocks").Count(&blocks).Error)
	return calls, blocks
}

// A day goes only after its archive. While that fails its rows stay, its sessions
// stay open and the administrators are told once.
func TestArchiveBeforeDrop_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		withSecrets(t, db)
		fail := errors.New("AccessDenied")
		var jobs []ArchiveJob
		var steps []string
		sink := func(ctx context.Context, job ArchiveJob) (ArchivedDay, error) {
			jobs, steps = append(jobs, job), append(steps, "archive")
			require.NoError(t, job.StillWanted(ctx))
			var n int64
			require.NoError(t, job.DB.Table("ledger_calls").Count(&n).Error)
			assert.EqualValues(t, 2, n, "the calls are there")
			return ArchivedDay{Calls: 2}, fail
		}
		theSink(t, sink)
		stored := setArchive(t, db, testArchive())
		n := &told{}
		day, pass := expired(t, e, db, &archiver{sink: sink, notify: n, then: func(ctx context.Context, db *gorm.DB, day time.Time) error {
			steps = append(steps, "final")
			return beforeDayGoes(ctx, db, day)
		}})

		require.ErrorIs(t, pass(), fail)
		require.ErrorIs(t, pass(), fail)
		gotCalls, gotBlocks := calls(t, db)
		assert.Equal(t, []int64{2, 3}, []int64{gotCalls, gotBlocks}, "kept")
		assert.NotContains(t, steps, "final")
		require.Eventually(t, func() bool { return n.count() > 0 }, 5*time.Second, 10*time.Millisecond)
		time.Sleep(50 * time.Millisecond)
		require.Equal(t, 1, n.count(), "once a day")
		assert.Contains(t, n.text[0], day.Format(time.DateOnly))
		assert.Contains(t, n.text[0], "AccessDenied")
		assert.Contains(t, n.text[0], "keeps growing")
		assert.Contains(t, n.text[0], "removed without being archived")
		assert.NotContains(t, n.text[0], "the-key")

		for _, job := range jobs {
			assert.True(t, job.Day.Equal(day))
			assert.Equal(t, []string{"the-id", "the-key", stored.ID}, []string{job.To.AccessKeyID, job.To.SecretAccessKey, job.To.ID})
		}

		fail, steps = nil, nil
		require.NoError(t, pass())
		gotCalls, gotBlocks = calls(t, db)
		assert.Equal(t, []int64{0, 0}, []int64{gotCalls, gotBlocks})
		want := []string{"archive", "final"}
		if e == pgtest.Postgres { // for each raw table
			want = append(want, want...)
		}
		assert.Equal(t, want, steps)
	})
}

// Only switching the archive off lets the rows go without one.
func TestArchiveUnusable_Postgres(t *testing.T) {
	for name, c := range map[string]struct {
		breakIt func(t *testing.T, db *gorm.DB, a *archiver)
		want    string
	}{
		"no sink in this build": {func(_ *testing.T, _ *gorm.DB, a *archiver) { a.sink = nil }, errNoSink.Error()},
		"the setting is broken": {func(t *testing.T, db *gorm.DB, _ *archiver) {
			require.NoError(t, db.Exec("UPDATE ledger_settings SET archive = '{'").Error)
		}, "cannot be read"},
		"the setting is incomplete": {func(t *testing.T, db *gorm.DB, _ *archiver) {
			require.NoError(t, db.Exec("UPDATE ledger_settings SET archive = '{}'").Error)
		}, "incomplete"},
		"a secret is gone": {func(t *testing.T, db *gorm.DB, _ *archiver) {
			require.NoError(t, db.Unscoped().Where("var_name = ?", "ARCHIVE_KEY").Delete(&secrets.Secret{}).Error)
		}, "the secret of secret_access_key"},
	} {
		t.Run(name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
				withSecrets(t, db)
				ran := 0
				sink := func(context.Context, ArchiveJob) (ArchivedDay, error) { ran++; return ArchivedDay{Calls: 2}, nil }
				theSink(t, sink)
				setArchive(t, db, testArchive())
				n := &told{}
				a := &archiver{sink: sink, notify: n}
				_, pass := expired(t, e, db, a)
				c.breakIt(t, db, a)

				require.ErrorContains(t, pass(), c.want)
				got, _ := calls(t, db)
				assert.EqualValues(t, 2, got, "kept")
				require.Eventually(t, func() bool { return n.count() == 1 }, 5*time.Second, 10*time.Millisecond)

				archiveSink = a.sink
				assert.Empty(t, setArchive(t, db, models.LedgerArchive{}))
				require.NoError(t, pass())
				got, _ = calls(t, db)
				assert.Zero(t, got, "gone without an archive")
				assert.Zero(t, ran)
			})
		})
	}
}

// A run learns that the setting has changed. Nobody is told: the next run
// follows the new one.
func TestArchiveChanged_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		withSecrets(t, db)
		sink := func(ctx context.Context, job ArchiveJob) (ArchivedDay, error) {
			setArchive(t, db, models.LedgerArchive{})
			return ArchivedDay{}, job.StillWanted(ctx)
		}
		theSink(t, sink)
		setArchive(t, db, testArchive())
		n := &told{}
		_, pass := expired(t, e, db, &archiver{sink: sink, notify: n})
		require.ErrorIs(t, pass(), errArchiveChanged)
		time.Sleep(50 * time.Millisecond)
		assert.Zero(t, n.count())
	})
}

// When the final step fails, the archive runs again. Calls that came after it are
// counted once.
func TestArchiveThenFinal_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		withSecrets(t, db)
		archived := 0
		sink := func(context.Context, ArchiveJob) (ArchivedDay, error) { archived++; return ArchivedDay{Calls: 2}, nil }
		theSink(t, sink)
		setArchive(t, db, testArchive())
		fail := errors.New("not now")
		n := &told{}
		var day time.Time
		a := &archiver{sink: sink, notify: n, then: func(context.Context, *gorm.DB, time.Time) error { return fail }}
		day, pass := expired(t, e, db, a)
		require.ErrorIs(t, pass(), fail)
		assert.NotZero(t, archived)
		time.Sleep(50 * time.Millisecond)
		assert.Zero(t, n.count(), "the archive did not fail")

		store(t, db, callAt(day.Add(3*time.Hour), 1))
		fail = nil
		var counted int64
		before := recordUnarchived
		t.Cleanup(func() { recordUnarchived = before })
		recordUnarchived = func(calls int64) { counted += calls }
		for range 2 {
			require.NoError(t, a.beforeDay(t.Context(), db, day))
		}
		require.NoError(t, pass())
		assert.EqualValues(t, 1, counted)
		got, _ := calls(t, db)
		assert.Zero(t, got)
	})
}

// A notification that was not delivered is tried again.
func TestArchiveTellAgain(t *testing.T) {
	n := &told{fail: errors.New("no mail")}
	a := &archiver{notify: n, now: time.Now}
	for i := 1; i <= 2; i++ {
		require.Eventually(t, func() bool { a.tell(today(), errNoSink); return n.count() >= i }, 5*time.Second, 10*time.Millisecond)
	}
	(&archiver{now: time.Now}).tell(today(), errNoSink) // nobody to tell
}

// A run that is cut off says that the next one carries on.
func TestArchiveOutOfTime(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	withSecrets(t, db)
	sink := func(ctx context.Context, _ ArchiveJob) (ArchivedDay, error) {
		<-ctx.Done()
		return ArchivedDay{}, ctx.Err()
	}
	theSink(t, sink)
	setArchive(t, db, testArchive())
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	n := &told{}
	a := &archiver{sink: sink, notify: n, now: time.Now}
	require.ErrorIs(t, a.beforeDay(ctx, db, today()), context.DeadlineExceeded)
	require.Eventually(t, func() bool { return n.count() == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Contains(t, n.text[0], "the next run carries on")
}
