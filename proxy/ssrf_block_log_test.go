package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gosimple/slug"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// The SSRF block is logged through the logger package, so it reaches a host
// that installs its logger with logger.Use, as the microgateway does (TAS-68).
// No t.Parallel: the test swaps the logger package's logger.
func TestUpstreamSSRFBlockIsLoggedThroughInstalledLogger(t *testing.T) {
	netguardtest.BlockInternal(t)
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedHosts, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")

	logged := &lockedBuffer{}
	prevLog := logger.Log.Logger()
	logger.Use(zerolog.New(logged).Level(zerolog.InfoLevel))
	t.Cleanup(func() { logger.Use(prevLog) })

	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	service := services.NewService(db)
	budgetService := budget.NewService(db, services.NewTestNotificationService(db))

	cred := &models.Credential{Secret: "ssrf-log-cred", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "SSRF log app", CredentialID: cred.ID}
	require.NoError(t, db.Create(app).Error)
	llm := &models.LLM{Name: "SSRF log LLM", APIKey: "sk-fake", APIEndpoint: "http://127.0.0.1:1", Vendor: models.MOCK_VENDOR, Active: true, DefaultModel: "m"}
	require.NoError(t, db.Create(llm).Error)
	require.NoError(t, app.AddLLM(db, llm))

	p := NewProxy(service, &Config{Port: 8080}, budgetService)
	require.NoError(t, p.loadResources())
	req := httptest.NewRequest("POST", "/llm/rest/"+slug.Make(llm.Name)+"/v1/chat/completions",
		bytes.NewReader([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", cred.Secret)
	req = req.WithContext(context.WithValue(req.Context(), "app", app))
	w := httptest.NewRecorder()
	p.createHandler().ServeHTTP(w, req)
	require.Equal(t, http.StatusBadGateway, w.Code)

	var found map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if msg, _ := m["message"].(string); strings.HasPrefix(msg, "Upstream URL blocked by SSRF policy") {
			found = m
		}
	}
	require.NotNil(t, found, "no SSRF block line in %q", logged.String())
	assert.Equal(t, "error", found["level"])
}
