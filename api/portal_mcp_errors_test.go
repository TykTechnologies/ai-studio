package api

import (
	"errors"
	"fmt"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
)

func TestPortalKeyText(t *testing.T) {
	const update, del = "enable_update_key_by_hash", "enable_delete_key_by_hash"
	secrets := []string{"dash.internal", "10.0.0.5", "http", "/api/", "/tyk/", "0rgk3y", "$ENC", "gw-1"}
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"tyk dashboard PUT /api/keys/0rgk3y: 403 Failed (AI Studio can change this key only if " + update + " is true)", []string{update}},
		{"the key still works: tyk dashboard DELETE /api/keys/0rgk3y: 500 Could not delete key (" + del + "); switching it off instead failed: 403 (" + update + ")", []string{"may still work", update + " and " + del}},
		{"the key may still be on at Tyk: tyk dashboard GET /api/keys/***: dial tcp 10.0.0.5:3000: connect: connection refused", []string{"may still work", "could not be reached"}},
		{"tyk dashboard GET /api/keys/***: dial tcp: lookup dash.internal on 10.0.0.5:53: no such host", []string{"could not be reached"}},
		{"node gw-1: tyk gateway DELETE /tyk/keys/***: context deadline exceeded http://gw-1:8080", []string{"could not be reached"}},
		{"AI Studio cannot decrypt the stored id of this key", []string{"may still work", "administrator"}},
		{"Tyk cannot switch the key off while none of the APIs it may use exists there", []string{"may still work", "None of the servers"}},
	} {
		got := portalCredential(models.MCPCredentialResponse{LastError: tc.text}).LastError
		err := portalMCPError(fmt.Errorf("%w: %s", tykmcp.ErrDashboard, tc.text))
		assert.ErrorIs(t, err, tykmcp.ErrDashboard)
		for _, shown := range []string{got, err.Error()} {
			for _, w := range tc.want {
				assert.Contains(t, shown, w)
			}
			for _, s := range secrets {
				assert.NotContains(t, shown, s)
			}
		}
	}
	assert.Empty(t, portalCredential(models.MCPCredentialResponse{}).LastError)
	assert.Equal(t, models.MCPCredentialResponse{Drift: models.MCPDriftError},
		portalCredential(models.MCPCredentialResponse{Drift: models.MCPDriftError, DriftDetail: "detail"}))
	const limits = "Not every server of this app is on the key with its own limit. An administrator can see why."
	for text, want := range map[string]string{
		`Limits: "Weather" has a stricter limit on this key than its own: AI Studio cannot read the policy 0rgk3y on the key.`:                               limits,
		"Limits: a policy could not be made: the key still works, dial tcp 10.0.0.5:3000":                                                                    limits,
		"MCP aggregator: tyk dashboard PUT /api/mcps/x: dial tcp 10.0.0.5:3000 Limits: A server was not added to this key: AI Studio cannot read the policy": "Tyk refused the request or could not be reached. Try again later, or ask an administrator, who can see the details. " + limits,
	} {
		assert.Equal(t, want, portalCredential(models.MCPCredentialResponse{LastError: text}).LastError)
	}

	bundle := portalMCPError(fmt.Errorf("%w: \"Weather\" cannot get its own limit on this key: AI Studio cannot read the policy 0rgk3y on the key", tykmcp.ErrInvalidBundle))
	assert.ErrorIs(t, bundle, tykmcp.ErrInvalidBundle)
	assert.Equal(t, "The servers of this app cannot be on one key with the policies they have now. Ask an administrator to change the policies.", bundle.Error())

	for _, own := range []error{
		fmt.Errorf("%w: credential is suspended; resume it first", tykmcp.ErrInvalidState),
		fmt.Errorf("%w: none of the app's MCP servers on this connection can be in an aggregator", tykmcp.ErrValidation),
		fmt.Errorf("%w: a per_api policy is pinned on one of the app's servers", tykmcp.ErrInvalidBundle),
	} {
		assert.Equal(t, own, portalMCPError(own))
	}
	refused := keyRefused{fmt.Errorf("%w: the Tyk Dashboard refused to create a key: tyk dashboard POST /api/keys: 403 dash.internal", tykmcp.ErrCapabilityUnavailable)}
	for _, err := range []error{refused,
		fmt.Errorf("%w: the Dashboard user may not do this (tyk dashboard POST /api/portal/policies: 403 dash.internal)", tykmcp.ErrCapabilityUnavailable),
		fmt.Errorf("%w: the Tyk Gateway rejected the request: tyk gateway POST /tyk/mcps: 400 dash.internal", tykmcp.ErrValidation),
		fmt.Errorf("%w: dash.internal resolves to 10.0.0.5", tykmcp.ErrURLPolicy), errors.New("dial tcp 10.0.0.5:3000")} {
		for _, s := range secrets {
			assert.NotContains(t, portalMCPError(err).Error(), s)
		}
	}
	assert.ErrorIs(t, portalMCPError(refused), tykmcp.ErrCapabilityUnavailable)
}

type keyRefused struct{ error }

func (e keyRefused) Unwrap() error  { return e.error }
func (keyRefused) KeyRefused() bool { return true }
