package analytics

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func projectStampDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	return db
}

func newStampProject(t *testing.T, db *gorm.DB, code string) *models.Project {
	t.Helper()
	p := &models.Project{Name: code, BudgetCode: code}
	require.NoError(t, db.Create(p).Error)
	return p
}

// Proxy and edge records take their App's project and its budget code;
// records that name a project (async batches, chat sessions) keep it and get
// its code; unpinned Apps and chat without a project stay unattributed.
func TestTeamStamper_Projects(t *testing.T) {
	db := projectStampDB(t)
	p1 := newStampProject(t, db, "APL-1001")
	p2 := newStampProject(t, db, "APL-2002")
	user := &models.User{Email: "p@x.io"}
	require.NoError(t, db.Create(user).Error)
	team := uint(7)
	member := &models.App{Name: "member", UserID: user.ID, ProjectID: &p1.ID, ManagedByProject: true}
	pinned := &models.App{Name: "pinned", UserID: user.ID, ProjectID: &p2.ID, TeamID: &team}
	plain := &models.App{Name: "plain", UserID: user.ID}
	for _, a := range []*models.App{member, pinned, plain} {
		require.NoError(t, db.Create(a).Error)
	}

	st := newTeamStamper(db)
	memberRec := &models.LLMChatRecord{AppID: member.ID, UserID: user.ID}
	pinnedRec := &models.LLMChatRecord{AppID: pinned.ID, UserID: user.ID, TeamID: &team}
	plainRec := &models.LLMChatRecord{AppID: plain.ID, UserID: user.ID}
	// An async batch created while the App was charged to p2.
	batchRec := &models.LLMChatRecord{AppID: member.ID, ProjectID: &p2.ID}
	chatRec := &models.LLMChatRecord{UserID: user.ID, ProjectID: &p1.ID}
	chatNone := &models.LLMChatRecord{UserID: user.ID}
	st.stampBatch([]*models.LLMChatRecord{memberRec, pinnedRec, plainRec, batchRec, chatRec, chatNone})

	require.NotNil(t, memberRec.ProjectID)
	assert.Equal(t, p1.ID, *memberRec.ProjectID)
	assert.Equal(t, "APL-1001", memberRec.BudgetCode)
	require.NotNil(t, pinnedRec.ProjectID, "a record with a team still gets its project")
	assert.Equal(t, p2.ID, *pinnedRec.ProjectID)
	assert.Equal(t, "APL-2002", pinnedRec.BudgetCode)
	assert.Nil(t, plainRec.ProjectID)
	assert.Empty(t, plainRec.BudgetCode)
	require.NotNil(t, batchRec.ProjectID)
	assert.Equal(t, p2.ID, *batchRec.ProjectID, "a stamped project is kept")
	assert.Equal(t, "APL-2002", batchRec.BudgetCode)
	assert.Equal(t, "APL-1001", chatRec.BudgetCode)
	assert.Nil(t, chatNone.ProjectID)
	assert.NotSame(t, memberRec.ProjectID, member.ProjectID)

	logs := []*models.ProxyLog{{AppID: member.ID}, {AppID: plain.ID}, {AppID: pinned.ID, ProjectID: &p1.ID}}
	st.stampLogs(logs)
	require.NotNil(t, logs[0].ProjectID)
	assert.Equal(t, p1.ID, *logs[0].ProjectID)
	assert.Nil(t, logs[1].ProjectID)
	assert.Equal(t, p1.ID, *logs[2].ProjectID, "a stamped log keeps its project")

	// Deleted Apps and projects keep charging late records to their code.
	require.NoError(t, db.Delete(member).Error)
	require.NoError(t, db.Delete(p1).Error)
	late := &models.LLMChatRecord{AppID: member.ID}
	newTeamStamper(db).stamp(late)
	require.NotNil(t, late.ProjectID)
	assert.Equal(t, "APL-1001", late.BudgetCode)
}

// A record keeps the budget code it was written with; a renamed code and a
// re-pinned App apply to records stamped after the cache entry expires.
func TestTeamStamper_ProjectChangesApplyAfterTTL(t *testing.T) {
	db := projectStampDB(t)
	p1 := newStampProject(t, db, "OLD-CODE")
	p2 := newStampProject(t, db, "OTHER")
	app := &models.App{Name: "a", ProjectID: &p1.ID}
	require.NoError(t, db.Create(app).Error)

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	st := newTeamStamper(db)
	st.now = func() time.Time { return now }

	first := &models.LLMChatRecord{AppID: app.ID}
	st.stamp(first)
	require.NoError(t, db.Create(first).Error)

	require.NoError(t, db.Model(p1).Update("budget_code", "NEW-CODE").Error)
	require.NoError(t, models.SetAppProject(db, app.ID, &p2.ID))

	within := &models.LLMChatRecord{AppID: app.ID}
	st.stamp(within)
	assert.Equal(t, p1.ID, *within.ProjectID, "within the cache window")
	assert.Equal(t, "OLD-CODE", within.BudgetCode)

	now = now.Add(teamStampTTL)
	after := &models.LLMChatRecord{AppID: app.ID}
	st.stamp(after)
	assert.Equal(t, p2.ID, *after.ProjectID, "the re-pin applies after the window")
	assert.Equal(t, "OTHER", after.BudgetCode)
	renamed := &models.LLMChatRecord{ProjectID: &p1.ID}
	st.stamp(renamed)
	assert.Equal(t, "NEW-CODE", renamed.BudgetCode)

	var stored models.LLMChatRecord
	require.NoError(t, db.First(&stored, first.ID).Error)
	assert.Equal(t, "OLD-CODE", stored.BudgetCode, "history is never rewritten")
	assert.Equal(t, p1.ID, *stored.ProjectID)
}

// A batch costs a fixed number of lookups however many Apps and projects it
// names, and a warm cache none.
func TestTeamStamper_ProjectLookupsAreBatched(t *testing.T) {
	db := projectStampDB(t)
	var records []*models.LLMChatRecord
	for i := 0; i < 20; i++ {
		p := newStampProject(t, db, "B-"+string(rune('A'+i)))
		app := &models.App{Name: p.BudgetCode, ProjectID: &p.ID}
		require.NoError(t, db.Create(app).Error)
		records = append(records, &models.LLMChatRecord{AppID: app.ID}, &models.LLMChatRecord{ProjectID: &p.ID})
	}
	st := newTeamStamper(db)
	queries := countQueries(t, db)
	st.stampBatch(records)
	assert.LessOrEqual(t, atomic.LoadInt64(queries), int64(2), "one query for Apps, one for projects")
	for _, r := range records {
		require.NotNil(t, r.ProjectID)
		assert.NotEmpty(t, r.BudgetCode)
	}
	before := atomic.LoadInt64(queries)
	again := []*models.LLMChatRecord{{AppID: records[0].AppID}, {ProjectID: records[1].ProjectID}}
	st.stampBatch(again)
	assert.Equal(t, before, atomic.LoadInt64(queries))
	assert.NotEmpty(t, again[0].BudgetCode)
}

// Spend charged to projects plus unattributed spend is the total for any
// range: every record counts against at most one project.
func TestProjectSpendReconciles(t *testing.T) {
	db := projectStampDB(t)
	p1 := newStampProject(t, db, "R-1")
	p2 := newStampProject(t, db, "R-2")
	apps := []*models.App{{Name: "m1", ProjectID: &p1.ID}, {Name: "m2", ProjectID: &p2.ID}, {Name: "plain"}}
	for _, a := range apps {
		require.NoError(t, db.Create(a).Error)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var records []*models.LLMChatRecord
	for i := 0; i < 30; i++ {
		records = append(records, &models.LLMChatRecord{
			AppID: apps[i%3].ID, Cost: float64(100 * (i + 1)), TimeStamp: base.Add(time.Duration(i) * time.Hour),
		})
	}
	records = append(records, &models.LLMChatRecord{ProjectID: &p1.ID, Cost: 50, TimeStamp: base.Add(time.Hour)}) // chat
	newTeamStamper(db).stampBatch(records)
	require.NoError(t, db.CreateInBatches(records, 100).Error)

	start, end := base.Add(3*time.Hour), base.Add(25*time.Hour)
	sum := func(where string, args ...any) float64 {
		var v float64
		q := db.Model(&models.LLMChatRecord{}).Where("time_stamp >= ? AND time_stamp < ?", start, end)
		if where != "" {
			q = q.Where(where, args...)
		}
		require.NoError(t, q.Select("COALESCE(SUM(cost), 0)").Scan(&v).Error)
		return v
	}
	total := sum("")
	byProject := sum("project_id = ?", p1.ID) + sum("project_id = ?", p2.ID)
	unattributed := sum("project_id IS NULL")
	assert.Greater(t, byProject, 0.0)
	assert.Greater(t, unattributed, 0.0)
	assert.Equal(t, total, byProject+unattributed)
}
