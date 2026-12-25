package services

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var admin = &AdminActor{UserID: 1}

// A save of an App under way while a full administrator changes which
// subjects the agent may assert does not write the old values back; the
// administrator's own change is saved, and only what it names.
func TestAgentSubjectAssertion_StaleSave(t *testing.T) {
	yes, no, pattern, budget := true, false, "*@acme.com", 10.0
	run := func(t *testing.T, s *Service) {
		u := &models.User{Email: "o@x.io", Name: "o"}
		require.NoError(t, s.DB.Create(u).Error)
		var during func(tx *gorm.DB)
		require.NoError(t, s.DB.Callback().Update().Before("gorm:begin_transaction").Register("test:during", func(tx *gorm.DB) {
			if a, ok := tx.Statement.Dest.(*models.App); ok && a.ID != 0 && during != nil {
				f := during
				during = nil
				f(tx.Session(&gorm.Session{NewDB: true}))
			}
		}))
		update := func(id uint, opts ...AppOption) error {
			_, err := s.UpdateApp(id, "renamed", "", u.ID, nil, nil, nil, &budget, nil, nil, opts...)
			return err
		}
		for name, save := range map[string]func(id uint) error{
			"rename":            func(id uint) error { return update(id) },
			"other agent field": func(id uint) error { return update(id, WithAgent(AgentSpec{AgentType: &pattern})) },
			"written back":      func(id uint) error { return update(id, WithAgent(AgentSpec{MayAssertSubject: &yes})) },
			"budget reset":      s.ResetAppBudget,
			"metadata": func(id uint) error {
				_, err := s.PatchAppMetadata(id, "k", "v", false)
				return err
			},
		} {
			t.Run(name, func(t *testing.T) {
				app, err := s.CreateApp("bot", "", u.ID, nil, nil, nil, &budget, nil, nil, WithAgent(AgentSpec{MayAssertSubject: &yes, Admin: admin}))
				require.NoError(t, err)
				during = func(tx *gorm.DB) {
					require.NoError(t, tx.Exec("UPDATE apps SET may_assert_subject = ?, assert_subject_pattern = ? WHERE id = ?", false, pattern, app.ID).Error)
				}
				require.NoError(t, save(app.ID))
				require.Nil(t, during, "the change came in between")
				var a models.App
				require.NoError(t, s.DB.First(&a, app.ID).Error)
				assert.False(t, a.MayAssertSubject, "the permission stays taken away")
				assert.Equal(t, pattern, a.AssertSubjectPattern, "the pattern stays narrowed")
			})
		}

		t.Run("the administrator's own change", func(t *testing.T) {
			app, err := s.CreateApp("bot", "", u.ID, nil, nil, nil, &budget, nil, nil, WithAgent(AgentSpec{}))
			require.NoError(t, err)
			stored := func() (bool, string) {
				var a models.App
				require.NoError(t, s.DB.First(&a, app.ID).Error)
				return a.MayAssertSubject, a.AssertSubjectPattern
			}
			spaced, empty, bad := " *@acme.com ", "", "a,,b"
			for _, step := range []struct {
				spec    AgentSpec
				may     bool
				pattern string
			}{
				{AgentSpec{MayAssertSubject: &yes}, true, ""},
				{AgentSpec{AssertSubjectPattern: &spaced}, true, pattern},
				{AgentSpec{MayAssertSubject: &no}, false, pattern},
				{AgentSpec{MayAssertSubject: &yes, AssertSubjectPattern: &empty}, true, ""},
			} {
				step.spec.Admin = admin
				got, err := s.UpdateApp(app.ID, "bot", "", u.ID, nil, nil, nil, &budget, nil, nil, WithAgent(step.spec))
				require.NoError(t, err)
				assert.Equal(t, step.may, got.MayAssertSubject)
				may, p := stored()
				assert.Equal(t, step.may, may)
				assert.Equal(t, step.pattern, p)
			}
			require.ErrorIs(t, update(app.ID, WithAgent(AgentSpec{MayAssertSubject: &no, AssertSubjectPattern: &bad})), models.ErrInvalidAppKind)
			may, _ := stored()
			assert.True(t, may, "a refused change writes nothing")
		})
	}
	t.Run("sqlite", func(t *testing.T) {
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "apps.db")+"?_busy_timeout=10000"), &gorm.Config{})
		require.NoError(t, err)
		t.Cleanup(func() {
			if sqlDB, err := db.DB(); err == nil {
				sqlDB.Close()
			}
		})
		require.NoError(t, models.InitModels(db))
		run(t, NewService(db))
	})
	t.Run("postgres", func(t *testing.T) { run(t, setupIsolatedPostgresService(t)) })
}

// Whoever calls the service: which subjects an agent may assert changes only
// for a full administrator, and a refused change saves nothing.
func TestAgentSubjectAssertion_FullAdminOnly(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "apps.db")), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	require.NoError(t, models.InitModels(db))
	s := NewService(db)
	u := &models.User{Email: "o@x.io", Name: "o"}
	require.NoError(t, db.Create(u).Error)
	yes, no, pattern, other, spaced, empty := true, false, "*@acme.com,bob", "eve", " *@acme.com, bob ", ""
	create := func(spec AgentSpec) (*models.App, error) {
		return s.CreateApp("bot", "", u.ID, nil, nil, nil, nil, nil, nil, WithAgent(spec))
	}

	for _, spec := range []AgentSpec{{MayAssertSubject: &yes}, {AssertSubjectPattern: &pattern}} {
		_, err := create(spec)
		require.ErrorIs(t, err, ErrSubjectAssertionAdmin)
	}
	_, err = create(AgentSpec{MayAssertSubject: &no, AssertSubjectPattern: &empty})
	require.NoError(t, err, "the defaults are no change")

	app, err := create(AgentSpec{MayAssertSubject: &yes, AssertSubjectPattern: &pattern, Admin: admin})
	require.NoError(t, err)
	update := func(spec AgentSpec) error {
		_, err := s.UpdateApp(app.ID, "renamed", "", u.ID, nil, nil, nil, nil, nil, nil, WithAgent(spec))
		return err
	}
	for _, spec := range []AgentSpec{{MayAssertSubject: &no}, {AssertSubjectPattern: &other}, {AssertSubjectPattern: &empty}} {
		require.ErrorIs(t, update(spec), ErrSubjectAssertionAdmin)
	}
	var a models.App
	require.NoError(t, db.First(&a, app.ID).Error)
	assert.Equal(t, "bot", a.Name)
	assert.True(t, a.MayAssertSubject)
	assert.Equal(t, pattern, a.AssertSubjectPattern)
	require.NoError(t, update(AgentSpec{MayAssertSubject: &yes, AssertSubjectPattern: &spaced}), "the stored values are no change")
}

// assertionAudit keeps the audit records it is given.
type assertionAudit struct {
	audit.Service
	recs []*models.AuditRecord
}

func (a *assertionAudit) Record(_ context.Context, rec *models.AuditRecord) error {
	a.recs = append(a.recs, rec)
	return nil
}

// Two administrators change a field each at the same time: both changes hold,
// and each has a record of its own that names its administrator and field,
// wherever between read and write the other one falls. During the App's save
// itself it cannot: the save holds the App's row, so the other one waits.
func TestAgentSubjectAssertion_OverlappingChangesAudited(t *testing.T) {
	yes, pattern := true, "*@acme.com"
	run := func(t *testing.T, s *Service) {
		trail := &assertionAudit{}
		s.SetAuditService(trail)
		first := &models.User{Email: "first@x.io", Name: "first"}
		second := &models.User{Email: "second@x.io", Name: "second"}
		require.NoError(t, s.DB.Create(first).Error)
		require.NoError(t, s.DB.Create(second).Error)
		change := func(id uint, by *models.User, spec AgentSpec) error {
			spec.Admin = &AdminActor{UserID: by.ID, RequestID: "req-" + by.Name}
			_, err := s.UpdateApp(id, "bot", "", first.ID, nil, nil, nil, nil, nil, nil, WithAgent(spec))
			return err
		}
		const loaded, ownWrite = "after the App is loaded", "during its own write"
		var during func()
		var at string
		meanwhile := func(here bool) {
			if here && during != nil {
				f := during
				during = nil
				f()
			}
		}
		require.NoError(t, s.DB.Callback().Query().After("gorm:after_query").Register("test:loaded", func(tx *gorm.DB) {
			_, app := tx.Statement.Dest.(*models.App)
			meanwhile(app && at == loaded)
		}))
		require.NoError(t, s.DB.Callback().Update().Before("gorm:begin_transaction").Register("test:during", func(tx *gorm.DB) {
			_, saved := tx.Statement.Dest.(*models.App)
			require.False(t, saved && at == loaded && during != nil, "the other change comes before the App's save")
			fields, _ := tx.Statement.Dest.(map[string]any)
			_, own := fields["may_assert_subject"]
			meanwhile(own && at == ownWrite)
		}))
		for _, at = range []string{loaded, ownWrite} {
			t.Run(at, func(t *testing.T) {
				app, err := s.CreateApp("bot", "", first.ID, nil, nil, nil, nil, nil, nil, WithAgent(AgentSpec{}))
				require.NoError(t, err)
				trail.recs = nil
				during = func() { require.NoError(t, change(app.ID, second, AgentSpec{AssertSubjectPattern: &pattern})) }
				require.NoError(t, change(app.ID, first, AgentSpec{MayAssertSubject: &yes}))
				require.Nil(t, during, "the other change came in between")

				var a models.App
				require.NoError(t, s.DB.First(&a, app.ID).Error)
				assert.True(t, a.MayAssertSubject)
				assert.Equal(t, pattern, a.AssertSubjectPattern)
				require.Len(t, trail.recs, 2)
				for i, want := range []struct{ name, diff string }{
					{"second", `{"assert_subject_pattern":{"old":"","new":"*@acme.com"}}`},
					{"first", `{"may_assert_subject":{"old":false,"new":true}}`},
				} {
					assert.Equal(t, want.name+"@x.io", trail.recs[i].UserEmail)
					assert.Equal(t, "req-"+want.name, trail.recs[i].RequestID)
					assert.JSONEq(t, want.diff, string(trail.recs[i].Diff))
				}
			})
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "apps.db")+"?_busy_timeout=10000"), &gorm.Config{})
		require.NoError(t, err)
		t.Cleanup(func() {
			if sqlDB, err := db.DB(); err == nil {
				sqlDB.Close()
			}
		})
		require.NoError(t, models.InitModels(db))
		run(t, NewService(db))
	})
	t.Run("postgres", func(t *testing.T) { run(t, setupIsolatedPostgresService(t)) })
}
