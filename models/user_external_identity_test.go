package models_test

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A subject resolves to one user per issuer (contract R12); the same
// subject id under another issuer is another person.
func TestUserExternalIdentityUnique_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		link := func(userID, issuerID uint, subject string) error {
			return db.Create(&models.UserExternalIdentity{UserID: userID, IssuerID: issuerID, Subject: subject, Source: models.ExternalIdentityLinkedByAdmin}).Error
		}
		require.NoError(t, link(1, 1, "00u-alice"))
		assert.Error(t, link(2, 1, "00u-alice"), "same issuer and subject, another user")
		assert.Error(t, link(1, 1, "00u-alice"), "same issuer and subject, same user")
		require.NoError(t, link(2, 2, "00u-alice"), "same subject id under another issuer")
		require.NoError(t, link(1, 1, "00u-alice-2"), "a user may hold several subjects")

		got, err := models.FindExternalIdentity(db, 2, "00u-alice")
		require.NoError(t, err)
		assert.Equal(t, uint(2), got.UserID)
		_, err = models.FindExternalIdentity(db, 3, "00u-alice")
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)

		list, err := models.ListUserExternalIdentities(db, 1)
		require.NoError(t, err)
		require.Len(t, list, 2)
		assert.Equal(t, "00u-alice", list[0].Subject)
	})
}

// Deleting an issuer drops its subjects' links, so an issuer created later
// (SQLite may reuse the id) never inherits them.
func TestTokenIssuerDeleteDropsUserLinks(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	a, b := newTestIssuer("idp-a"), newTestIssuer("idp-b")
	require.NoError(t, db.Create(a).Error)
	require.NoError(t, db.Create(b).Error)
	for _, l := range []models.UserExternalIdentity{
		{UserID: 1, IssuerID: a.ID, Subject: "s1", Source: models.ExternalIdentityLinkedByAdmin},
		{UserID: 1, IssuerID: b.ID, Subject: "s1", Source: models.ExternalIdentityLinkedByAdmin},
	} {
		require.NoError(t, db.Create(&l).Error)
	}
	require.NoError(t, db.Delete(&models.TokenIssuer{ID: a.ID}).Error)

	list, err := models.ListUserExternalIdentities(db, 1)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, b.ID, list[0].IssuerID)
}

func TestTokenIssuerUserResolutionValidate(t *testing.T) {
	one, zero := uint(1), uint(0)
	for name, tc := range map[string]struct {
		mod     func(*models.TokenIssuer)
		wantErr string
	}{
		"off by default":  {mod: func(*models.TokenIssuer) {}},
		"jit on":          {mod: func(i *models.TokenIssuer) { i.JITProvisioning = true }},
		"groups claim":    {mod: func(i *models.TokenIssuer) { i.GroupsClaim = "groups" }},
		"mapping":         {mod: func(i *models.TokenIssuer) { i.GroupsClaim = "groups"; i.GroupMapping = map[string]uint{"eng": 1}; i.DefaultGroupID = &one }},
		"default 0 clear": {mod: func(i *models.TokenIssuer) { i.DefaultGroupID = &zero }},
		"mapping without claim": {
			mod:     func(i *models.TokenIssuer) { i.GroupMapping = map[string]uint{"eng": 1} },
			wantErr: "needs a groups claim",
		},
		"default without claim": {
			mod:     func(i *models.TokenIssuer) { i.DefaultGroupID = &one },
			wantErr: "needs a groups claim",
		},
		"blank mapping value": {
			mod:     func(i *models.TokenIssuer) { i.GroupsClaim = "groups"; i.GroupMapping = map[string]uint{" ": 1} },
			wantErr: "must not be blank",
		},
		"padded mapping value": {
			mod:     func(i *models.TokenIssuer) { i.GroupsClaim = "groups"; i.GroupMapping = map[string]uint{" eng": 1} },
			wantErr: "must not be blank or start or end with spaces",
		},
		"mapping to no group": {
			mod:     func(i *models.TokenIssuer) { i.GroupsClaim = "groups"; i.GroupMapping = map[string]uint{"eng": 0} },
			wantErr: "names no group",
		},
	} {
		t.Run(name, func(t *testing.T) {
			i := newTestIssuer("idp")
			tc.mod(i)
			i.ApplyDefaults()
			err := i.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestTokenIssuerUserResolutionDefaults(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	i := newTestIssuer("idp")
	require.NoError(t, db.Create(i).Error)
	var got models.TokenIssuer
	require.NoError(t, db.First(&got, i.ID).Error)
	assert.False(t, got.JITProvisioning, "just-in-time provisioning is off by default")
	assert.Equal(t, "email", got.EmailClaim)
	assert.Equal(t, "name", got.NameClaim)
	assert.Empty(t, got.GroupsClaim)
	assert.False(t, got.ManagesGroups())
	assert.Nil(t, got.TokenUserGroups([]string{"eng"}), "no groups claim: groups are not managed")
}

// The SSO semantics: each mapped value gives its group; with none matched,
// the default group, if set.
func TestTokenUserGroups(t *testing.T) {
	def := uint(9)
	i := &models.TokenIssuer{GroupsClaim: "groups", GroupMapping: map[string]uint{"eng": 2, "ops": 3, "eng-leads": 2}}
	assert.Equal(t, []uint{2, 3}, i.TokenUserGroups([]string{"ops", "eng", "eng-leads", "unknown"}))
	assert.Equal(t, []uint{}, i.TokenUserGroups([]string{"unknown"}), "nothing matched, no default")
	assert.Equal(t, []uint{}, i.TokenUserGroups(nil))
	i.DefaultGroupID = &def
	assert.Equal(t, []uint{9}, i.TokenUserGroups([]string{"unknown"}))
	assert.Equal(t, []uint{9}, i.TokenUserGroups(nil))
	assert.Equal(t, []uint{2}, i.TokenUserGroups([]string{"eng"}), "the default only when nothing matched")
	assert.Equal(t, []uint{2, 3, 9}, i.TokenUserGroupIDs())
}

// An edge computes an issuer's link key from the configuration it is sent
// (TAS-84 znqr.27): the same key the hub computes, blank claims and
// adapter being the defaults; an unresolved URL has none.
func TestTokenIssuerLinkKey(t *testing.T) {
	issuer := &models.TokenIssuer{IssuerURL: "https://idp.example.test"}
	key := issuer.LinkKey()
	assert.NotEmpty(t, key)
	assert.Equal(t, key, models.TokenIssuerLinkKey("https://idp.example.test", "", ""))
	assert.Equal(t, key, models.TokenIssuerLinkKey(" https://idp.example.test ", models.DefaultTokenSubjectClaim, "generic"))
	assert.NotEqual(t, key, models.TokenIssuerLinkKey("https://idp.example.test", "oid", ""))
	assert.NotEqual(t, key, models.TokenIssuerLinkKey("https://idp.example.test", "", "entra"))
	assert.Empty(t, models.TokenIssuerLinkKey("$ENV/", "", ""))
	assert.Empty(t, models.TokenIssuerLinkKey("", "", ""))
}
