package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/mdmpack"
)

// fakeMDMPacks stands in for the Enterprise builders.
type fakeMDMPacks struct {
	got []mdmpack.Input
	err error
}

func (f *fakeMDMPacks) Build(in mdmpack.Input) (*mdmpack.Pack, error) {
	f.got = append(f.got, in)
	if f.err != nil {
		return nil, f.err
	}
	return &mdmpack.Pack{Name: "eng-1.zip", Content: []byte("PK")}, nil
}

func TestPolicyMDMPackAPI(t *testing.T) {
	fake := &fakeMDMPacks{}
	previous := mdmpack.RegisterEnterpriseFactory(func(mdmpack.Signing) mdmpack.Service { return fake })
	t.Cleanup(func() { mdmpack.RegisterEnterpriseFactory(previous) })
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	packs := services.NewPolicyPackService(db)
	_, err := packs.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = packs.Publish("eng", []byte(`{"schema_version":1,"permissions":{"deny":["shell:rm *"]}}`), 1)
	require.NoError(t, err)

	var change audit.Change
	var reported bool
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		change, reported = audit.ReportedChange(c)
	})
	r.POST("/policy-packs/:id/versions/:version/mdm-pack", f.api.downloadPolicyMDMPack)
	post := func(version, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/policy-packs/eng/versions/"+version+"/mdm-pack", strings.NewReader(body)))
		require.Equal(t, want, w.Code, "%s: %s", body, w.Body.String())
		require.Equal(t, want == http.StatusOK, reported, body)
		return w
	}

	w := post("1", `{"agent_type":"codex","platform":"linux","delivery":"machine","confirmed_agent_types":["codex"]}`, http.StatusOK)
	assert.Equal(t, "PK", w.Body.String())
	assert.Equal(t, "application/zip", w.Header().Get("Content-Type"))
	assert.Equal(t, `attachment; filename="eng-1.zip"`, w.Header().Get("Content-Disposition"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, audit.Change{Confirmed: []string{"codex"}}, change)
	require.Len(t, fake.got, 1)
	assert.Equal(t, mdmpack.Linux, fake.got[0].Platform)
	assert.EqualValues(t, "machine", fake.got[0].Delivery)

	post("1", `{"agent_type":"codex","platform":"beos"}`, http.StatusBadRequest)
	post("1", `not JSON`, http.StatusBadRequest)
	post("2", `{"agent_type":"codex","platform":"linux"}`, http.StatusNotFound)
	missing := apitest.PerformAuthRequest(f.router, "POST", "/api/v1/policy-packs/eng/versions/1/mdm-pack",
		map[string]any{"agent_type": "codex", "platform": "linux", "project_id": 99999}, f.admin.APIKey)
	assert.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
	assert.Len(t, fake.got, 1, "nothing was built")

	fake.err = mdmpack.ErrSigning
	assert.Contains(t, post("1", `{"agent_type":"codex","platform":"macos","delivery":"machine"}`, http.StatusInternalServerError).Body.String(), "MDM_SIGNING_CERT_PATH")
	fake.err = nil

	for _, platform := range []string{"linux", "macos", "windows"} {
		post("1", `{"agent_type":"opencode","platform":"`+platform+`","delivery":"machine"}`, http.StatusOK)
		got := fake.got[len(fake.got)-1]
		assert.Equal(t, []string{"opencode", platform}, []string{got.AgentType, string(got.Platform)})
	}
	assert.Contains(t, post("1", `{"agent_type":"opencode","platform":"linux","delivery":"served"}`, http.StatusBadRequest).Body.String(), "does not send opencode its settings")

	if !config.IsEnterprise() {
		return // only the Enterprise Edition publishes locked policies
	}
	_, err = packs.Publish("eng", []byte(`{"schema_version":1,"sandbox":{"mode":"workspace_write","enforcement":"lock"}}`), 1)
	require.NoError(t, err)
	built := len(fake.got)
	var out PolicyConfirmationResponse
	require.NoError(t, json.Unmarshal(post("2", `{"agent_type":"codex","platform":"linux","delivery":"machine"}`, http.StatusConflict).Body.Bytes(), &out))
	require.Len(t, out.NeedsConfirmation, 1)
	assert.Equal(t, "codex", out.NeedsConfirmation[0].AgentType)
	assert.Len(t, fake.got, built, "nothing was built")
	post("2", `{"agent_type":"codex","platform":"linux","delivery":"machine","confirmed_agent_types":["codex"]}`, http.StatusOK)
}
