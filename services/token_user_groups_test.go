package services_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// tokenGroupsFixture is a linked user of an issuer that maps the claim
// values eng and ops to the teams of those names.
type tokenGroupsFixture struct {
	t      *testing.T
	svc    *services.Service
	issuer *models.TokenIssuer
	user   *models.User
	teams  map[string]uint
	now    int64
}

func newTokenGroupsFixture(t *testing.T) *tokenGroupsFixture {
	svc, issuer, _ := newTokenUserService(t, nil)
	f := &tokenGroupsFixture{t: t, svc: svc, issuer: issuer, teams: map[string]uint{}, now: time.Now().Unix()}
	for _, name := range []string{"eng", "ops"} {
		g := &models.Group{Name: name}
		require.NoError(t, svc.DB.Create(g).Error)
		f.teams[name] = g.ID
	}
	issuer.GroupsClaim, issuer.GroupMapping = "groups", map[string]uint{"eng": f.teams["eng"], "ops": f.teams["ops"]}
	require.NoError(t, svc.DB.Save(issuer).Error)
	f.user = newTokenUser(t, svc, "ivy@example.com")
	f.link(issuer, "00u-ivy")
	return f
}

func (f *tokenGroupsFixture) link(issuer *models.TokenIssuer, subject string) {
	f.t.Helper()
	_, err := f.svc.LinkUserExternalIdentity(f.user.ID, issuer.ID, subject)
	require.NoError(f.t, err)
}

// use resolves a token issued age seconds ago, and returns the status and
// the user's teams but the Default one, as stored.
func (f *tokenGroupsFixture) use(age int64, mod func(*services.TokenUserRequest), groups ...string) (services.TokenUserStatus, []string) {
	f.t.Helper()
	req := services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", Groups: groups, IssuedAt: f.now - age}
	if mod != nil {
		mod(&req)
	}
	res := resolve(f.t, f.svc, req)
	return res.Status, f.stored()
}

func (f *tokenGroupsFixture) stored() []string {
	f.t.Helper()
	var u models.User
	require.NoError(f.t, f.svc.DB.Preload("Groups").First(&u, f.user.ID).Error)
	out := []string{}
	for _, n := range groupNames(&u) {
		if n != models.DefaultGroupName {
			out = append(out, n)
		}
	}
	return out
}

func (f *tokenGroupsFixture) record() *models.UserTokenGroups {
	f.t.Helper()
	rec, err := models.FindUserTokenGroups(f.svc.DB, f.user.ID)
	require.NoError(f.t, err)
	return rec
}

// The newest token's groups count: an older token, still valid, neither
// brings back a removed team nor takes away an added one.
func TestTokenUserGroups_NewestTokenCounts(t *testing.T) {
	f := newTokenGroupsFixture(t)
	st, teams := f.use(300, nil, "eng")
	assert.Equal(t, services.TokenUserResolved, st)
	assert.Equal(t, []string{"eng"}, teams)
	_, teams = f.use(200, nil)
	assert.Empty(t, teams, "removed at the identity provider")
	st, teams = f.use(300, nil, "eng")
	assert.Equal(t, services.TokenUserResolved, st, "an older token is served")
	assert.Empty(t, teams, "and changes nothing")
	_, teams = f.use(100, nil, "ops", "eng")
	assert.ElementsMatch(t, []string{"eng", "ops"}, teams)
	_, teams = f.use(200, nil)
	assert.ElementsMatch(t, []string{"eng", "ops"}, teams)
	assert.Equal(t, f.now-100, f.record().IssuedAt)
}

// A token that would change the groups must say when it was issued.
func TestTokenUserGroups_IssuedAt(t *testing.T) {
	noIAT := func(r *services.TokenUserRequest) { r.IssuedAt = 0 }
	f := newTokenGroupsFixture(t)
	st, teams := f.use(0, noIAT, "eng")
	assert.Equal(t, services.TokenUserTokenRefused, st)
	assert.Empty(t, teams)
	st, _ = f.use(0, noIAT)
	assert.Equal(t, services.TokenUserResolved, st, "no iat, and the groups the user has")

	_, teams = f.use(100, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)
	st, _ = f.use(0, noIAT, "eng")
	assert.Equal(t, services.TokenUserResolved, st)

	leeway := int64(models.DefaultTokenAuthSettings().TokenLeewaySeconds)
	st, teams = f.use(-leeway-60, nil, "ops")
	assert.Equal(t, services.TokenUserTokenRefused, st, "issued in the future")
	assert.Equal(t, []string{"eng"}, teams)
	assert.Equal(t, f.now-100, f.record().IssuedAt, "a future iat is never recorded")
	require.Greater(t, leeway, int64(0))
	st, teams = f.use(-leeway/2, nil, "ops")
	assert.Equal(t, services.TokenUserResolved, st, "within the clock allowance")
	assert.Equal(t, []string{"ops"}, teams)
}

// A token that says nothing about the groups keeps them.
func TestTokenUserGroups_Keep(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(100, nil, "eng")
	st, teams := f.use(10, func(r *services.TokenUserRequest) { r.KeepGroups = true })
	assert.Equal(t, services.TokenUserResolved, st)
	assert.Equal(t, []string{"eng"}, teams)
	_, teams = f.use(10, nil)
	assert.Empty(t, teams, "no claim and no such marker: the default groups, as at SSO login")
}

// Another issuer's token counts as a change, also when its groups map to
// the same teams: its own issue time then decides.
func TestTokenUserGroups_AnotherIssuer(t *testing.T) {
	f := newTokenGroupsFixture(t)
	other := &models.TokenIssuer{Name: "Entra", Slug: "entra", IssuerURL: "https://login.example.com", Audience: "api://ai", Enabled: true,
		GroupsClaim: "groups", GroupMapping: map[string]uint{"o": f.teams["ops"], "e": f.teams["eng"]}}
	require.NoError(t, f.svc.DB.Create(other).Error)
	f.link(other, "ivy-2")
	from := func(r *services.TokenUserRequest) { r.IssuerID, r.Subject = other.ID, "ivy-2" }
	f.use(300, nil, "eng")
	_, teams := f.use(200, from, "o")
	assert.Equal(t, []string{"ops"}, teams)
	assert.Equal(t, other.ID, f.record().IssuerID)
	_, teams = f.use(300, nil, "eng")
	assert.Equal(t, []string{"ops"}, teams, "older")
	_, teams = f.use(100, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)
}

// An SSO login sets the groups between tokens: what it added goes when the
// identity provider removes it, even though the token's groups are those of
// the last token before the login, and a token from before it changes
// nothing.
func TestTokenUserGroups_SSOLoginBetween(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(300, nil, "eng")
	require.NoError(t, f.user.UpdateGroupMemberships(f.svc.DB, idText(f.teams["eng"]), idText(f.teams["ops"])))
	assert.ElementsMatch(t, []string{"eng", "ops"}, f.stored())
	_, teams := f.use(200, nil)
	assert.ElementsMatch(t, []string{"eng", "ops"}, teams, "issued before the login")
	_, teams = f.use(0, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)

	require.NoError(t, f.svc.DeleteUser(f.user))
	assert.Nil(t, f.record(), "the record goes with the user")
}

// A user just created by a delegated token gets the default groups; the
// user's own token decides them, also one issued before.
func TestTokenUserGroups_CreatedByDelegatedToken(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.issuer.JITProvisioning = true
	require.NoError(t, f.svc.DB.Save(f.issuer).Error)
	req := services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-kay", Email: "kay@example.com", KeepGroups: true, IssuedAt: f.now}
	res := resolve(t, f.svc, req)
	require.True(t, res.Created)
	assert.Equal(t, []string{models.DefaultGroupName}, groupNames(res.User))
	req.KeepGroups, req.Groups, req.IssuedAt = false, []string{"eng"}, f.now-60
	assert.Contains(t, groupNames(resolve(t, f.svc, req).User), "eng")
}

func idText(id uint) string { return strconv.FormatUint(uint64(id), 10) }
