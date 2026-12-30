package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// What signed-in agents are served before, during and after a rollout, by every
// endpoint that serves a policy. Each asks as a client does, with the ETag of
// its last answer, and with a token from before the rollout.
func TestPolicyRollout_WhatAgentsAreServed(t *testing.T) {
	f := newToolRulesFixture(t)
	doc := func(name string) []byte {
		return fmt.Appendf(nil, `{"schema_version":1,"permissions":{"deny":["shell:%[1]s *"]},"models":{"default":"%[1]s"},
			"tool_rules":{"rules":[{"id":"r","rule":"shell:%[1]s *","outcome":"deny"}]}}`, name)
	}
	_, err := f.packs.Create("eng", "eng", "")
	require.NoError(t, err)
	_, err = f.packs.Publish("eng", doc("one"), f.user.ID)
	require.NoError(t, err)
	agentTypes := []string{models.AgentTypeClaudeCode, models.AgentTypeCodex}
	for _, agentType := range agentTypes {
		f.assignTo(t, agentType, nil, "eng")
	}
	team := models.Group{Name: "Platform"}
	require.NoError(t, f.db.Create(&team).Error)

	other := models.NewUser()
	other.Email, other.Name, other.Password, other.EmailVerified = "other@example.com", "Other", "hash", true
	require.NoError(t, other.Create(f.db))
	app, err := services.NewService(f.db).CreateApp("other", "", other.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).Update("active", true).Error)
	require.NoError(t, f.db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", f.user.ID, team.ID).Error)

	type person struct {
		name   string
		tokens map[string]string // by agent type
		etags  map[string]string // by path
	}
	signedIn := func(name string, userID, appID uint) *person {
		p := &person{name, map[string]string{}, map[string]string{}}
		for _, agentType := range agentTypes {
			_, token, err := services.NewAccessTokenService(f.db).CreateAccessToken(services.CreateAccessTokenArgs{
				ClientID: models.SignInClientID(agentType), UserID: userID, Scope: models.SignInScope, ExpiresIn: time.Hour, AppID: &appID,
				SignIn: models.SignInBinding{AgentType: agentType},
			})
			require.NoError(t, err)
			p.tokens[agentType] = token
		}
		return p
	}
	member, outsider := signedIn("in the team", f.user.ID, f.appID), signedIn("outside", other.ID, app.ID)

	// serves checks that p gets the policy called name, and with changed that a
	// client that has the previous one is not told to keep it.
	serves := func(step string, p *person, name string, changed bool) {
		t.Helper()
		for _, e := range []struct{ agentType, path string }{
			{models.AgentTypeClaudeCode, managedSettingsPath},
			{models.AgentTypeClaudeCode, policyHelperPath},
			{models.AgentTypeCodex, codexBundlePath},
			{models.AgentTypeCodex, rulesBundlePath},
		} {
			what := fmt.Sprintf("%s: %s, %s", step, p.name, e.path)
			w := f.get(e.path, p.tokens[e.agentType], p.etags[e.path])
			// The signed rules say when they were issued, so they may change
			// without another version.
			if !changed && w.Code == http.StatusNotModified {
				w = f.get(e.path, p.tokens[e.agentType], "")
			} else if !changed && p.etags[e.path] != "" {
				assert.Equal(t, rulesBundlePath, e.path, what)
			}
			require.Equal(t, http.StatusOK, w.Code, what)
			body := w.Body.String()
			if e.path == rulesBundlePath {
				b := f.bundle(t, w)
				require.Len(t, b.Rules, 1, what)
				body = b.Rules[0].Rule
			}
			for _, n := range []string{"one", "two", "three"} {
				assert.Equal(t, n == name, strings.Contains(body, n), "%s: %s in %s", what, n, body)
			}
			p.etags[e.path] = w.Header().Get("ETag")
		}
	}
	serves("before", member, "one", false)
	serves("before", outsider, "one", false)

	r, err := f.packs.StartRollout("eng", doc("two"), []uint{team.ID}, f.user.ID, agentTypes...)
	require.NoError(t, err)
	serves("started", member, "two", true)
	serves("started", outsider, "one", false)

	_, _, err = f.packs.CancelRollout("eng", r.ID, f.user.ID)
	require.NoError(t, err)
	serves("cancelled", member, "one", true)
	serves("cancelled", outsider, "one", false)

	r, err = f.packs.StartRollout("eng", doc("three"), []uint{team.ID}, f.user.ID, agentTypes...)
	require.NoError(t, err)
	serves("started again", member, "three", true)
	serves("started again", outsider, "one", false)

	_, _, err = f.packs.CompleteRollout("eng", r.ID, f.user.ID, agentTypes...)
	require.NoError(t, err)
	serves("completed", member, "three", false)
	serves("completed", outsider, "three", true)

	_, err = f.packs.StartRollout("eng", doc("two"), []uint{team.ID}, f.user.ID, agentTypes...)
	require.NoError(t, err)
	serves("started a third time", member, "two", true)
	_, _, err = f.packs.Rollback("eng", "1", f.user.ID, agentTypes...)
	require.NoError(t, err)
	serves("rolled back", member, "one", true)
	serves("rolled back", outsider, "one", true)
}
