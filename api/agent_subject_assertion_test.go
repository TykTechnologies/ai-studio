package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type auditSpy struct {
	audit.Service
	recs []*models.AuditRecord
}

func (s *auditSpy) Record(_ context.Context, r *models.AuditRecord) error {
	s.recs = append(s.recs, r)
	return nil
}

// TAS-120 (znqr.24): a full administrator sets which subjects an agent may
// assert, on every write path; the record of the change has the fields that
// changed and says when any value is allowed.
func TestAgentSubjectAssertion_Admin(t *testing.T) {
	const byExt = "/api/v1/apps/by-external-id/bot"
	api, do := agentGateAPI(t, false)
	trail := &auditSpy{}
	api.service.SetAuditService(trail)
	last := func() (string, map[string]map[string]any) {
		t.Helper()
		require.Len(t, trail.recs, 1)
		rec := trail.recs[0]
		trail.recs = nil
		assert.Equal(t, "Agent subject assertion changed", rec.Action)
		assert.Equal(t, "owner@tyk.io", rec.UserEmail)
		diff := map[string]map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(rec.Diff), &diff))
		return rec.ResourceID, diff
	}

	path, stored := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", nil))
	assert.False(t, stored().MayAssertSubject, "off by default")
	assert.Empty(t, trail.recs)

	w := do(http.MethodPatch, path, map[string]any{"may_assert_subject": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"may_assert_subject":true`)
	_, diff := last()
	assert.Equal(t, map[string]any{"old": false, "new": true}, diff["may_assert_subject"])
	assert.NotContains(t, diff, "assert_subject_pattern", "unchanged")
	assert.Equal(t, "any value", diff["subjects_allowed"]["new"])

	w = do(http.MethodPatch, path, map[string]any{"assert_subject_pattern": " *@acme.com, bob "})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "*@acme.com,bob", stored().AssertSubjectPattern)
	assert.True(t, stored().MayAssertSubject)
	_, diff = last()
	assert.Equal(t, "*@acme.com,bob", diff["assert_subject_pattern"]["new"])
	assert.NotContains(t, diff, "subjects_allowed")

	w = do(http.MethodPatch, path, map[string]any{"agent_type": "coding"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored().MayAssertSubject, "left out: kept")
	assert.Empty(t, trail.recs, "another change is no record")

	for _, bad := range []string{" ", "*", "*@", "a,,b"} {
		w = do(http.MethodPatch, path, map[string]any{"assert_subject_pattern": bad})
		assert.Equal(t, http.StatusBadRequest, w.Code, "%q: %s", bad, w.Body.String())
	}
	// The error is about the field, in words of its own.
	for method, body := range map[string]map[string]any{
		http.MethodPatch: {"assert_subject_pattern": "bob@*"},
		http.MethodPost:  {"name": "namer", "kind": "agent", "user_id": 1, "assert_subject_pattern": "bob@*"},
	} {
		at := path
		if method == http.MethodPost {
			at = "/api/v1/apps"
		}
		w = do(method, at, body)
		assert.Equal(t, http.StatusBadRequest, w.Code, method)
		assert.JSONEq(t, `{"errors":[{"title":"Bad Request","detail":"invalid pattern: \"bob@*\": use an exact value or *@domain",
			"source":{"pointer":"/data/attributes/assert_subject_pattern"}}]}`, w.Body.String(), method)
	}
	assert.Equal(t, "*@acme.com,bob", stored().AssertSubjectPattern)
	w = do(http.MethodPost, "/api/v1/apps", map[string]any{"kind": "app", "may_assert_subject": true})
	assert.Equal(t, http.StatusBadRequest, w.Code, "not an agent")
	assert.Empty(t, trail.recs)

	w = do(http.MethodPatch, path, map[string]any{"may_assert_subject": false, "assert_subject_pattern": ""})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, stored().MayAssertSubject, "taken away")
	assert.Empty(t, stored().AssertSubjectPattern, "cleared")
	_, diff = last()
	assert.Equal(t, map[string]any{"old": true, "new": false}, diff["may_assert_subject"])
	assert.Equal(t, map[string]any{"old": "*@acme.com,bob", "new": ""}, diff["assert_subject_pattern"])

	_, ext := storedAgent(t, api, do(http.MethodPut, byExt, map[string]any{"may_assert_subject": true, "assert_subject_pattern": "bob"}))
	assert.True(t, ext().MayAssertSubject)
	last()
	w = do(http.MethodPut, byExt, map[string]any{"assert_subject_pattern": "eve"})
	require.Less(t, w.Code, 300, w.Body.String())
	assert.Equal(t, "eve", ext().AssertSubjectPattern, "a change by external_id is not taken for a no-op")
	last()
	w = do(http.MethodPut, byExt, map[string]any{"may_assert_subject": false, "assert_subject_pattern": ""})
	require.Less(t, w.Code, 300, w.Body.String())
	assert.False(t, ext().MayAssertSubject)
	assert.Empty(t, ext().AssertSubjectPattern)
	last()
}

// A full administrator may set it on a project's member agent too, and that
// is recorded as any other change is.
func TestAgentSubjectAssertion_MemberAgent(t *testing.T) {
	api, do := agentGateAPI(t, false)
	path, stored := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", nil))
	p := models.Project{Name: "A", BudgetCode: "PROJ-A"}
	require.NoError(t, api.service.DB.Create(&p).Error)
	require.NoError(t, api.service.DB.Exec("UPDATE apps SET managed_by_project = ?, owner_type = ?, project_id = ? WHERE id = ?",
		true, models.AppOwnerProject, p.ID, stored().ID).Error)
	trail := &auditSpy{}
	api.service.SetAuditService(trail)

	w := do(http.MethodPatch, path, map[string]any{"may_assert_subject": true, "assert_subject_pattern": "*@acme.com"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored().ManagedByProject)
	assert.True(t, stored().MayAssertSubject)
	require.Len(t, trail.recs, 1)
	rec := trail.recs[0]
	assert.Equal(t, "Agent subject assertion changed", rec.Action)
	assert.Equal(t, uintStr(stored().ID), rec.ResourceID)
	assert.Equal(t, "owner@tyk.io", rec.UserEmail)
	assert.JSONEq(t, `{"may_assert_subject":{"old":false,"new":true},"assert_subject_pattern":{"old":"","new":"*@acme.com"}}`, string(rec.Diff))
}

// An agent's owner cannot set it: not through the admin API, not when they
// may write the App (a role with apps:write), and not through the portal.
func TestAgentSubjectAssertion_NotTheOwner(t *testing.T) {
	api, _, member := setupAuthzAPI(t)
	agent, err := api.service.CreateApp("bot", "", member.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	stored := func() (a models.App) {
		require.NoError(t, api.service.DB.First(&a, agent.ID).Error)
		return a
	}
	body := map[string]any{"data": map[string]any{"type": "apps", "attributes": map[string]any{"may_assert_subject": true}}}
	w := apitest.PerformAuthRequest(api.router, http.MethodPatch, "/api/v1/apps/"+uintStr(agent.ID), body, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.False(t, stored().MayAssertSubject)

	// A caller the route let in who is no full administrator.
	yes, pattern := true, "*@acme.com"
	check := func(set func(*AppInput), app *models.App) (bool, int) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPatch, "/", nil)
		c.Set("user", member)
		require.False(t, authz.Can(c, authz.FullAdmin))
		in := &AppInput{}
		kind := models.AppKindAgent
		in.Data.Attributes.Kind = &kind
		set(in)
		_, ok := appAgentOption(c, in, app)
		return ok, rec.Code
	}
	cur := stored()
	for name, app := range map[string]*models.App{"update": &cur, "create": nil} {
		ok, code := check(func(in *AppInput) { in.Data.Attributes.MayAssertSubject = &yes }, app)
		assert.False(t, ok, name)
		assert.Equal(t, http.StatusForbidden, code, name)
		ok, code = check(func(in *AppInput) { in.Data.Attributes.AssertSubjectPattern = &pattern }, app)
		assert.False(t, ok, name)
		assert.Equal(t, http.StatusForbidden, code, name)
	}
	cur.MayAssertSubject, cur.AssertSubjectPattern = true, "*@acme.com,bob"
	for _, same := range []string{"*@acme.com,bob", " *@acme.com, bob "} {
		ok, _ := check(func(in *AppInput) {
			in.Data.Attributes.MayAssertSubject, in.Data.Attributes.AssertSubjectPattern = &yes, &same
		}, &cur)
		assert.True(t, ok, "writing back the stored values is no change: %q", same)
	}

	// The portal's create takes no agent field at all.
	w = apitest.PerformAuthRequest(api.router, http.MethodPost, "/common/apps", map[string]any{
		"name": "mine", "description": "d", "data_source_ids": []uint{}, "llm_ids": []uint{}, "tool_ids": []uint{},
		"kind": "agent", "may_assert_subject": true, "assert_subject_pattern": "",
	}, member.APIKey)
	require.Less(t, w.Code, 300, w.Body.String())
	var n int64
	require.NoError(t, api.service.DB.Model(&models.App{}).Where("may_assert_subject = ?", true).Count(&n).Error)
	assert.Zero(t, n)
	require.NoError(t, api.service.DB.Model(&models.App{}).Where("name = ? AND kind = ?", "mine", models.AppKindApp).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// Values written back as stored are no change: they are not saved again, so
// they cannot undo what an administrator changed since; and a change an
// administrator makes between any read of the App and its save is not recorded
// as theirs. (During the save it cannot come: the save holds the App's row.)
func TestAgentSubjectAssertion_WrittenBackIsNoChange(t *testing.T) {
	api, do := agentGateAPI(t, false)
	trail := &auditSpy{}
	api.service.SetAuditService(trail)
	path, stored := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", map[string]any{"may_assert_subject": true, "assert_subject_pattern": "bob"}))
	require.Len(t, trail.recs, 1)
	id := stored().ID

	// The change comes after the read-th time the request loads the App.
	var armed, came bool
	var read, reads int
	set := func(tx *gorm.DB, may bool, pattern string) {
		require.NoError(t, tx.Exec("UPDATE apps SET may_assert_subject = ?, assert_subject_pattern = ? WHERE id = ?", may, pattern, id).Error)
	}
	require.NoError(t, api.service.DB.Callback().Query().After("gorm:after_query").Register("test:loaded", func(tx *gorm.DB) {
		// The save's own read under the row lock selects a few columns only.
		if a, ok := tx.Statement.Dest.(*models.App); !ok || a.ID != id || len(tx.Statement.Selects) > 0 || !armed {
			return
		}
		if reads++; reads == read {
			armed, came = false, true
			set(tx.Session(&gorm.Session{NewDB: true}), false, "eve")
		}
	}))
	require.NoError(t, api.service.DB.Callback().Update().Before("gorm:begin_transaction").Register("test:saved", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*models.App); ok {
			armed = false // no read is left before the save
		}
	}))
	for read = 1; ; read++ {
		set(api.service.DB, true, "bob")
		trail.recs, reads, came, armed = nil, 0, false, true
		w := do(http.MethodPatch, path, map[string]any{"name": "renamed", "may_assert_subject": true, "assert_subject_pattern": "bob"})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.False(t, armed, "the App was saved")
		if !came {
			break
		}
		assert.False(t, stored().MayAssertSubject, "read %d", read)
		assert.Equal(t, "eve", stored().AssertSubjectPattern, "read %d", read)
		assert.Equal(t, "renamed", stored().Name)
		assert.Empty(t, trail.recs, "read %d", read)
	}
	require.Greater(t, read, 2, "the handler and the service each read the App before the save")
}
