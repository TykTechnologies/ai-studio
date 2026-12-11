package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The post_auth context names the App's owner as its user, as AI Studio
// does, so a plugin scoped by user (advanced-llm-cache's user_id namespace)
// works on the edge (TAS-94 D4): Apps of different owners get different
// users. Without the authenticated App in the request context, or with
// another App there, the user is 0, which such a plugin treats as no user
// (and the cache does not cache).
func TestPostAuthHook_UserIsTheAppOwner(t *testing.T) {
	run := func(appID uint, app any) uint {
		chain := &contextChain{}
		llms := &hookLLMLookup{gateway: slugGateway{llm: &database.LLM{Slug: "m", Vendor: "openai"}}}
		hook := createPostAuthHook(&services.ServiceContainer{}, chain, llms)
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/m/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
		ctx := context.WithValue(r.Context(), "request_id", "req-1")
		if app != nil {
			ctx = context.WithValue(ctx, "app", app)
		}
		require.False(t, hook(httptest.NewRecorder(), r.WithContext(ctx), appID))
		require.NotNil(t, chain.ctx)
		assert.Equal(t, appID, chain.ctx.AppID)
		return chain.ctx.UserID
	}

	alice := run(3, &models.App{ID: 3, UserID: 11})
	bob := run(4, &models.App{ID: 4, UserID: 12})
	assert.Equal(t, uint(11), alice)
	assert.Equal(t, uint(12), bob)
	assert.NotEqual(t, alice, bob, "Apps of different owners are different users")

	assert.Zero(t, run(3, nil), "no App in the context")
	assert.Zero(t, run(3, &models.App{ID: 4, UserID: 12}), "another App in the context")
	assert.Zero(t, run(3, "not an app"), "a value of another type")
	assert.Zero(t, run(3, (*models.App)(nil)), "a nil App")
}
