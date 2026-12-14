package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The subject and acting agent an auth plugin named go on the proxy log and
// chat record of the request, whichever record function writes them.
func TestRecordStampsTheAuthIdentity(t *testing.T) {
	withHandler(t, &pairHandler{})
	ctx := authidentity.With(context.Background(), &authidentity.Identity{
		IdentityContext: authidentity.IdentityContext{
			AppID:   1,
			Subject: &authidentity.Principal{ID: "alice@example.com", Verification: authidentity.VerificationDeclared},
			Actor:   &authidentity.Principal{ID: "agent-7", Verification: authidentity.VerificationDeclared},
		},
		Method: authidentity.MethodPlugin,
		Claims: map[string]string{authidentity.ClaimActor: "agent-7"},
	})

	log := &models.ProxyLog{AppID: 1, TimeStamp: time.Now()}
	RecordProxyLog(ctx, log)
	assert.Equal(t, "alice@example.com", log.OnBehalfOf)
	assert.Equal(t, "agent-7", log.ActingAgent)
	// The identity context goes on the proxy log too, for the edge pulse.
	require.NotNil(t, log.Identity)
	assert.Equal(t, "alice@example.com", log.Identity.Subject.ID)
	assert.Equal(t, uint(1), log.Identity.AppID)

	log2 := &models.ProxyLog{AppID: 1, TimeStamp: time.Now()}
	rec := &models.LLMChatRecord{AppID: 1}
	RecordExchange(ctx, log2, rec)
	assert.Equal(t, "alice@example.com", log2.OnBehalfOf)
	assert.Equal(t, "alice@example.com", rec.OnBehalfOf)
	assert.Equal(t, "agent-7", rec.ActingAgent)

	rec2 := &models.LLMChatRecord{AppID: 1}
	RecordChatRecord(ctx, rec2)
	assert.Equal(t, "agent-7", rec2.ActingAgent)
}

// Without a plugin-named subject (an app key, no identity at all) nothing is
// stamped, and a value a writer set is kept.
func TestRecordLeavesIdentityAlone(t *testing.T) {
	withHandler(t, &pairHandler{})

	appKey := authidentity.With(context.Background(), &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 1, CredentialType: authidentity.CredentialAppSecret}, Method: authidentity.MethodAppKey})
	log := &models.ProxyLog{AppID: 1}
	RecordProxyLog(appKey, log)
	assert.Empty(t, log.OnBehalfOf)
	assert.Empty(t, log.ActingAgent)

	RecordProxyLog(context.Background(), log)
	assert.Empty(t, log.OnBehalfOf)

	plugin := authidentity.With(context.Background(), &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 1, Subject: &authidentity.Principal{ID: "alice"}}, Method: authidentity.MethodPlugin})
	preset := &models.ProxyLog{AppID: 1, OnBehalfOf: "set-by-writer", Identity: &authidentity.IdentityContext{AppID: 2}}
	RecordProxyLog(plugin, preset)
	assert.Equal(t, "set-by-writer", preset.OnBehalfOf)
	assert.Equal(t, uint(2), preset.Identity.AppID, "a context the writer set is kept")
}
