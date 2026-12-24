package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// The response hooks' plugin context carries the request's identity
// context, and none when the request has no identity.
func TestResponsePluginContext_Identity(t *testing.T) {
	uid := uint(118)
	id := appKeyIdentity(&models.App{ID: 9}, &models.Credential{Kind: models.CredentialKindPersonal, UserID: &uid})
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	llm := &models.LLM{ID: 2, Name: "Primary", Vendor: models.OPENAI}
	app := &models.App{ID: 9}

	pc := responsePluginContext("req-1", r.WithContext(WithAuthIdentity(context.Background(), id)), llm, app)
	require.NotNil(t, pc.Identity)
	assert.Equal(t, "118", pc.Identity.Subject.ID)
	assert.Equal(t, authidentity.AssuranceKey, pc.Identity.Assurance())

	assert.Nil(t, responsePluginContext("req-1", r, llm, app).Identity)
}
