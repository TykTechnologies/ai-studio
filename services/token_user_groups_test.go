package services_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
	return newTokenGroupsFixtureOn(t, apitest.SetupTestDB(t))
}

func newTokenGroupsFixtureOn(t *testing.T, db *gorm.DB) *tokenGroupsFixture {
	svc, issuer, _ := newTokenUserServiceOn(t, db, nil)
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

// A newer token with the same groups makes older ones older, though it
// changes nothing itself.
func TestTokenUserGroups_NewerTokenWithTheSameGroups(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(300, nil, "eng")
	f.use(100, nil, "eng")
	assert.Equal(t, f.now-100, f.record().IssuedAt)
	st, teams := f.use(200, nil, "eng", "ops")
	assert.Equal(t, services.TokenUserResolved, st)
	assert.Equal(t, []string{"eng"}, teams)
	f.use(200, nil, "eng")
	f.use(0, func(r *services.TokenUserRequest) { r.IssuedAt = 0 }, "eng")
	assert.Equal(t, f.now-100, f.record().IssuedAt, "never back")
	f.use(-3600, nil, "eng")
	assert.InDelta(t, time.Now().Unix(), f.record().IssuedAt, 5, "never in the future")
}

// znqr.451: the newest token also gives back a team that was removed by hand,
// and still makes older ones older.
func TestTokenUserGroups_NewerTokenRepairs(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(300, nil, "eng")
	require.NoError(t, f.svc.DB.Exec("DELETE FROM user_groups WHERE user_id = ? AND group_id = ?", f.user.ID, f.teams["eng"]).Error)
	_, teams := f.use(100, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)
	assert.Equal(t, f.now-100, f.record().IssuedAt)
	_, teams = f.use(200, nil, "eng", "ops")
	assert.Equal(t, []string{"eng"}, teams)
	require.NoError(t, f.svc.DB.Exec("DELETE FROM user_groups WHERE user_id = ? AND group_id = ?", f.user.ID, f.teams["eng"]).Error)
	_, teams = f.use(150, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)
	assert.Equal(t, f.now-100, f.record().IssuedAt, "never back")
}

// znqr.451: another replica applies a token with other groups while the
// newest one held, whose groups the user had, is resolved: the newer of the
// two counts, also in the user returned.
func TestTokenUserGroups_AnotherTokenMeanwhile(t *testing.T) {
	for name, tc := range map[string]struct {
		age  int64 // of the other token, which has ops
		want string
		at   int64
	}{
		"older": {200, "eng", 100},
		"newer": {50, "ops", 50},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenGroupsFixture(t)
			f.use(300, nil, "eng")
			done := false
			require.NoError(t, f.svc.DB.Callback().Update().Before("gorm:begin_transaction").Register("test:meanwhile", func(tx *gorm.DB) {
				if done || tx.Statement.Table != (models.UserTokenGroups{}).TableName() {
					return
				}
				done = true
				// Written directly: within one replica a lock keeps the two apart.
				rec := *f.record()
				rec.IssuedAt, rec.Groups = f.now-tc.age, []uint{f.teams["ops"]}
				ok, err := models.RecordUserTokenGroups(f.svc.DB, rec)
				assert.NoError(t, err)
				assert.True(t, ok)
				assert.NoError(t, f.svc.DB.Exec("UPDATE user_groups SET group_id = ? WHERE user_id = ? AND group_id = ?", f.teams["ops"], f.user.ID, f.teams["eng"]).Error)
			}))
			res := resolve(t, f.svc, services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", Groups: []string{"eng"}, IssuedAt: f.now - 100})
			assert.True(t, done)
			assert.Equal(t, services.TokenUserResolved, res.Status)
			assert.Equal(t, []string{tc.want}, f.stored())
			assert.ElementsMatch(t, []string{models.DefaultGroupName, tc.want}, groupNames(res.User))
			assert.Equal(t, f.now-tc.at, f.record().IssuedAt)
		})
	}
}

// Resolving a linked user ends with the request's context, at whichever
// statement that happens: every statement has the context, and the record and
// the teams never differ.
func TestTokenUserGroups_ContextEnds(t *testing.T) {
	type requestKey struct{}
	for at := 1; ; at++ {
		require.Less(t, at, 100)
		// On a file: a transaction that ends with its context closes its
		// connection, and a database in memory is gone with that.
		f := newTokenGroupsFixtureOn(t, pgtest.OpenSQLite(t))
		f.use(300, nil, "eng")
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), requestKey{}, true))
		defer cancel()
		on, n := true, 0
		statement := func(tx *gorm.DB) {
			if !on {
				return
			}
			assert.NotNil(t, tx.Statement.Context.Value(requestKey{}), "a statement on %s without the request's context", tx.Statement.Table)
			if n++; n == at {
				cancel()
			}
		}
		cb := f.svc.DB.Callback()
		require.NoError(t, cb.Query().Before("gorm:query").Register("test:ctx", statement))
		require.NoError(t, cb.Create().Before("gorm:create").Register("test:ctx", statement))
		require.NoError(t, cb.Update().Before("gorm:update").Register("test:ctx", statement))
		require.NoError(t, cb.Delete().Before("gorm:delete").Register("test:ctx", statement))
		require.NoError(t, cb.Row().Before("gorm:row").Register("test:ctx", statement))
		require.NoError(t, cb.Raw().Before("gorm:raw").Register("test:ctx", statement))
		res, err := f.svc.ResolveTokenUser(ctx, services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", Groups: []string{"ops"}, IssuedAt: f.now - 100})
		on = false
		want := "eng"
		if f.record().IssuedAt == f.now-100 {
			want = "ops"
		}
		assert.Equal(t, []string{want}, f.stored(), "ended at statement %d", at)
		if n < at { // it was through before
			require.NoError(t, err)
			assert.Equal(t, services.TokenUserResolved, res.Status)
			assert.Equal(t, "ops", want)
			assert.Greater(t, at, 10)
			return
		}
		assert.Error(t, err, "ended at statement %d", at)
	}
}

// A request waits for another one of the same subject no longer than its own
// context allows.
func TestTokenUserGroups_ContextEndsWhileWaiting(t *testing.T) {
	f := newTokenGroupsFixture(t)
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	require.NoError(t, f.svc.DB.Callback().Query().Before("gorm:query").Register("test:hold", func(tx *gorm.DB) {
		if tx.Statement.Table == (models.UserTokenGroups{}).TableName() {
			once.Do(func() { close(reached); <-release })
		}
	}))
	req := services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", Groups: []string{"eng"}, IssuedAt: f.now - 100}
	first := make(chan error, 1)
	go func() {
		_, err := f.svc.ResolveTokenUser(context.Background(), req)
		first <- err
	}()
	<-reached
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := f.svc.ResolveTokenUser(ctx, req)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	close(release)
	require.NoError(t, <-first)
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

// The same when no token had set the groups before the login: a token from
// before it does not bring back a team the login removed.
func TestTokenUserGroups_SSOLoginFirst(t *testing.T) {
	f := newTokenGroupsFixture(t)
	require.Nil(t, f.record())
	require.NoError(t, f.user.UpdateGroupMemberships(f.svc.DB, idText(f.teams["ops"])))
	st, teams := f.use(200, nil, "eng")
	assert.Equal(t, services.TokenUserResolved, st)
	assert.Equal(t, []string{"ops"}, teams, "issued before the login")
	_, teams = f.use(0, nil, "eng")
	assert.Equal(t, []string{"eng"}, teams)
}

// A user another replica just created is not this token's to set up: a
// delegated or an older token leaves the teams a newer one gave.
func TestTokenUserGroups_OtherReplicaCreatedTheUser(t *testing.T) {
	for name, mod := range map[string]func(*services.TokenUserRequest){
		"delegated":   func(r *services.TokenUserRequest) { r.KeepGroups = true },
		"older":       func(r *services.TokenUserRequest) { r.Groups, r.IssuedAt = []string{"ops"}, r.IssuedAt-60 },
		"without iat": func(r *services.TokenUserRequest) { r.Groups, r.IssuedAt = []string{"ops"}, 0 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenGroupsFixture(t)
			f.issuer.JITProvisioning = true
			require.NoError(t, f.svc.DB.Save(f.issuer).Error)
			_, teams := f.use(0, nil, "eng")
			require.Equal(t, []string{"eng"}, teams)
			before := f.record()
			require.NoError(t, f.svc.DB.Where("subject = ?", "00u-ivy").Delete(&models.UserExternalIdentity{}).Error)
			raced := false
			require.NoError(t, f.svc.DB.Callback().Query().After("gorm:query").Register("test:other_replica", func(tx *gorm.DB) {
				if raced || tx.Statement.Table != "user_external_identities" {
					return
				}
				raced = true
				assert.NoError(t, f.svc.DB.Session(&gorm.Session{NewDB: true}).Create(&models.UserExternalIdentity{UserID: f.user.ID, IssuerID: f.issuer.ID,
					Subject: "00u-ivy", Source: models.ExternalIdentityLinkedByJIT, IssuerKey: f.issuer.LinkKey()}).Error)
			}))
			req := services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", Email: f.user.Email, IssuedAt: f.now}
			mod(&req)
			res := resolve(t, f.svc, req)
			require.True(t, raced)
			assert.False(t, res.Created)
			if name == "without iat" { // it cannot change the teams, as for any user who has some
				assert.Equal(t, services.TokenUserTokenRefused, res.Status, res.Reason)
			} else {
				require.Equal(t, services.TokenUserResolved, res.Status, res.Reason)
				assert.Equal(t, f.user.ID, res.User.ID)
			}
			assert.Equal(t, []string{"eng"}, f.stored())
			assert.Equal(t, before, f.record())
		})
	}
}

// The record and the groups are written together, also without a seat limit,
// for which the entitlements service opens no transaction: a record without
// its groups would tell edges that a removed team is gone.
func TestTokenUserGroups_WrittenTogether(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(300, nil, "eng")
	failed := errors.New("disk full")
	require.NoError(t, f.svc.DB.Callback().Delete().Before("gorm:delete").Register("test:fail_groups", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_groups" {
			_ = tx.AddError(failed)
		}
	}))
	t.Cleanup(func() { _ = f.svc.DB.Callback().Delete().Remove("test:fail_groups") })
	_, err := f.svc.ResolveTokenUser(context.Background(), services.TokenUserRequest{IssuerID: f.issuer.ID, Subject: "00u-ivy", IssuedAt: f.now})
	require.ErrorIs(t, err, failed)
	assert.Equal(t, []string{"eng"}, f.stored())
	assert.Equal(t, f.now-300, f.record().IssuedAt)
}

// A newer token that another replica applies while an older one is being
// applied: the older one then changes nothing.
func TestTokenUserGroups_NewerTokenMeanwhile(t *testing.T) {
	f := newTokenGroupsFixture(t)
	f.use(300, nil, "eng")
	var once sync.Once
	require.NoError(t, f.svc.DB.Callback().Create().Before("gorm:create").Register("test:meanwhile", func(tx *gorm.DB) {
		if tx.Statement.Table != (models.UserTokenGroups{}).TableName() {
			return
		}
		once.Do(func() {
			assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE user_token_groups SET issued_at = ? WHERE user_id = ?", f.now-100, f.user.ID).Error)
		})
	}))
	t.Cleanup(func() { _ = f.svc.DB.Callback().Create().Remove("test:meanwhile") })
	st, teams := f.use(200, nil, "ops")
	assert.Equal(t, services.TokenUserResolved, st)
	assert.Equal(t, []string{"eng"}, teams)
	assert.Equal(t, f.now-100, f.record().IssuedAt)
}

// Edges are told when the groups or the token they followed change, and only
// then.
func TestTokenUserGroups_EdgesAreTold(t *testing.T) {
	f := newTokenGroupsFixture(t)
	bus := eventbridge.NewBus()
	f.svc.SystemEvents = services.NewSystemEventEmitter(bus, "test")
	told := make(chan struct{}, 10)
	sub := bus.Subscribe(services.TopicTokenUserLinksChanged, func(eventbridge.Event) { told <- struct{}{} })
	t.Cleanup(func() { bus.Unsubscribe(sub) })
	for _, step := range []struct {
		age    int64
		groups []string
		told   bool
	}{
		{300, []string{"eng"}, true},
		{200, []string{"eng"}, false},
		{400, []string{"ops"}, false},
		{100, nil, true},
	} {
		f.use(step.age, nil, step.groups...)
		select {
		case <-told:
			assert.True(t, step.told, "%v", step)
		case <-time.After(200 * time.Millisecond):
			assert.False(t, step.told, "%v", step)
		}
	}
}

func idText(id uint) string { return strconv.FormatUint(uint64(id), 10) }
