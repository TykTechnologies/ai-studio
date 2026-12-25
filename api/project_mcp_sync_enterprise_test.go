//go:build enterprise
// +build enterprise

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// limitedSyncs records the App and the limit of every sync, and how many keys
// of member Apps were on at the first.
type limitedSyncs struct {
	tykmcp.Service
	db     *gorm.DB
	apps   []uint
	limits map[time.Time]bool
	on     int64
}

func (l *limitedSyncs) SyncAppGrants(ctx context.Context, appID uint) error {
	if len(l.apps) == 0 {
		if err := l.db.Model(&models.Credential{}).Where("active = ? AND id IN (?)", true,
			l.db.Model(&models.App{}).Select("credential_id").Where("managed_by_project = ?", true)).Count(&l.on).Error; err != nil {
			return err
		}
	}
	limit, _ := ctx.Deadline()
	l.apps, l.limits[limit] = append(l.apps, appID), true
	return nil
}

// The real projects service passes the request's context on to every member
// App it changes, so one request asks Tyk once, after all of them.
func TestProjectChanges_WaitForTykOnce(t *testing.T) {
	f := newProjectAPIFixture(t)
	svc, db, ctx := f.api.service, f.api.service.DB, context.Background()
	llm := &models.LLM{Name: "once-llm", Vendor: models.OPENAI, PrivacyScore: 10, Active: true}
	require.NoError(t, db.Create(llm).Error)
	user := func(name string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"-once@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	project := func(name, code string) (string, uint) {
		status, p := f.create(t, f.owner, map[string]interface{}{"name": name, "budget_code": code, "workspace_id": f.w1})
		require.Equal(t, http.StatusCreated, status)
		return "/api/v1/projects/" + p.Data.ID, uintFromString(t, p.Data.ID)
	}
	join := func(projectID uint, u *models.User) uint {
		app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: projectID, OwnerID: u.ID, Name: "member"})
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: projectID, UserID: u.ID, Status: models.ProjectMemberActive, AppID: &app.ID, JoinedAt: time.Now()}).Error)
		return app.ID
	}
	mia, olaf := user("mia"), user("olaf")
	apollo, apolloID := project("Apollo", "APL-ONCE")
	_, geminiID := project("Gemini", "GEM-ONCE")
	a, b, c := join(apolloID, mia), join(apolloID, olaf), join(geminiID, mia)

	syncs := &limitedSyncs{Service: svc.TykMCP, db: db}
	svc.TykMCP = syncs
	once := func(what string, apps []uint, on int64, change func()) {
		t.Helper()
		syncs.apps, syncs.limits, syncs.on = nil, map[time.Time]bool{}, 0
		change()
		assert.ElementsMatch(t, apps, syncs.apps, what)
		assert.Len(t, syncs.limits, 1, what)
		assert.Equal(t, on, syncs.on, "%s: keys on at the first sync", what)
	}
	do := func(method, path string, body interface{}) func() {
		return func() {
			w := f.do(method, path, body, f.owner)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	}
	once("assets", []uint{a, b}, 3, do("PUT", apollo+"/assets", map[string]interface{}{"data": []map[string]string{{"type": "llm", "id": idStr(llm.ID)}}}))
	once("archive", []uint{a, b}, 1, do("POST", apollo+"/archive", nil)) // Gemini's stays on
	once("unarchive", []uint{a, b}, 3, do("POST", apollo+"/unarchive", nil))
	once("user disabled", []uint{a, c}, 1, func() {
		_, err := svc.SetUserDisabled(f.owner.ID, mia.ID, true)
		require.NoError(t, err)
	})
}
