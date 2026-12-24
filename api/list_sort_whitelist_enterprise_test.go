//go:build enterprise
// +build enterprise

package api

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/require"
)

// GET /groups and GET /sso-profiles take ?sort= as a listed column (the
// SSO list's profile_type and provider_type included) with an optional
// leading '-'; anything else is a 400 and never reaches ORDER BY.
func TestGroupAndProfileListSortWhitelist(t *testing.T) {
	api, r, db := setupProfileTestService(t)
	r.GET("/api/v1/sso-profiles", api.listProfiles)
	for _, n := range []string{"sorttest-b", "sorttest-a", "sorttest-c"} {
		_, err := api.service.CreateGroup(n, nil, nil, nil, nil)
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.Profile{ProfileID: "id-" + n, Name: n, ActionType: "GenerateOrLoginUserProfile"}).Error)
	}

	checkSortWhitelist(t, api.router, map[string]string{
		"groups":        "/api/v1/groups?all=true&sort=",
		"groups search": "/api/v1/groups?all=true&search=sorttest&sort=",
	})
	checkSortWhitelist(t, r, map[string]string{
		"sso-profiles": "/api/v1/sso-profiles?all=true&sort=",
	}, "profile_id", "-profile_type", "provider_type")
}
