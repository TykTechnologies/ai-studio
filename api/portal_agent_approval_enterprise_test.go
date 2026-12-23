//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Agents registered in the portal without a token client, through the real
// projects service and the approval routes (znqr.275): the approvals list
// shows them, approving answers the SPIFFE ID's binding (null for a
// generated key) and makes them live, rejecting deletes a standalone agent
// and revokes a project's.
func TestPortalAgentApproval_WithoutTokenClient(t *testing.T) {
	f := setupRBACFixture(t)
	w := f.do("POST", "/api/v1/projects", map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"name": "Bots", "budget_code": "BOT-1"}}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	projectID := uintFromString(t, created.Data.ID)
	w = f.do("PUT", "/api/v1/projects/"+created.Data.ID+"/roles", map[string]interface{}{
		"data": []map[string]interface{}{{"user_id": f.viewer.ID, "role": "lead"}}}, f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	listed := func(name string) bool {
		w := f.do("GET", "/api/v1/apps?all=true&token_approval=pending", nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data []struct {
				Attributes struct {
					Name     string `json:"name"`
					Awaiting bool   `json:"awaiting_portal_approval"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		for _, a := range body.Data {
			if a.Attributes.Name == name {
				assert.True(t, a.Attributes.Awaiting, name)
				return true
			}
		}
		return false
	}

	for _, tc := range []struct {
		name   string
		spiffe bool
		member bool
	}{
		{"standalone, SPIFFE", true, false},
		{"member, SPIFFE", true, true},
		{"member, key", false, true},
	} {
		for _, verb := range []string{"approve", "reject"} {
			t.Run(tc.name+": "+verb, func(t *testing.T) {
				name := tc.name + ": " + verb
				id := fmt.Sprintf("spiffe://example.org/%s/%t", verb, tc.member)
				body := keyAgent(name)
				if tc.spiffe {
					body = spiffeAgent(name, id, nil)
				}
				if tc.member {
					body["project_id"] = projectID
				}
				w := f.do("POST", "/common/agent-identities", body, f.viewer)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				var reg PortalAgentRegisteredBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
				assert.Equal(t, !tc.spiffe, reg.Key != nil)
				require.True(t, listed(name))
				appID := reg.Data.ID

				w = f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/%s", appID, verb), nil, f.owner)
				app, err := f.api.service.GetAppByID(appID)
				if verb == "reject" {
					require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
					if !tc.member {
						assert.Error(t, err, "deleted")
						return
					}
					require.NoError(t, err)
					assert.Equal(t, models.AgentStatusRevoked, app.AgentStatus)
					assert.False(t, app.Credential.Active)
				} else {
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					require.NoError(t, err)
					assert.True(t, app.IsActive)
					assert.True(t, app.Credential.Active)
					assert.Equal(t, models.AgentStatusActive, app.AgentStatus)
					var got struct {
						Data *models.AppTokenBinding `json:"data"`
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
					if tc.spiffe {
						require.NotNil(t, got.Data)
						assert.Equal(t, id, got.Data.ClientID)
						assert.Equal(t, models.TokenBindingApproved, got.Data.ApprovalStatus)
					} else {
						assert.Nil(t, got.Data)
					}
				}
				assert.False(t, services.IsPortalAgentRegistered(app))
				assert.False(t, listed(name))
				w = f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/%s", appID, verb), nil, f.owner)
				assert.Equal(t, http.StatusConflict, w.Code, "decided already: %s", w.Body.String())
			})
		}
	}
}
