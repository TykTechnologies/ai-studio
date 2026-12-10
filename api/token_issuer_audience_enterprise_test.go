//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A token issuer needs an audience unless allow_any_audience waives it
// (TAS-94 H4, E-L1): without one, a token the identity provider minted for
// any other service would be accepted.
func TestTokenIssuerAudienceRequiredUnlessWaived(t *testing.T) {
	f := setupRBACFixture(t)
	const path = "/api/v1/token-auth/issuers"
	issuer := func(slug string, extra map[string]any) map[string]any {
		in := map[string]any{"name": "IdP " + slug, "slug": slug, "issuer_url": "https://" + slug + ".example.com", "enabled": true}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}
	created := func(w interface{ Bytes() []byte }) map[string]any {
		var resp struct{ Data map[string]any }
		require.NoError(t, json.Unmarshal(w.Bytes(), &resp))
		return resp.Data
	}

	for _, aud := range []string{"", "  "} {
		w := f.do("POST", path, issuer("no-aud", map[string]any{"audience": aud}), f.owner)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "audience is required")
	}

	w := f.do("POST", path, issuer("with-aud", map[string]any{"audience": "api://ai-gateway"}), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	withAud := created(w.Body)
	assert.Equal(t, false, withAud["allow_any_audience"])

	w = f.do("POST", path, issuer("any-aud", map[string]any{"allow_any_audience": true}), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	anyAud := created(w.Body)
	assert.Equal(t, true, anyAud["allow_any_audience"])
	assert.Equal(t, "", anyAud["audience"])

	// Clearing the audience of an issuer that has one needs the waiver too.
	w = f.do("PUT", fmt.Sprintf("%s/%v", path, withAud["id"]), issuer("with-aud", nil), f.owner)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "allow_any_audience")
}
