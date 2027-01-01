package services_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// tokenUserAudit keeps the audit records it is given.
type tokenUserAudit struct {
	audit.Service
	mu   sync.Mutex
	recs []*models.AuditRecord
}

func (r *tokenUserAudit) Record(_ context.Context, rec *models.AuditRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return nil
}

func newTokenUserService(t *testing.T, mod func(*models.TokenIssuer)) (*services.Service, *models.TokenIssuer, *tokenUserAudit) {
	t.Helper()
	return newTokenUserServiceOn(t, apitest.SetupTestDB(t), mod)
}

func newTokenUserServiceOn(t *testing.T, db *gorm.DB, mod func(*models.TokenIssuer)) (*services.Service, *models.TokenIssuer, *tokenUserAudit) {
	t.Helper()
	svc := services.NewService(db)
	trail := &tokenUserAudit{}
	svc.SetAuditService(trail)
	issuer := &models.TokenIssuer{Name: "Okta", Slug: "okta", IssuerURL: "https://acme.okta.com", Audience: "api://ai", Enabled: true}
	if mod != nil {
		mod(issuer)
	}
	require.NoError(t, svc.DB.Create(issuer).Error)
	return svc, issuer, trail
}

func newTokenUser(t *testing.T, svc *services.Service, email string) *models.User {
	t.Helper()
	u, err := svc.CreateUser(services.UserDTO{Email: email, Name: email, Password: "a-long-password-1", EmailVerified: true, ShowChat: true})
	require.NoError(t, err)
	return u
}

func resolve(t *testing.T, svc *services.Service, req services.TokenUserRequest) *services.TokenUserResult {
	t.Helper()
	res, err := svc.ResolveTokenUser(context.Background(), req)
	require.NoError(t, err)
	return res
}

func TestResolveTokenUserLinkedSubject(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	alice := newTokenUser(t, svc, "alice@example.com")
	_, err := svc.LinkUserExternalIdentity(alice.ID, issuer.ID, "00u-alice")
	require.NoError(t, err)

	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-alice", Email: "someone-else@example.com"})
	require.Equal(t, services.TokenUserResolved, res.Status)
	assert.Equal(t, alice.ID, res.User.ID)
	assert.False(t, res.Created)
}

// The email never finds a user, and the subject is keyed per issuer.
func TestResolveTokenUserNeverByEmail(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	other := &models.TokenIssuer{Name: "Other", Slug: "other", IssuerURL: "https://other.example.com", Audience: "api://ai", Enabled: true}
	require.NoError(t, svc.DB.Create(other).Error)
	alice := newTokenUser(t, svc, "alice@example.com")
	_, err := svc.LinkUserExternalIdentity(alice.ID, other.ID, "00u-alice")
	require.NoError(t, err)

	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-alice", Email: "alice@example.com"})
	assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
	assert.Nil(t, res.User)
	assert.Contains(t, res.Reason, "just-in-time provisioning is off")
}

func TestResolveTokenUserJIT(t *testing.T) {
	svc, issuer, trail := newTokenUserService(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })

	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-bob", Email: "bob@example.com", Name: "Bob"})
	require.Equal(t, services.TokenUserResolved, res.Status)
	require.True(t, res.Created)
	bob := res.User
	assert.Equal(t, "bob@example.com", bob.Email)
	assert.Equal(t, "Bob", bob.Name)
	assert.Equal(t, models.AuthSourceToken, bob.AuthSource)
	assert.ElementsMatch(t, []string{models.DefaultGroupName}, groupNames(bob))

	links, err := svc.ListUserExternalIdentities(bob.ID)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.Equal(t, models.ExternalIdentityLinkedByJIT, links[0].Source)
	assert.Equal(t, "00u-bob", links[0].Subject)

	require.Len(t, trail.recs, 1, "the provisioning is audited")
	rec := trail.recs[0]
	assert.Equal(t, "User provisioned from a token", rec.Action)
	assert.Equal(t, "user", rec.ResourceType)
	assert.NotContains(t, string(rec.Diff)+rec.URL, "00u-bob", "the subject is not recorded")

	again := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-bob", Email: "bob@example.com"})
	require.Equal(t, services.TokenUserResolved, again.Status)
	assert.Equal(t, bob.ID, again.User.ID)
	assert.False(t, again.Created)
	assert.Len(t, trail.recs, 1)
}

func TestResolveTokenUserJITRefusals(t *testing.T) {
	svc, issuer, trail := newTokenUserService(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })
	newTokenUser(t, svc, "carol@example.com")

	for name, tc := range map[string]struct {
		req    services.TokenUserRequest
		reason string
	}{
		"no email":     {services.TokenUserRequest{Subject: "s1"}, `needs an email in the "email" claim`},
		"bad email":    {services.TokenUserRequest{Subject: "s2", Email: "carol"}, "needs an email"},
		"email exists": {services.TokenUserRequest{Subject: "s3", Email: "Carol@example.com"}, "an administrator links the subject"},
		"no subject":   {services.TokenUserRequest{Subject: "  ", Email: "dan@example.com"}, "names no subject"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.IssuerID = issuer.ID
			res := resolve(t, svc, tc.req)
			assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
			assert.Contains(t, res.Reason, tc.reason)
		})
	}
	var n int64
	svc.DB.Model(&models.User{}).Count(&n)
	assert.EqualValues(t, 1, n, "no user was created")
	assert.Empty(t, trail.recs)
}

func TestResolveTokenUserRefused(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	dave := newTokenUser(t, svc, "dave@example.com")
	_, err := svc.LinkUserExternalIdentity(dave.ID, issuer.ID, "00u-dave")
	require.NoError(t, err)

	_, err = svc.SetUserDisabled(0, dave.ID, true)
	require.NoError(t, err)
	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-dave"})
	assert.Equal(t, services.TokenUserRefused, res.Status)
	assert.Contains(t, res.Reason, "disabled")

	require.NoError(t, svc.DB.Model(issuer).Update("enabled", false).Error)
	res = resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-dave"})
	assert.Equal(t, services.TokenUserRefused, res.Status)

	res = resolve(t, svc, services.TokenUserRequest{IssuerID: 999, Subject: "00u-dave"})
	assert.Equal(t, services.TokenUserRefused, res.Status)
	assert.Equal(t, "unknown issuer", res.Reason)
}

// The groups claim decides the user's teams on every resolution, so a
// changed mapping applies on the next request.
func TestResolveTokenUserGroupMappingAppliesOnNextRequest(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	eng := &models.Group{Name: "Engineering"}
	ops := &models.Group{Name: "Operations"}
	fallback := &models.Group{Name: "Everyone else"}
	for _, g := range []*models.Group{eng, ops, fallback} {
		require.NoError(t, svc.DB.Create(g).Error)
	}
	erin := newTokenUser(t, svc, "erin@example.com")
	_, err := svc.LinkUserExternalIdentity(erin.ID, issuer.ID, "00u-erin")
	require.NoError(t, err)
	req := services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-erin", Groups: []string{"idp-eng", "idp-other"}, IssuedAt: 1000}

	// No groups claim: teams are Studio's to manage.
	require.NoError(t, svc.DB.Model(&models.User{ID: erin.ID}).Association("Groups").Append(ops))
	res := resolve(t, svc, req)
	assert.ElementsMatch(t, []string{models.DefaultGroupName, "Operations"}, groupNames(res.User))

	issuer.GroupsClaim = "groups"
	issuer.GroupMapping = map[string]uint{"idp-eng": eng.ID}
	require.NoError(t, svc.DB.Save(issuer).Error)
	res = resolve(t, svc, req)
	assert.ElementsMatch(t, []string{models.DefaultGroupName, "Engineering"}, groupNames(res.User), "mapped, and Operations is dropped")

	issuer.GroupMapping = map[string]uint{"idp-eng": ops.ID}
	require.NoError(t, svc.DB.Save(issuer).Error)
	res = resolve(t, svc, req)
	assert.ElementsMatch(t, []string{models.DefaultGroupName, "Operations"}, groupNames(res.User), "the changed mapping applies on the next request")

	issuer.DefaultGroupID = &fallback.ID
	require.NoError(t, svc.DB.Save(issuer).Error)
	res = resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-erin", Groups: []string{"idp-unknown"}, IssuedAt: 1001})
	assert.ElementsMatch(t, []string{models.DefaultGroupName, "Everyone else"}, groupNames(res.User), "nothing matched: the default team")

	// A mapped team deleted since is skipped.
	require.NoError(t, svc.DB.Delete(fallback).Error)
	res = resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-erin", IssuedAt: 1002})
	assert.ElementsMatch(t, []string{models.DefaultGroupName}, groupNames(res.User))

	var stored models.User
	require.NoError(t, svc.DB.Preload("Groups").First(&stored, erin.ID).Error)
	assert.ElementsMatch(t, []string{models.DefaultGroupName}, groupNames(&stored), "stored, not only returned")
}

func TestResolveTokenUserJITWithGroups(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	eng := &models.Group{Name: "Engineering"}
	require.NoError(t, svc.DB.Create(eng).Error)
	issuer.JITProvisioning = true
	issuer.GroupsClaim = "groups"
	issuer.GroupMapping = map[string]uint{"idp-eng": eng.ID}
	require.NoError(t, svc.DB.Save(issuer).Error)

	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-fay", Email: "fay@example.com", Groups: []string{"idp-eng"}})
	require.Equal(t, services.TokenUserResolved, res.Status)
	assert.ElementsMatch(t, []string{models.DefaultGroupName, "Engineering"}, groupNames(res.User))
	assert.Equal(t, "fay@example.com", res.User.Name, "no name claim: the email names the user")
}

// Concurrent first requests of one subject create one user.
func TestResolveTokenUserJITConcurrent(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })
	var wg sync.WaitGroup
	ids := make([]uint, 8)
	for n := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.ResolveTokenUser(context.Background(), services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-gus", Email: "gus@example.com"})
			if assert.NoError(t, err) && assert.Equal(t, services.TokenUserResolved, res.Status) {
				ids[n] = res.User.ID
			}
		}()
	}
	wg.Wait()
	for _, id := range ids {
		assert.Equal(t, ids[0], id)
	}
	var n int64
	svc.DB.Model(&models.User{}).Where("email = ?", "gus@example.com").Count(&n)
	assert.EqualValues(t, 1, n)
}

// A database that goes away before the subject is linked leaves no user
// behind: the subject's next token provisions it (k03q).
func TestResolveTokenUserJITInterrupted(t *testing.T) {
	svc, issuer, trail := newTokenUserService(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })
	interrupted, down := false, false
	var sources []string // of the users, as inserted: what events and plugins see
	write := func(db *gorm.DB) {
		if u, ok := db.Statement.Dest.(*models.User); ok && !down && u.ID == 0 {
			sources = append(sources, u.AuthSource)
		}
		if !interrupted && db.Statement.Table == "user_external_identities" {
			interrupted, down = true, true
		}
		if down {
			_ = db.AddError(errors.New("the database went away"))
		}
	}
	require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register("test:down", write))
	require.NoError(t, svc.DB.Callback().Update().Before("gorm:update").Register("test:down", write))
	require.NoError(t, svc.DB.Callback().Delete().Before("gorm:delete").Register("test:down", write))

	req := services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-ivy", Email: "ivy@example.com"}
	_, err := svc.ResolveTokenUser(context.Background(), req)
	require.Error(t, err)
	require.True(t, interrupted)
	down = false
	var n int64
	require.NoError(t, svc.DB.Unscoped().Model(&models.User{}).Where("email = ?", req.Email).Count(&n).Error)
	assert.Zero(t, n, "no user without its link")
	assert.Empty(t, trail.recs)

	res := resolve(t, svc, req)
	require.Equal(t, services.TokenUserResolved, res.Status, res.Reason)
	assert.True(t, res.Created)
	assert.Equal(t, models.AuthSourceToken, res.User.AuthSource)
	assert.Equal(t, []string{models.AuthSourceToken, models.AuthSourceToken}, sources, "not admin first")
	assert.Len(t, trail.recs, 1)
}

// Two replicas provision the same subject at once: the second uses the user
// of the first and leaves none of its own, whether the email or the link
// stops it.
func TestResolveTokenUserJITLostRace_Postgres(t *testing.T) {
	for name, theirs := range map[string]string{"same email": "jo@example.com", "another email": "jo.old@example.com"} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.OpenPostgres(t, 5)
			svc := services.NewService(db)
			issuer := &models.TokenIssuer{Name: "Okta", Slug: "okta", IssuerURL: "https://acme.okta.com", Audience: "api://ai", Enabled: true, JITProvisioning: true}
			require.NoError(t, db.Create(issuer).Error)

			var first *models.User
			raced := false
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:other_replica", func(tx *gorm.DB) {
				if raced || tx.Statement.Table != "users" {
					return
				}
				raced = true
				first = &models.User{Email: theirs, Name: "Jo", AuthSource: models.AuthSourceToken}
				assert.NoError(t, db.Create(first).Error)
				assert.NoError(t, db.Create(&models.UserExternalIdentity{UserID: first.ID, IssuerID: issuer.ID, Subject: "00u-jo",
					Source: models.ExternalIdentityLinkedByJIT, IssuerKey: issuer.LinkKey()}).Error)
			}))
			res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-jo", Email: "jo@example.com"})
			require.True(t, raced)
			require.Equal(t, services.TokenUserResolved, res.Status, res.Reason)
			assert.Equal(t, first.ID, res.User.ID)
			assert.False(t, res.Created)
			var n int64
			require.NoError(t, db.Unscoped().Model(&models.User{}).Where("email LIKE ?", "jo%").Count(&n).Error)
			assert.EqualValues(t, 1, n)
		})
	}
}

// The other replica finishes a moment earlier: after this one found no link
// and before it checks the email.
func TestResolveTokenUserJITLostRaceBeforeEmailCheck(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, func(i *models.TokenIssuer) { i.JITProvisioning = true })
	first := &models.User{Email: "jo@example.com", Name: "Jo", AuthSource: models.AuthSourceToken}
	raced := false
	require.NoError(t, svc.DB.Callback().Query().After("gorm:query").Register("test:other_replica", func(tx *gorm.DB) {
		if raced || tx.Statement.Table != "user_external_identities" {
			return
		}
		raced = true
		db := svc.DB.Session(&gorm.Session{NewDB: true})
		assert.NoError(t, db.Create(first).Error)
		assert.NoError(t, db.Create(&models.UserExternalIdentity{UserID: first.ID, IssuerID: issuer.ID, Subject: "00u-jo",
			Source: models.ExternalIdentityLinkedByJIT, IssuerKey: issuer.LinkKey()}).Error)
	}))
	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-jo", Email: first.Email})
	require.True(t, raced)
	require.Equal(t, services.TokenUserResolved, res.Status, res.Reason)
	assert.Equal(t, first.ID, res.User.ID)
	assert.False(t, res.Created)
}

func TestLinkUserExternalIdentity(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	hal := newTokenUser(t, svc, "hal@example.com")
	ivy := newTokenUser(t, svc, "ivy@example.com")

	link, err := svc.LinkUserExternalIdentity(hal.ID, issuer.ID, " 00u-hal ")
	require.NoError(t, err)
	assert.Equal(t, "00u-hal", link.Subject)
	assert.Equal(t, models.ExternalIdentityLinkedByAdmin, link.Source)

	_, err = svc.LinkUserExternalIdentity(ivy.ID, issuer.ID, "00u-hal")
	assert.ErrorIs(t, err, services.ErrExternalIdentityTaken)
	_, err = svc.LinkUserExternalIdentity(hal.ID, issuer.ID, "00u-hal")
	assert.ErrorIs(t, err, services.ErrExternalIdentityTaken)
	_, err = svc.LinkUserExternalIdentity(hal.ID, issuer.ID, "")
	assert.ErrorContains(t, err, "subject is required")
	_, err = svc.LinkUserExternalIdentity(hal.ID, 999, "00u-x")
	assert.ErrorContains(t, err, "issuer not found")

	robot, err := svc.CreateUser(services.UserDTO{Name: "robot", AccountType: models.AccountTypeService})
	require.NoError(t, err)
	_, err = svc.LinkUserExternalIdentity(robot.ID, issuer.ID, "00u-robot")
	assert.ErrorContains(t, err, "service account")

	require.ErrorIs(t, svc.UnlinkUserExternalIdentity(ivy.ID, link.ID), gorm.ErrRecordNotFound, "another user's link")
	require.NoError(t, svc.UnlinkUserExternalIdentity(hal.ID, link.ID))
	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-hal"})
	assert.Equal(t, services.TokenUserNotProvisioned, res.Status, "unlinked")
}

// Deleting a user drops its links: the subject is unlinked, not resolved
// to the deleted user.
func TestDeleteUserDropsExternalIdentities(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	jo := newTokenUser(t, svc, "jo@example.com")
	_, err := svc.LinkUserExternalIdentity(jo.ID, issuer.ID, "00u-jo")
	require.NoError(t, err)
	require.NoError(t, svc.DeleteUser(jo))

	links, err := svc.ListUserExternalIdentities(jo.ID)
	require.NoError(t, err)
	assert.Empty(t, links)
	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-jo"})
	assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
}

// Deleting a user drops what tyk-ai reported about the user's checkouts. The
// repositories of sessions and their daily totals name no user and stay.
func TestDeleteUserDropsVCSReports(t *testing.T) {
	svc, _, _ := newTokenUserService(t, nil)
	jo, al := newTokenUser(t, svc, "jo@example.com"), newTokenUser(t, svc, "al@example.com")
	at := time.Now().UTC()
	for _, u := range []uint{jo.ID, al.ID} {
		require.NoError(t, svc.DB.Create(&models.VCSReport{AppID: 1, UserID: u, SessionID: "s", Type: "git",
			Repository: "https://github.com/acme/shop", ReceivedAt: at, ExpiresAt: at.Add(time.Hour)}).Error)
	}
	require.NoError(t, svc.DB.Create(&models.WorkUnitRepository{WorkUnitID: 1, RepositoryID: 1, FirstSeenAt: at, LastSeenAt: at}).Error)
	require.NoError(t, svc.DB.Create(&models.RepositoryUsageDaily{Day: at, RepositoryID: 1, Currency: "USD"}).Error)

	require.NoError(t, svc.DeleteUser(jo))
	var left []models.VCSReport
	require.NoError(t, svc.DB.Find(&left).Error)
	require.Len(t, left, 1)
	assert.Equal(t, al.ID, left[0].UserID)
	for _, m := range []any{&models.WorkUnitRepository{}, &models.RepositoryUsageDaily{}} {
		var n int64
		require.NoError(t, svc.DB.Model(m).Count(&n).Error)
		assert.EqualValues(t, 1, n)
	}
}

// Deleting a user ends its vendor users' mappings, so that nobody gets their
// use later, whoever has the email address then.
func TestDeleteUserDropsVendorIdentities(t *testing.T) {
	svc, _, _ := newTokenUserService(t, nil)
	jo, al := newTokenUser(t, svc, "jo@example.com"), newTokenUser(t, svc, "al@example.com")
	for id, u := range map[string]uint{"1": jo.ID, "2": jo.ID, "3": al.ID} {
		require.NoError(t, svc.DB.Create(&models.VendorIdentity{Vendor: "github_copilot", Actor: id, UserID: u}).Error)
	}

	// Both or neither.
	stop := errors.New("stop")
	require.NoError(t, svc.DB.Callback().Delete().Before("gorm:delete").Register("test:stop", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(stop)
		}
	}))
	require.ErrorIs(t, svc.DeleteUser(jo), stop)
	require.NoError(t, svc.DB.Callback().Delete().Remove("test:stop"))
	var left []models.VendorIdentity
	require.NoError(t, svc.DB.Find(&left).Error)
	assert.Len(t, left, 3)

	require.NoError(t, svc.DeleteUser(jo))
	require.NoError(t, svc.DB.Find(&left).Error)
	require.Len(t, left, 1)
	assert.Equal(t, al.ID, left[0].UserID)
}

// A disabled issuer is refused whatever its subject's user (here an
// enabled one).
func TestResolveTokenUserDisabledIssuer(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	erin := newTokenUser(t, svc, "erin@example.com")
	_, err := svc.LinkUserExternalIdentity(erin.ID, issuer.ID, "00u-erin")
	require.NoError(t, err)
	require.Equal(t, services.TokenUserResolved, resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-erin"}).Status)

	require.NoError(t, svc.DB.Model(issuer).Update("enabled", false).Error)
	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-erin"})
	assert.Equal(t, services.TokenUserRefused, res.Status)
	assert.Equal(t, `issuer "okta" is disabled`, res.Reason)
}

// A subject linked to a service account (a link made outside
// LinkUserExternalIdentity, which refuses one) is refused.
func TestResolveTokenUserServiceAccount(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, nil)
	bot := newTokenUser(t, svc, "bot@example.com")
	require.NoError(t, svc.DB.Model(bot).Update("account_type", models.AccountTypeService).Error)
	require.NoError(t, svc.DB.Create(&models.UserExternalIdentity{UserID: bot.ID, IssuerID: issuer.ID, Subject: "00u-bot",
		Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: issuer.LinkKey()}).Error)

	res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-bot"})
	assert.Equal(t, services.TokenUserRefused, res.Status)
	assert.Equal(t, "the subject is linked to a service account", res.Reason)
}

// An edit of the issuer URL (literal or reference as written), the subject
// claim or the adapter drops the links of its subjects in the update: the
// same subject id may now name someone else. Other edits keep them.
func TestIssuerEditDropsUserLinks(t *testing.T) {
	t.Setenv("AI_STUDIO_ENV_REF_ALLOWLIST", "IDP_URL_A,IDP_URL_B")
	t.Setenv("IDP_URL_A", "https://acme.okta.com")
	t.Setenv("IDP_URL_B", "https://acme.okta.com")
	for name, tc := range map[string]struct {
		from string // issuer URL before the edit ("" keeps the default)
		edit func(*models.TokenIssuer)
		drop bool
	}{
		"issuer URL":           {edit: func(i *models.TokenIssuer) { i.IssuerURL = "https://other.okta.com" }, drop: true},
		"issuer URL reference": {from: "$ENV/IDP_URL_A", edit: func(i *models.TokenIssuer) { i.IssuerURL = "$ENV/IDP_URL_B" }, drop: true},
		"subject claim":        {edit: func(i *models.TokenIssuer) { i.SubjectClaim = "oid" }, drop: true},
		"adapter":              {edit: func(i *models.TokenIssuer) { i.Adapter = "entra" }, drop: true},
		"name and provisioning": {edit: func(i *models.TokenIssuer) {
			i.Name = "Okta (prod)"
			i.JITProvisioning = true
			i.Audience = "api://other"
		}},
		"enabled": {edit: func(i *models.TokenIssuer) { i.Enabled = false }},
	} {
		t.Run(name, func(t *testing.T) {
			svc, issuer, _ := newTokenUserService(t, func(i *models.TokenIssuer) {
				if tc.from != "" {
					i.IssuerURL = tc.from
				}
			})
			frank := newTokenUser(t, svc, "frank@example.com")
			_, err := svc.LinkUserExternalIdentity(frank.ID, issuer.ID, "00u-frank")
			require.NoError(t, err)

			var stored models.TokenIssuer
			require.NoError(t, svc.DB.First(&stored, issuer.ID).Error)
			tc.edit(&stored)
			require.NoError(t, svc.DB.Save(&stored).Error)

			links, err := svc.ListUserExternalIdentities(frank.ID)
			require.NoError(t, err)
			if !tc.drop {
				assert.Len(t, links, 1)
				assert.Zero(t, stored.UserLinksDropped)
				return
			}
			assert.Empty(t, links)
			assert.EqualValues(t, 1, stored.UserLinksDropped)
			res := resolve(t, svc, services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-frank"})
			assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
		})
	}
}

// A link remembers the issuer it was made under: when a referenced issuer
// URL resolves to another value (no edit to catch), the link resolves to
// no user, and just-in-time provisioning does not replace it. Relinked by
// an administrator, the subject resolves again.
func TestResolveTokenUserStaleLink(t *testing.T) {
	t.Setenv("AI_STUDIO_ENV_REF_ALLOWLIST", "IDP_URL")
	t.Setenv("IDP_URL", "https://acme.okta.com")
	svc, issuer, trail := newTokenUserService(t, func(i *models.TokenIssuer) {
		i.IssuerURL = "$ENV/IDP_URL"
		i.JITProvisioning = true
	})
	gina := newTokenUser(t, svc, "gina@example.com")
	link, err := svc.LinkUserExternalIdentity(gina.ID, issuer.ID, "00u-gina")
	require.NoError(t, err)
	req := services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-gina", Email: "new-gina@example.com"}
	require.Equal(t, services.TokenUserResolved, resolve(t, svc, req).Status)

	t.Setenv("IDP_URL", "https://evil.example.com")
	res := resolve(t, svc, req)
	assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
	assert.Contains(t, res.Reason, "linked under another value")
	var n int64
	svc.DB.Model(&models.User{}).Count(&n)
	assert.EqualValues(t, 1, n, "no user was provisioned in its place")
	assert.Empty(t, trail.recs)

	require.NoError(t, svc.UnlinkUserExternalIdentity(gina.ID, link.ID))
	_, err = svc.LinkUserExternalIdentity(gina.ID, issuer.ID, "00u-gina")
	require.NoError(t, err)
	res = resolve(t, svc, req)
	require.Equal(t, services.TokenUserResolved, res.Status)
	assert.Equal(t, gina.ID, res.User.ID)
}

// An issuer whose URL does not resolve cannot be linked to.
func TestLinkUserExternalIdentityUnresolvedIssuer(t *testing.T) {
	svc, issuer, _ := newTokenUserService(t, func(i *models.TokenIssuer) { i.IssuerURL = "$ENV/NOT_ALLOWED_IDP_URL" })
	hank := newTokenUser(t, svc, "hank@example.com")
	_, err := svc.LinkUserExternalIdentity(hank.ID, issuer.ID, "00u-hank")
	assert.ErrorContains(t, err, "does not resolve")
}

// Findings about a user go with them, and those about nobody stay.
func TestDeleteUserDropsBypassFindings(t *testing.T) {
	svc, _, _ := newTokenUserService(t, nil)
	jo := newTokenUser(t, svc, "jo@example.com")
	now := time.Now().UTC()
	for actor, user := range map[string]uint{"jo@example.com": jo.ID, "other@example.com": 0, "": jo.ID} {
		require.NoError(t, svc.DB.Create(&models.BypassFinding{Type: models.BypassNotOnGateway, Vendor: "anthropic", Actor: actor, UserID: user, FirstSeenAt: now, LastSeenAt: now}).Error)
	}

	stop := errors.New("stop")
	require.NoError(t, svc.DB.Callback().Delete().Before("gorm:delete").Register("test:stop", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(stop)
		}
	}))
	require.ErrorIs(t, svc.DeleteUser(jo), stop)
	require.NoError(t, svc.DB.Callback().Delete().Remove("test:stop"))
	var left []models.BypassFinding
	require.NoError(t, svc.DB.Find(&left).Error)
	assert.Len(t, left, 3)

	require.NoError(t, svc.DeleteUser(jo))
	require.NoError(t, svc.DB.Find(&left).Error)
	require.Len(t, left, 1)
	assert.Equal(t, "other@example.com", left[0].Actor)
}
