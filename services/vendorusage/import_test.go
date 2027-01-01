package vendorusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type leader struct{ leads atomic.Bool }

func (l *leader) IsLeader() bool                 { return l.leads.Load() }
func (*leader) OnLeading(func()) (remove func()) { return func() {} }

func leading() *leader {
	l := &leader{}
	l.leads.Store(true)
	return l
}

func migrate(t testing.TB, db *gorm.DB) *gorm.DB {
	t.Helper()
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	require.NoError(t, db.AutoMigrate(&models.VendorConnector{}, &models.VendorUsageDay{}, &models.VendorIdentity{}, &models.SecretReference{}, &models.User{}, &secrets.Secret{}))
	return db
}

func ptr[T any](v T) *T { return &v }

// fake is a vendor whose answers a test sets.
type fake struct {
	mu    sync.Mutex
	days  []string // in the order of the requests
	fetch func(day time.Time) ([]models.VendorUsageDay, error)
}

func (f *fake) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.days
	f.days = nil
	return out
}

func (f *fake) vendor() Vendor {
	v := anthropic
	v.Fetch = func(_ context.Context, _ *Account, day time.Time) ([]models.VendorUsageDay, error) {
		f.mu.Lock()
		f.days = append(f.days, day.Format(time.DateOnly))
		f.mu.Unlock()
		return f.fetch(day)
	}
	return v
}

func used(actor string, requests int64) []models.VendorUsageDay {
	return []models.VendorUsageDay{{Product: "claude_code", ActorType: models.VendorActorUser, Actor: actor, Currency: "USD", Requests: &requests}}
}

type clock struct{ at time.Time }

func (c *clock) set(s string) { c.at, _ = time.Parse("2006-01-02 15:04", s) }

func newImporter(db *gorm.DB, f *fake, now *clock, l *leader) *importer {
	return &importer{db: db, leader: l, now: func() time.Time { return now.at }, vendor: func(string) (Vendor, bool) { return f.vendor(), true }}
}

// connector was made on 2026-12-12.
func connector(t testing.TB, db *gorm.DB) *models.VendorConnector {
	t.Helper()
	c, err := Create(db, "anthropic", Input{Name: ptr("a"), APIKey: ptr(testKey)})
	require.NoError(t, err)
	require.NoError(t, db.Model(c).UpdateColumn("created_at", time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)).Error)
	return c
}

func reload(t testing.TB, db *gorm.DB, id uint) models.VendorConnector {
	t.Helper()
	c, err := Get(db, id)
	require.NoError(t, err)
	return *c
}

func requestsOn(t testing.TB, db *gorm.DB, day string) map[string]int64 {
	t.Helper()
	at, err := time.Parse(time.DateOnly, day)
	require.NoError(t, err)
	var rows []models.VendorUsageDay
	require.NoError(t, db.Where("day = ?", at).Find(&rows).Error)
	out := map[string]int64{}
	for _, r := range rows {
		out[r.Actor] = *r.Requests
	}
	return out
}

func TestImport_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		c := connector(t, db)
		f, now := &fake{fetch: func(time.Time) ([]models.VendorUsageDay, error) { return used("a@example.com", 1), nil }}, &clock{}
		now.set("2026-12-13 05:00")
		i := newImporter(db, f, now, leading())
		ctx := context.Background()

		i.pass(ctx)
		days := f.asked()
		require.Len(t, days, 31)
		assert.Equal(t, []string{"2026-11-12", "2026-12-12"}, []string{days[0], days[30]}, "30 days before the connector, up to yesterday")
		got := reload(t, db, c.ID)
		assert.Equal(t, "2026-12-12", got.ImportedThrough.Format(time.DateOnly))
		assert.Empty(t, got.LastError)
		assert.Equal(t, map[string]int64{"a@example.com": 1}, requestsOn(t, db, "2026-12-12"))

		now.set("2026-12-13 23:00")
		i.pass(ctx)
		assert.Empty(t, f.asked(), "once a day")

		// The ticker missed two days, and the vendor corrected one.
		f.fetch = func(day time.Time) ([]models.VendorUsageDay, error) {
			if day.Format(time.DateOnly) == "2026-12-02" {
				return used("b@example.com", 7), nil
			}
			return used("a@example.com", 2), nil
		}
		now.set("2026-12-16 00:10")
		i.pass(ctx)
		days = f.asked()
		assert.Equal(t, []string{"2026-12-13", "2026-12-14", "2026-12-15", "2026-12-01"}, days[:4], "what is new comes first")
		assert.Equal(t, "2026-12-12", days[len(days)-1])
		assert.Equal(t, map[string]int64{"b@example.com": 7}, requestsOn(t, db, "2026-12-02"), "replaced")
		assert.Equal(t, map[string]int64{"a@example.com": 2}, requestsOn(t, db, "2026-12-14"))
		assert.Equal(t, map[string]int64{"a@example.com": 1}, requestsOn(t, db, "2026-11-20"), "final")
	})
}

// What vendors bill is for reports only: it is no chat record, and changes nothing
// that budgets and the anomaly detection read.
func TestImport_CostsStayApart_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		require.NoError(t, db.AutoMigrate(append(models.AnalyticsModels(), &models.UsageDaily{}, &models.AgentSpendDay{})...))
		now := &clock{}
		now.set("2026-12-13 05:00")
		user := &models.User{Email: "a@example.com"}
		require.NoError(t, db.Create(user).Error)
		require.NoError(t, db.Create(&models.LLMChatRecord{TimeStamp: now.at.AddDate(0, 0, -1), UserID: user.ID, Cost: 10, Currency: "USD"}).Error)
		connector(t, db)
		contents := func() map[string][]map[string]any {
			tables, err := db.Migrator().GetTables()
			require.NoError(t, err)
			out := map[string][]map[string]any{}
			for _, table := range tables {
				if table == "vendor_usage_days" || table == "vendor_connectors" || strings.HasPrefix(table, "sqlite_") {
					continue
				}
				var rows []map[string]any
				require.NoError(t, db.Table(table).Find(&rows).Error)
				out[table] = rows
			}
			return out
		}
		before := contents()
		require.Len(t, before["llm_chat_records"], 1)

		cost := int64(5e9)
		newImporter(db, &fake{fetch: func(time.Time) ([]models.VendorUsageDay, error) {
			var rows []models.VendorUsageDay
			for _, product := range models.VendorCostProducts {
				rows = append(rows, models.VendorUsageDay{Product: product, ActorType: models.VendorActorUser, Actor: "a@example.com", Currency: "USD", CostNanos: &cost})
			}
			return rows, nil
		}}, now, leading()).pass(context.Background())
		var n int64
		require.NoError(t, db.Model(&models.VendorUsageDay{}).Count(&n).Error)
		require.EqualValues(t, 31*len(models.VendorCostProducts), n)
		assert.Equal(t, before, contents())
	})
}

// Two replicas that both believe to lead import a day once.
func TestImport_TwoReplicas_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrate(t, db)
		connector(t, db)
		f, now := &fake{fetch: func(time.Time) ([]models.VendorUsageDay, error) { return used("a@example.com", 1), nil }}, &clock{}
		now.set("2026-12-13 05:00")
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				newImporter(db, f, now, leading()).pass(context.Background())
			}()
		}
		wg.Wait()
		assert.Len(t, f.asked(), 31)
		var n int64
		require.NoError(t, db.Model(&models.VendorUsageDay{}).Count(&n).Error)
		assert.EqualValues(t, 31, n)
	})
}

func TestImport_Failures(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	c := connector(t, db)
	bad := "2026-12-13"
	reason := errors.New("the answer is not as expected: data is missing")
	f, now := &fake{}, &clock{}
	f.fetch = func(day time.Time) ([]models.VendorUsageDay, error) {
		if day.Format(time.DateOnly) == bad {
			return nil, reason
		}
		return used("a@example.com", 1), nil
	}
	now.set("2026-12-16 05:00")
	i := newImporter(db, f, now, leading())
	ctx := context.Background()
	i.pass(ctx)
	got := reload(t, db, c.ID)
	assert.Equal(t, "2026-12-13: "+reason.Error(), got.LastError)
	assert.Equal(t, "2026-12-12", got.ImportedThrough.Format(time.DateOnly))
	assert.Empty(t, requestsOn(t, db, "2026-12-14"), "nothing after a day that is not known")
	assert.True(t, Known(got, dec1.AddDate(0, 0, 11)))
	assert.False(t, Known(got, dec1.AddDate(0, 0, 12)), "not known, which is not unused")
	assert.False(t, Known(got, dec1.AddDate(0, 0, 10)), "before the connector")
	f.asked()

	now.set("2026-12-16 05:59")
	i.pass(ctx)
	assert.Empty(t, f.asked())
	now.set("2026-12-16 06:01")
	i.pass(ctx)
	assert.Equal(t, []string{bad}, f.asked(), "again after an hour")

	// An earlier day that fails keeps its rows.
	bad = "2026-12-05"
	now.set("2026-12-16 08:00")
	i.pass(ctx)
	got = reload(t, db, c.ID)
	assert.Contains(t, got.LastError, "2026-12-05: ")
	assert.Equal(t, "2026-12-15", got.ImportedThrough.Format(time.DateOnly))
	assert.Equal(t, map[string]int64{"a@example.com": 1}, requestsOn(t, db, "2026-12-05"))

	bad = ""
	now.set("2026-12-16 10:00")
	i.pass(ctx)
	assert.Empty(t, reload(t, db, c.ID).LastError)
}

func TestImport_NotReady(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	c := connector(t, db)
	f, now := &fake{}, &clock{}
	f.fetch = func(day time.Time) ([]models.VendorUsageDay, error) {
		switch d := day.Format(time.DateOnly); {
		case d < "2026-12-01":
			return nil, ErrNoData
		case d == "2026-12-14":
			return nil, ErrNotReady
		}
		return used("a@example.com", 1), nil
	}
	now.set("2026-12-15 03:00")
	i := newImporter(db, f, now, leading())
	i.pass(context.Background())
	got := reload(t, db, c.ID)
	assert.Empty(t, got.LastError, "a day that is not there yet is no failure")
	assert.Equal(t, "2026-12-13", got.ImportedThrough.Format(time.DateOnly))
	f.asked()
	now.set("2026-12-15 04:30")
	i.pass(context.Background())
	assert.Equal(t, []string{"2026-12-14"}, f.asked(), "only what is missing")
	now.set("2026-12-17 00:01")
	i.pass(context.Background())
	assert.Contains(t, reload(t, db, c.ID).LastError, "2026-12-14: "+ErrNotReady.Error())

	// Nothing for a day after the connector was made is not an unused day.
	f.fetch = func(day time.Time) ([]models.VendorUsageDay, error) { return nil, ErrNoData }
	now.set("2026-12-18 00:01")
	i.pass(context.Background())
	got = reload(t, db, c.ID)
	assert.Contains(t, got.LastError, ErrNoData.Error())
	assert.Equal(t, "2026-12-13", got.ImportedThrough.Format(time.DateOnly))
}

// Only Anthropic says up to when it has data. For the others a day that was just
// over would look like one with little or no use.
func TestImport_Unsaid(t *testing.T) {
	for _, v := range Vendors() {
		if v.ID == "anthropic" {
			assert.False(t, v.Unsaid)
			continue
		}
		t.Run(v.ID, func(t *testing.T) {
			db := migrate(t, pgtest.OpenSQLite(t))
			c := connector(t, db)
			f, now := &fake{}, &clock{}
			f.fetch = func(time.Time) ([]models.VendorUsageDay, error) { return nil, nil }
			i := newImporter(db, f, now, leading())
			i.vendor = func(string) (Vendor, bool) {
				v := v
				v.CheckKey, v.Config, v.Fetch = func(string) error { return nil }, nil, f.vendor().Fetch
				return v, true
			}
			for at, through := range [][2]string{{"2026-12-15 00:01", "2026-12-13"}, {"2026-12-15 23:59", "2026-12-13"}, {"2026-12-16 00:01", "2026-12-14"}} {
				now.set(through[0])
				now.at = now.at.Add(v.Delay - 24*time.Hour)
				i.pass(context.Background())
				got := reload(t, db, c.ID)
				assert.Empty(t, got.LastError, "it is no failure")
				require.NotNil(t, got.ImportedThrough)
				assert.Equal(t, through[1], got.ImportedThrough.Format(time.DateOnly), through[0])
				if days := f.asked(); at < 2 {
					assert.NotContains(t, days, "2026-12-14", "not even read")
				} else {
					assert.Contains(t, days, "2026-12-14")
				}
			}
		})
	}
}

func TestImport_Changed(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, db *gorm.DB, id uint, l *leader)
		days   int
	}{
		"paused": {func(t *testing.T, db *gorm.DB, id uint, _ *leader) {
			_, _, err := SetPaused(db, id, true)
			require.NoError(t, err)
		}, 0},
		"new key": {func(t *testing.T, db *gorm.DB, id uint, _ *leader) {
			_, _, err := Update(db, id, Input{APIKey: ptr("sk-ant-other")})
			require.NoError(t, err)
		}, 0},
		"deleted":              {func(t *testing.T, db *gorm.DB, id uint, _ *leader) { _, err := Delete(db, id); require.NoError(t, err) }, 0},
		"no longer the leader": {func(_ *testing.T, _ *gorm.DB, _ uint, l *leader) { l.leads.Store(false) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			db := migrate(t, pgtest.OpenSQLite(t))
			c := connector(t, db)
			f, now, l := &fake{}, &clock{}, leading()
			now.set("2026-12-13 05:00")
			f.fetch = func(day time.Time) ([]models.VendorUsageDay, error) {
				tc.change(t, db, c.ID, l)
				return used("a@example.com", 1), nil
			}
			newImporter(db, f, now, l).pass(context.Background())
			assert.Len(t, f.asked(), 1, "stops")
			var n int64
			require.NoError(t, db.Model(&models.VendorUsageDay{}).Count(&n).Error)
			assert.Zero(t, n)
			if name != "deleted" {
				assert.Empty(t, reload(t, db, c.ID).LastError)
			}
		})
	}
	db := migrate(t, pgtest.OpenSQLite(t))
	c := connector(t, db)
	_, _, err := SetPaused(db, c.ID, true)
	require.NoError(t, err)
	f, now := &fake{}, &clock{}
	now.set("2026-12-13 05:00")
	newImporter(db, f, now, leading()).pass(context.Background())
	newImporter(db, f, now, &leader{}).pass(context.Background())
	assert.Empty(t, f.asked())
	assert.ErrorIs(t, RunSoon(db, c.ID), ErrInvalid)
	_, _, err = SetPaused(db, c.ID, false)
	require.NoError(t, err)
	f.fetch = func(time.Time) ([]models.VendorUsageDay, error) { return nil, nil }
	i := newImporter(db, f, now, leading())
	i.pass(context.Background())
	assert.NotEmpty(t, f.asked())
	require.NoError(t, RunSoon(db, c.ID))
	i.pass(context.Background())
	assert.NotEmpty(t, f.asked(), "again, although it ran today")
}

func rawKey(t testing.TB, db *gorm.DB, id uint) string {
	t.Helper()
	var raw string
	require.NoError(t, db.Raw("SELECT api_key_encrypted FROM vendor_connectors WHERE id = ?", id).Scan(&raw).Error)
	return raw
}

func TestConnector_Key(t *testing.T) {
	var logs bytes.Buffer
	out := logrus.StandardLogger().Out
	logrus.SetOutput(&logs)
	t.Cleanup(func() { logrus.SetOutput(out) })
	db := migrate(t, pgtest.OpenSQLite(t))
	c := connector(t, db)
	raw := rawKey(t, db, c.ID)
	assert.True(t, strings.HasPrefix(raw, "$ENC/"))
	assert.NotContains(t, raw, testKey)

	_, after, err := Update(db, c.ID, Input{Name: ptr("b")})
	require.NoError(t, err)
	assert.Equal(t, raw, rawKey(t, db, c.ID), "a change of the name leaves the key")
	const rotated = "sk-ant-admin01-another"
	before, after, err := Update(db, c.ID, Input{APIKey: ptr(rotated)})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(rawKey(t, db, c.ID), "$ENC/"))
	assert.NotEqual(t, raw, rawKey(t, db, c.ID))
	got, err := after.APIKey()
	require.NoError(t, err)
	assert.Equal(t, rotated, got)
	for _, v := range []any{c, before, after} {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		for _, secret := range []string{testKey, rotated, "$ENC/"} {
			assert.NotContains(t, string(data), secret)
		}
	}

	// A vendor that repeats the key does not get it into the error or the log.
	refused := loadFixture(t, "anthropic/401-invalid-key.json").with(t, "API key is invalid.", "The key "+rotated+" is invalid.")
	api := newVendorAPI(t, either(refused, refused))
	now := &clock{}
	now.set("2026-12-13 05:00")
	i := newImporter(db, nil, now, leading())
	i.vendor = func(string) (Vendor, bool) {
		v := anthropic
		v.URL, v.Interval = api.URL, 0
		return v, true
	}
	i.pass(context.Background())
	text := reload(t, db, c.ID).LastError
	assert.Contains(t, text, "does not accept the key")
	assert.NotContains(t, text, rotated)
	assert.NotContains(t, logs.String(), rotated)

	for _, key := range []string{"", " ", "sk-proj-1", models.CredentialRedacted} {
		_, _, err = Update(db, c.ID, Input{APIKey: &key})
		assert.ErrorIs(t, err, ErrInvalid, key)
	}
	t.Setenv("TYK_AI_SECRET_KEY", "")
	_, _, err = Update(db, c.ID, Input{APIKey: ptr(testKey)})
	assert.ErrorIs(t, err, models.ErrVendorKeyUnusable)
}

func TestConnector_SecretReference(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	secrets.SetDBRef(db)
	c, err := Create(db, "anthropic", Input{Name: ptr("a"), APIKey: ptr("$SECRET/VENDOR_KEY")})
	require.NoError(t, err)
	refs := func() []models.SecretReference {
		var out []models.SecretReference
		require.NoError(t, db.Find(&out).Error)
		return out
	}
	require.Len(t, refs(), 1)
	assert.Equal(t, "VENDOR_KEY", refs()[0].SecretName)
	t.Setenv("TYK_AI_SECRET_KEY", "another")
	_, _, err = Update(db, c.ID, Input{Name: ptr("b")})
	require.NoError(t, err)
	assert.Len(t, refs(), 1, "a key that cannot be read still refers to it")
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	assert.Equal(t, models.SecretRefObjectVendorConnector, refs()[0].ObjectType)
	assert.NotContains(t, rawKey(t, db, c.ID), "VENDOR_KEY")

	_, err = anthropic.account(c)
	assert.ErrorIs(t, err, errKey, "the reference is never sent")
	require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: "VENDOR_KEY", Value: testKey}))
	a, err := anthropic.account(c)
	require.NoError(t, err)
	assert.Equal(t, testKey, a.Key)

	_, _, err = Update(db, c.ID, Input{Name: ptr("b")})
	require.NoError(t, err)
	assert.Equal(t, "b", refs()[0].ObjectName)
	_, _, err = Update(db, c.ID, Input{APIKey: ptr(testKey)})
	require.NoError(t, err)
	assert.Empty(t, refs())
	_, _, err = Update(db, c.ID, Input{APIKey: ptr("$SECRET/VENDOR_KEY")})
	require.NoError(t, err)
	_, err = Delete(db, c.ID)
	require.NoError(t, err)
	assert.Empty(t, refs())
}

func TestConnector_Config(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	_, err := Create(db, "anthropic", Input{Name: ptr("a"), APIKey: ptr(testKey), Config: map[string]string{"sk-ant-oops-in-the-wrong-place": "x"}})
	require.ErrorIs(t, err, ErrInvalid)
	assert.NotContains(t, err.Error(), "oops")
	_, err = Create(db, "nobody", Input{Name: ptr("a"), APIKey: ptr(testKey)})
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = Create(db, "anthropic", Input{APIKey: ptr(testKey)})
	assert.ErrorIs(t, err, ErrInvalid)

	v := anthropic
	v.Config = []Field{{Key: "organization", Pattern: regexp.MustCompile(`^.+$`)}}
	set := func(config map[string]string) error {
		return v.apply(&models.VendorConnector{}, Input{Config: config})
	}
	for _, value := range []string{"acme", "acme-inc", "0a1b2c3d-0a1b-4c3d-8e9f-0a1b2c3d4e5f"} {
		assert.NoError(t, set(map[string]string{"organization": value}))
	}
	for _, value := range []string{"", "$SECRET/A", "$ENV/A", "sk-ant-x", "ghp_abc", "github_pat_x", "Bearer x", "https://a:b@example.com", strings.Repeat("a1", 16)} {
		assert.ErrorIs(t, set(map[string]string{"organization": value}), ErrInvalid, value)
	}
	assert.ErrorIs(t, set(map[string]string{}), ErrInvalid, "required")
	assert.ErrorIs(t, set(map[string]string{"organization": "a", "api_key": "b"}), ErrInvalid)
}

func TestVendors(t *testing.T) {
	for _, v := range Vendors() {
		assert.NotEmpty(t, v.Name)
		assert.NotEmpty(t, v.KeyHelp)
		assert.True(t, strings.HasPrefix(v.URL, "https://") && !strings.HasSuffix(v.URL, "/"), v.URL)
		assert.LessOrEqual(t, len(v.ID), 32)
		today := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
		assert.True(t, v.Corrected(today).Before(today) && v.Oldest(today).Before(today))
		for _, f := range v.Config {
			assert.NotNil(t, f.Pattern, f.Key)
		}
	}
	corrected := func(day string) string {
		at, _ := time.Parse(time.DateOnly, day)
		return anthropic.Corrected(at).Format(time.DateOnly)
	}
	assert.Equal(t, "2026-11-01", corrected("2026-12-10"))
	assert.Equal(t, "2026-12-01", corrected("2026-12-11"))
	assert.Equal(t, "2026-12-01", corrected("2027-01-01"))
}

func TestAccount_Proxy(t *testing.T) {
	cost, usage := reports(t)
	api := newVendorAPI(t, either(cost, usage))
	target, err := url.Parse(api.URL)
	require.NoError(t, err)
	netguardtest.BlockInternal(t)
	netguardtest.StubLookupIP(t, map[string]string{"vendor.example": "203.0.113.7"})
	proxy := netguardtest.NewForwardProxy(t, map[string]string{"vendor.example:80": target.Host})
	netguardtest.StubProxy(t, proxy.URL)
	a := &Account{Key: testKey, URL: "http://vendor.example"}
	rows, err := anthropic.Fetch(context.Background(), a, dec1)
	require.NoError(t, err)
	assert.NotEmpty(t, rows)
	assert.Len(t, proxy.Seen(), 2)

	t.Setenv(netguard.EnvAllowedHosts, "api.openai.com")
	_, err = anthropic.Fetch(context.Background(), a, dec1)
	assert.ErrorContains(t, err, netguard.EnvAllowedHosts)
	assert.ErrorContains(t, err, "vendor.example")
	assert.Len(t, proxy.Seen(), 2)
}

func TestAccount_Do(t *testing.T) {
	var other atomic.Int32
	elsewhere := newVendorAPI(t, func(*http.Request) fixture { other.Add(1); return fixture{} })
	f := fixture{}
	f.Response.Status, f.Response.Headers = http.StatusFound, map[string]string{"Location": elsewhere.URL}
	_, api, _, err := fetchDay(t, either(f, f))
	assert.ErrorContains(t, err, "redirect")
	assert.Zero(t, other.Load(), "the key goes nowhere else")
	assert.Len(t, api.seen(), 1)

	f = fixture{}
	f.Response.Status, f.Response.BodyText = http.StatusBadGateway, "<html>ana@example.com</html>"
	_, api, _, err = fetchDay(t, either(f, f))
	assert.ErrorContains(t, err, "502")
	assert.NotContains(t, err.Error(), "html")
	assert.Len(t, api.seen(), maxAttempts)

	api.Close()
	a := &Account{Key: testKey, URL: api.URL, wait: func(context.Context, time.Duration) error { return nil }}
	_, err = anthropic.Fetch(context.Background(), a, dec1)
	assert.ErrorContains(t, err, "connection failed")
	assert.NotContains(t, err.Error(), "products")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = anthropic.Fetch(ctx, a, dec1)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestPeople(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	day := func(s string) time.Time {
		at, err := time.Parse(time.DateOnly, s)
		require.NoError(t, err)
		return at
	}
	add := func(email, created, deleted string) uint {
		u := models.User{Email: email, Name: "x"}
		require.NoError(t, db.Create(&u).Error)
		require.NoError(t, db.Model(&u).UpdateColumn("created_at", day(created)).Error)
		if deleted != "" {
			require.NoError(t, db.Delete(&u).Error)
			require.NoError(t, db.Unscoped().Model(&u).UpdateColumn("deleted_at", day(deleted).Add(15*time.Hour)).Error)
		}
		return u.ID
	}
	first := add("First@Example.com", "2026-12-10", "")
	add("again@example.com", "2026-01-01", "2026-12-05")
	again := add("again@example.com", "2026-12-07", "")
	add("gone@example.com", "2026-01-01", "2026-12-05")
	p, err := LoadPeople(db, "anthropic", []string{"first@example.com", "again@example.com", "gone@example.com", "nobody@example.com"})
	require.NoError(t, err)
	assert.Equal(t, first, p.UserID("first@example.com", day("2026-12-01")), "use from before a first account")
	assert.Zero(t, p.UserID("again@example.com", day("2026-12-04")))
	assert.Zero(t, p.UserID("again@example.com", day("2026-12-05")), "the day of the deletion")
	assert.Equal(t, again, p.UserID("again@example.com", day("2026-12-06")))
	assert.Zero(t, p.UserID("gone@example.com", day("2026-12-08")))
	assert.Zero(t, p.UserID("nobody@example.com", day("2026-12-08")))
}

// The history of a vendor's user outlives the Studio user.
func TestDeletedUserKeepsUsage(t *testing.T) {
	db := migrate(t, pgtest.OpenSQLite(t))
	c := connector(t, db)
	u := models.User{Email: "a@example.com", Name: "x"}
	require.NoError(t, db.Create(&u).Error)
	row := used("a@example.com", 1)[0]
	row.ConnectorID, row.Vendor, row.Day = c.ID, c.Vendor, dec1
	require.NoError(t, db.Create(&row).Error)
	require.NoError(t, u.Delete(db))
	assert.Len(t, requestsOn(t, db, "2026-12-01"), 1)
	_, err := Delete(db, c.ID)
	require.NoError(t, err)
	assert.Empty(t, requestsOn(t, db, "2026-12-01"), "a deleted connector takes its rows along")
}
