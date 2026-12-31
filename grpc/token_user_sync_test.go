package grpc

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// groupTokens validates tokens of the form <subject>|<iat>|<group>,...
// (no iat: 0). Another token gives err, or a bad signature. before runs
// first, when set.
type groupTokens struct {
	err    error
	before func()
	// issuerID, when set, is the result's issuer instead of the one asked for.
	issuerID uint
	// unproven: the token lacks the claims that identify an agent.
	unproven bool
}

func (g *groupTokens) ValidateUserToken(context.Context, string, uint) (*tokenauth.Result, error) {
	return nil, errors.New("not the validator of groups")
}

func (g *groupTokens) ValidateGroupsToken(_ context.Context, token string, issuerID uint) (*tokenauth.Result, error) {
	if g.before != nil {
		g.before()
	}
	parts := strings.Split(token, "|")
	if len(parts) != 3 {
		if g.err != nil {
			return nil, g.err
		}
		return nil, &tokenauth.RefusalError{Reason: tokenauth.ReasonBadSignature}
	}
	groups := []any{}
	for _, v := range strings.Split(parts[2], ",") {
		groups = append(groups, v)
	}
	claims := map[string]any{"groups": groups, "email": parts[0] + "@jit.example.test"}
	if iat, _ := strconv.ParseFloat(parts[1], 64); iat != 0 {
		claims["iat"] = iat
	}
	if g.issuerID != 0 {
		issuerID = g.issuerID
	}
	res := &tokenauth.Result{IssuerID: issuerID, ClientID: "cli", Claims: claims, Identity: &authidentity.IdentityContext{
		Subject: &authidentity.Principal{ID: parts[0], Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: "cli"}}}
	if g.unproven {
		res.UnprovenAgent = &tokenauth.UnprovenAgent{ClientID: "cli", Detail: "the token lacks xms_act_fct"}
	}
	return res, nil
}

type failingResolver struct{}

func (failingResolver) ResolveTokenUser(context.Context, services.TokenUserRequest) (*services.TokenUserResult, error) {
	return nil, errors.New("disk full")
}

type syncFixture struct {
	server   *ControlServer
	db       *gorm.DB
	issuer   *models.TokenIssuer
	user     *models.User
	eng, ops uint
	tokens   *groupTokens
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	server, db := setupTestServer(t, nil)
	return newSyncFixtureOn(t, server, db)
}

func newSyncFixtureOn(t *testing.T, server *ControlServer, db *gorm.DB) *syncFixture {
	t.Helper()
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	eng, ops := &models.Group{Name: "Eng"}, &models.Group{Name: "Ops"}
	require.NoError(t, db.Create(eng).Error)
	require.NoError(t, db.Create(ops).Error)
	issuer.GroupsClaim, issuer.GroupMapping = "groups", map[string]uint{"eng": eng.ID, "ops": ops.ID}
	require.NoError(t, db.Save(issuer).Error)
	f := &syncFixture{server: server, db: db, issuer: issuer, eng: eng.ID, ops: ops.ID, tokens: &groupTokens{}}
	f.user = linkUser(t, db, issuer, "alice@example.test", "alice")
	server.SetTokenUserResolver(services.NewService(db), f.tokens)
	return f
}

func (f *syncFixture) sync(token string) (*pb.SyncTokenUserResponse, error) {
	return f.server.SyncTokenUser(tokenCtx(f.server, ""), &pb.SyncTokenUserRequest{EdgeId: "e", IssuerId: uint32(f.issuer.ID), Token: token})
}

// groups is the user's groups other than Default.
func (f *syncFixture) groups(t *testing.T) []uint {
	t.Helper()
	var ids []uint
	require.NoError(t, f.db.Table("user_groups").Where("user_id = ? AND group_id IN ?", f.user.ID, []uint{f.eng, f.ops}).Order("group_id").Pluck("group_id", &ids).Error)
	return ids
}

func tokenAt(iat int64, groups string) string {
	return "alice|" + strconv.FormatInt(iat, 10) + "|" + groups
}

// znqr.312: the user of a token gets the groups the token carries, and the
// answer has the user's links with the token they followed. An older token
// changes nothing; one that does not say when it was issued is refused.
func TestSyncTokenUser(t *testing.T) {
	f := newSyncFixture(t)
	now := time.Now().Unix()

	resp, err := f.sync(tokenAt(now-60, "eng,ops"))
	require.NoError(t, err)
	require.Equal(t, pb.SyncTokenUserResponse_SYNCED, resp.Status)
	assert.Equal(t, []uint{f.eng, f.ops}, f.groups(t), "added")
	require.Len(t, resp.UserLinks, 1)
	l := resp.UserLinks[0]
	assert.Equal(t, "alice", l.Subject)
	assert.NotNil(t, l.Entitlements)
	require.NotNil(t, l.Groups)
	assert.Equal(t, []uint32{uint32(f.eng), uint32(f.ops)}, l.Groups.GroupIds)
	assert.Equal(t, now-60, l.Groups.IssuedAt)
	assert.EqualValues(t, f.issuer.ID, l.Groups.IssuerId)

	resp, err = f.sync(tokenAt(now-30, "ops"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_SYNCED, resp.Status)
	assert.Equal(t, []uint{f.ops}, f.groups(t), "removed")

	resp, err = f.sync(tokenAt(now-60, "eng,ops"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_SYNCED, resp.Status)
	assert.Equal(t, []uint{f.ops}, f.groups(t), "an older token gives nothing back")
	assert.Equal(t, now-30, resp.UserLinks[0].Groups.IssuedAt)

	for name, token := range map[string]string{
		"no iat":            tokenAt(0, "eng"),
		"iat in the future": tokenAt(now+3600, "eng"),
		"forged":            "forged",
	} {
		resp, err = f.sync(token)
		require.NoError(t, err, name)
		assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, resp.Status, name)
	}
	assert.Equal(t, []uint{f.ops}, f.groups(t))

	resp, err = f.sync("bob|" + strconv.FormatInt(now, 10) + "|eng")
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, resp.Status, "no user is linked, and none is created")
	require.NoError(t, f.db.Model(f.user).UpdateColumn("disabled", true).Error)
	resp, err = f.sync(tokenAt(now, "eng"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, resp.Status, "a disabled user")
	require.NoError(t, f.db.Model(f.user).UpdateColumn("disabled", false).Error)

	// Nor does just-in-time provisioning alone, for which the validator
	// accepts the token too.
	for _, jit := range []bool{false, true} {
		require.NoError(t, f.db.Model(f.issuer).UpdateColumns(map[string]any{"groups_claim": "", "jit_provisioning": jit}).Error)
		resp, err = f.sync(tokenAt(now, "eng"))
		require.NoError(t, err)
		assert.Equal(t, pb.SyncTokenUserResponse_SYNCED, resp.Status)
		assert.Empty(t, resp.UserLinks, "the issuer no longer decides the groups")
	}
	assert.Equal(t, []uint{f.ops}, f.groups(t))

	require.NoError(t, f.db.Model(f.issuer).UpdateColumns(map[string]any{"groups_claim": "groups", "enabled": false}).Error)
	resp, err = f.sync(tokenAt(now, "eng"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, resp.Status, "a disabled issuer")
}

// It creates no user where just-in-time provisioning would: not for a
// subject nobody is linked to, and not for one whose user is gone while the
// link was left.
func TestSyncTokenUser_CreatesNoUser(t *testing.T) {
	f := newSyncFixture(t)
	require.NoError(t, f.db.Model(f.issuer).UpdateColumn("jit_provisioning", true).Error)
	require.NoError(t, f.db.Unscoped().Delete(f.user).Error)
	users := func() (n int64) {
		require.NoError(t, f.db.Model(&models.User{}).Count(&n).Error)
		return n
	}
	before := users()
	for _, subject := range []string{"bob", "alice"} {
		resp, err := f.sync(subject + "|" + strconv.FormatInt(time.Now().Unix(), 10) + "|eng")
		require.NoError(t, err)
		assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, resp.Status, subject)
		assert.Equal(t, before, users(), subject)
	}
}

// A hub that cannot decide answers with an error, so the edge has the
// client retry: its own faults never refuse a token.
func TestSyncTokenUser_HubFaultsAreErrors(t *testing.T) {
	now := time.Now().Unix()
	closeDB := func(t *testing.T, f *syncFixture) {
		sqlDB, err := f.db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	}
	t.Run("the database fails before the call", func(t *testing.T) {
		f := newSyncFixture(t)
		closeDB(t, f)
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	})
	t.Run("the database fails during the call", func(t *testing.T) {
		f := newSyncFixture(t)
		f.tokens.before = func() { closeDB(t, f) }
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	})
	t.Run("the token cannot be checked", func(t *testing.T) {
		f := newSyncFixture(t)
		for _, fault := range []error{
			errors.New("database is gone"),
			&tokenauth.RefusalError{Reason: tokenauth.ReasonJWKSUnavailable},
			&tokenauth.RefusalError{Reason: tokenauth.ReasonIssuerUnusable},
		} {
			f.tokens.err = fault
			_, err := f.sync("x")
			assert.Equal(t, codes.Unavailable, status.Code(err), "%v", fault)
		}
		assert.Empty(t, f.groups(t))
	})
	t.Run("the namespace reads as unlicensed", func(t *testing.T) {
		f := newSyncFixture(t)
		f.server.edgeManagementService = passthroughNamespaces{}
		f.server.SetEntitlements(newSlotEntitlements(0))
		_, err := f.server.SyncTokenUser(tokenCtx(f.server, "team-b"), &pb.SyncTokenUserRequest{EdgeId: "e", EdgeNamespace: "team-b", IssuerId: uint32(f.issuer.ID), Token: tokenAt(now, "eng")})
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", err)
	})
	t.Run("the groups cannot be written", func(t *testing.T) {
		f := newSyncFixture(t)
		f.server.SetTokenUserResolver(failingResolver{}, f.tokens)
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	})
	t.Run("an Enterprise build that does not validate tokens for their groups", func(t *testing.T) {
		f := newSyncFixture(t)
		f.server.SetTokenUserResolver(services.NewService(f.db), &fakeUserTokens{})
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "not taken for an older control plane: %v", err)
		assert.Empty(t, f.groups(t))
	})
	t.Run("a hub without token users", func(t *testing.T) {
		f := newSyncFixture(t)
		f.server.SetTokenUserResolver(nil, nil)
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "not taken for an older control plane: %v", err)
	})
	t.Run("a headless control plane", func(t *testing.T) {
		f := newSyncFixture(t)
		f.server.SetTokenUserResolver(nil, nil)
		f.server.config.Headless = true
		_, err := f.sync(tokenAt(now, "eng"))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "not taken for an older control plane: %v", err)
		assert.ErrorContains(t, err, "headless control plane")
	})
}

// What the hub refuses, and what is no question at all.
func TestSyncTokenUser_Refusals(t *testing.T) {
	f := newSyncFixture(t)
	token := tokenAt(time.Now().Unix(), "eng")
	ask := func(issuer uint, token string) (*pb.SyncTokenUserResponse, error) {
		return f.server.SyncTokenUser(tokenCtx(f.server, ""), &pb.SyncTokenUserRequest{EdgeId: "e", IssuerId: uint32(issuer), Token: token})
	}
	_, err := ask(0, token)
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "no issuer: %v", err)
	_, err = ask(f.issuer.ID, "")
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "no token: %v", err)

	validated := 0
	f.tokens.before = func() { validated++ }
	for name, resp := range map[string]func() (*pb.SyncTokenUserResponse, error){
		"no such issuer": func() (*pb.SyncTokenUserResponse, error) { return ask(f.issuer.ID+99, token) },
		"a token that is too long": func() (*pb.SyncTokenUserResponse, error) {
			return ask(f.issuer.ID, token+strings.Repeat("x", tokenUserTokenMax))
		},
	} {
		got, err := resp()
		require.NoError(t, err, name)
		assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, got.Status, name)
	}
	assert.Zero(t, validated)

	got, err := ask(f.issuer.ID, "cli|1|eng") // the client itself
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, got.Status, "no user subject")
	assert.Empty(t, f.groups(t))
	// The link's issuer has another key since: no edge may resolve it.
	require.NoError(t, f.db.Model(&models.UserExternalIdentity{}).Where("user_id = ?", f.user.ID).UpdateColumn("issuer_key", "another").Error)
	got, err = ask(f.issuer.ID, token)
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, got.Status, "no link of the issuer as it is")
}

// A token without the claims that identify an agent is refused when its client
// is bound as an Entra agent.
func TestSyncTokenUser_UnprovenAgent(t *testing.T) {
	f := newSyncFixture(t)
	f.tokens.unproven = true
	app := &models.App{Name: "agent", IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, f.db.Create(app).Error)
	binding := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingEntraAgent, IssuerID: f.issuer.ID, ClientID: "cli", ApprovalStatus: models.TokenBindingApproved}
	require.NoError(t, f.db.Create(binding).Error)
	got, err := f.sync(tokenAt(time.Now().Unix(), "eng"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, got.Status)
	assert.Equal(t, string(tokenauth.ReasonAgentUnproven), got.Reason)
	assert.Empty(t, f.groups(t))

	// An agent of another namespace, which this edge does not get.
	require.NoError(t, f.db.Model(app).Update("namespace", "eu").Error)
	got, err = f.sync(tokenAt(time.Now().Unix(), "eng"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_SYNCED, got.Status)
	require.NoError(t, f.db.Model(app).Update("namespace", models.DefaultNamespace).Error)
	got, err = f.sync(tokenAt(time.Now().Unix(), "ops"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, got.Status, "one of this namespace")
	assert.Equal(t, []uint{f.eng}, f.groups(t))

	require.NoError(t, f.db.Delete(binding).Error)
	got, err = f.sync(tokenAt(time.Now().Unix(), "eng"))
	require.NoError(t, err)
	assert.NotEqual(t, pb.SyncTokenUserResponse_INVALID_TOKEN, got.Status, "any other client")
	assert.Equal(t, []uint{f.eng}, f.groups(t))

	require.NoError(t, f.db.Migrator().DropTable(&models.AppTokenBinding{}))
	_, err = f.sync(tokenAt(time.Now().Unix(), "ops"))
	assert.Equal(t, codes.Unavailable, status.Code(err), "the bindings cannot be read: the edge tries again")
	assert.Equal(t, []uint{f.eng}, f.groups(t))
}

// A fault that every request meets is logged once in a while, per issuer.
func TestSyncTokenUser_FaultsAreLoggedOnce(t *testing.T) {
	f := newSyncFixture(t)
	f.server.SetTokenUserResolver(failingResolver{}, f.tokens)
	var out lockedBuffer // background services log into it too
	saved := *logger.Current()
	logger.Use(zerolog.New(&out).Level(zerolog.ErrorLevel))
	t.Cleanup(func() { logger.Use(saved) })
	for range 3 {
		_, err := f.sync(tokenAt(time.Now().Unix(), "eng"))
		assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	}
	assert.Equal(t, 1, strings.Count(out.String(), "disk full"), out.String())
}

// A validator that answers with another issuer's result changes nothing.
func TestSyncTokenUser_AnotherIssuersResult(t *testing.T) {
	f := newSyncFixture(t)
	f.tokens.issuerID = f.issuer.ID + 1
	resp, err := f.sync(tokenAt(time.Now().Unix(), "eng"))
	require.NoError(t, err)
	assert.Equal(t, pb.SyncTokenUserResponse_INVALID_TOKEN, resp.Status)
	assert.Empty(t, f.groups(t))
}

// The links carry the token each user's groups followed. A change of it
// alone changes the groups' hash and not the links' hash, which older edges
// compare; the links are sent again.
func TestTokenUserLinksCarryTheGroups(t *testing.T) {
	f := newSyncFixture(t)
	now := time.Now().Unix()
	before, err := tokenUserLinks(f.db, models.DefaultNamespace)
	require.NoError(t, err)
	require.Len(t, before, 1)
	assert.Nil(t, before[0].Groups, "no token has set them")
	assert.NotEqual(t, "", tokenbinding.UserGroupsHash(nil))

	stream := newFakeEdgeStream()
	edge := &EdgeInstanceConnection{EdgeID: "e", Namespace: models.DefaultNamespace, Stream: stream}
	require.NoError(t, f.server.sendTokenBindings(edge, stream, false, nil))
	links, groups := f.server.heartbeatTokenState("").linkHash, f.server.heartbeatTokenState("").groupsHash

	_, err = f.sync(tokenAt(now, "none-mapped"))
	require.NoError(t, err)
	f.server.tokenBindingTables.invalidateUsers()
	assert.Equal(t, links, f.server.heartbeatTokenState("").linkHash)
	assert.NotEqual(t, groups, f.server.heartbeatTokenState("").groupsHash)
	require.NoError(t, f.server.sendTokenBindings(edge, stream, false, nil))
	msgs := tokenBindingMessages(stream)
	require.Len(t, msgs, 2)
	require.True(t, msgs[1].UserLinksSet)
	assert.Equal(t, now, msgs[1].UserLinks[0].Groups.IssuedAt)
	// A newer token with the same groups moves the record, and is no reason
	// to send the lists again.
	require.NoError(t, f.db.Model(&models.UserTokenGroups{}).Where("user_id = ?", f.user.ID).Update("issued_at", now+5).Error)
	f.server.tokenBindingTables.invalidateUsers()
	require.NoError(t, f.server.sendTokenBindings(edge, stream, false, nil))
	assert.Len(t, tokenBindingMessages(stream), 2, "nothing changed since")
}

// The times that an edge compares, by the database's clock: a list's is from
// before its first row was read, also once it comes from the cache, and an
// answer's from after its last. Without the clock neither is sent.
func TestReadTimesOfTokenUserLinks(t *testing.T) {
	forEachBudgetSyncDB(t, func(t *testing.T, db *gorm.DB) {
		pg := db.Dialector.Name() == "postgres"
		if pg {
			require.NoError(t, models.InitModels(db))
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.Exec(`SELECT set_config('search_path', current_schema() || ', pg_catalog', false)`).Error)
		} else {
			db = setupTestDB(t)
		}
		// Each read, with the time just before it, by this machine's clock,
		// which is the test database's too. The callbacks are registered before
		// the server starts: its background services query the same database.
		type read struct {
			table string
			at    time.Time
			own   bool // of the question that this test asks
		}
		type ownKey struct{}
		var mu sync.Mutex
		var seen []read
		note := func(tx *gorm.DB) {
			if tx.Statement.Table != "" {
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, read{tx.Statement.Table, time.Now(), tx.Statement.Context.Value(ownKey{}) != nil})
			}
		}
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:reads", note))
		require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:rows", note))
		// take is the reads since the last call.
		take := func() []read {
			mu.Lock()
			defer mu.Unlock()
			reads := seen
			seen = nil
			return reads
		}
		ofLinks := func(r read) bool { return r.table == (models.UserExternalIdentity{}).TableName() }
		f := newSyncFixtureOn(t, tokenAuthServer(t, db), db)
		send := func(ns string) (*pb.TokenBindingTable, error) {
			stream := newFakeEdgeStream()
			err := f.server.sendTokenBindings(&EdgeInstanceConnection{EdgeID: "e", Namespace: ns, Stream: stream}, stream, true, nil)
			if msgs := tokenBindingMessages(stream); len(msgs) > 0 {
				return msgs[0], err
			}
			return nil, err
		}
		list := func(ns string) time.Time {
			t.Helper()
			msg, err := send(ns)
			require.NoError(t, err)
			require.NotEmpty(t, msg.UserLinks)
			require.NotNil(t, msg.UserLinksReadAt)
			return msg.UserLinksReadAt.AsTime()
		}
		take()
		one := list("default")
		reads := take()
		first := slices.IndexFunc(reads, ofLinks) // no background service reads them
		require.GreaterOrEqual(t, first, 0)
		assert.True(t, one.Before(reads[first].at))

		resp, err := f.server.SyncTokenUser(context.WithValue(tokenCtx(f.server, ""), ownKey{}, true),
			&pb.SyncTokenUserRequest{EdgeId: "e", IssuerId: uint32(f.issuer.ID), Token: tokenAt(time.Now().Unix(), "eng")})
		require.NoError(t, err)
		reads = slices.DeleteFunc(take(), func(r read) bool { return !r.own })
		require.True(t, slices.ContainsFunc(reads, ofLinks))
		require.NotNil(t, resp.ReadAt)
		assert.True(t, resp.ReadAt.AsTime().After(reads[len(reads)-1].at), "after the last row")

		// This replica has heard of no change: both what it cached and what it
		// makes of that for another namespace are from before the answer.
		assert.True(t, one.Equal(list("default")))
		assert.True(t, one.Equal(list("team-x")), "read of the users, not of the namespace")
		f.server.tokenBindingTables.invalidateUsers()
		assert.True(t, list("default").After(resp.ReadAt.AsTime()))
		if !pg {
			return
		}

		require.NoError(t, db.Exec(`CREATE FUNCTION now() RETURNS timestamptz LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no clock'; END $$`).Error)
		require.NoError(t, db.Exec("DISCARD PLANS").Error) // SELECT now() is prepared
		f.server.tokenBindingTables.invalidateUsers()
		msg, err := send("default")
		assert.Error(t, err)
		assert.Nil(t, msg, "never a full table that says there are no links")
		assert.Empty(t, f.server.heartbeatTokenState("default").linkHash, "and an edge keeps what it holds")
		_, err = f.sync(tokenAt(time.Now().Unix()+1, "eng"))
		assert.Equal(t, codes.Unavailable, status.Code(err))
	})
}

// An issuer that decides its users' groups tells edges how; one without a
// groups claim sends nothing new, so its checksum is the one it had.
func TestSnapshotTokenIssuersGroups(t *testing.T) {
	f := newSyncFixture(t)
	require.NoError(t, f.db.Model(f.issuer).UpdateColumn("default_group_id", f.ops).Error)
	plain := &models.TokenIssuer{Name: "Plain", Slug: "plain", IssuerURL: "https://plain.example.com", Enabled: true}
	require.NoError(t, f.db.Create(plain).Error)
	issuers, err := f.server.snapshotTokenIssuers()
	require.NoError(t, err)
	require.Len(t, issuers, 2)
	assert.Equal(t, "groups", issuers[0].GroupsClaim)
	assert.Equal(t, map[string]uint32{"eng": uint32(f.eng), "ops": uint32(f.ops)}, issuers[0].GroupMapping)
	assert.EqualValues(t, f.ops, issuers[0].DefaultGroupId)
	assert.Empty(t, issuers[1].GroupsClaim)
	assert.Nil(t, issuers[1].GroupMapping)
	assert.Zero(t, issuers[1].DefaultGroupId)
}

// znqr.453: a report of a token that an edge served makes older tokens older,
// and takes away what one of them gave before the report. It does not undo an
// administrator's change, tells the edge nothing, and has a limit of its own.
func TestSyncTokenUser_Report(t *testing.T) {
	now := time.Now().Unix()
	report := func(f *syncFixture, token string) (*pb.SyncTokenUserResponse, error) {
		return f.server.SyncTokenUser(tokenCtx(f.server, ""), &pb.SyncTokenUserRequest{EdgeId: "e", IssuerId: uint32(f.issuer.ID), Token: token, Report: true})
	}
	synced := func(t *testing.T, f *syncFixture, token string) {
		t.Helper()
		resp, err := report(f, token)
		require.NoError(t, err)
		assert.Equal(t, pb.SyncTokenUserResponse_SYNCED, resp.Status)
		assert.Empty(t, resp.UserLinks)
		assert.Nil(t, resp.ReadAt)
	}
	start := func(t *testing.T) *syncFixture {
		f := newSyncFixture(t)
		_, err := f.sync(tokenAt(now-60, "eng"))
		require.NoError(t, err)
		return f
	}
	t.Run("before the older token", func(t *testing.T) {
		f := start(t)
		synced(t, f, tokenAt(now-20, "eng"))
		resp, err := f.sync(tokenAt(now-40, "eng,ops"))
		require.NoError(t, err)
		assert.Equal(t, now-20, resp.UserLinks[0].Groups.IssuedAt)
		assert.Equal(t, []uint{f.eng}, f.groups(t))
	})
	t.Run("after the older token", func(t *testing.T) {
		f := start(t)
		_, err := f.sync(tokenAt(now-40, "eng,ops"))
		require.NoError(t, err)
		require.Equal(t, []uint{f.eng, f.ops}, f.groups(t))
		synced(t, f, tokenAt(now-20, "eng"))
		assert.Equal(t, []uint{f.eng}, f.groups(t), "the group goes again")
		synced(t, f, tokenAt(now-30, "ops"))
		assert.Equal(t, []uint{f.eng}, f.groups(t), "an older report changes nothing")
	})
	t.Run("a team removed by hand", func(t *testing.T) {
		f := start(t)
		require.NoError(t, f.db.Exec("DELETE FROM user_groups WHERE user_id = ? AND group_id = ?", f.user.ID, f.eng).Error)
		synced(t, f, tokenAt(now-20, "eng"))
		assert.Empty(t, f.groups(t), "stays removed")
		rec, err := models.FindUserTokenGroups(f.db, f.user.ID)
		require.NoError(t, err)
		assert.Equal(t, now-20, rec.IssuedAt)
	})
	t.Run("a token of nobody", func(t *testing.T) {
		f := start(t)
		resp, err := report(f, "bob|"+strconv.FormatInt(now, 10)+"|eng")
		require.NoError(t, err)
		assert.Equal(t, pb.SyncTokenUserResponse_REFUSED, resp.Status)
	})
	t.Run("the limit", func(t *testing.T) {
		f := start(t)
		p := f.server.tokenUserProvision.Load()
		for range cap(p.reports) {
			p.reports <- struct{}{}
		}
		_, err := report(f, tokenAt(now-20, "eng"))
		assert.Equal(t, codes.ResourceExhausted, status.Code(err))
		_, err = f.sync(tokenAt(now-20, "eng"))
		assert.NoError(t, err, "requests that wait have their own")
		<-p.reports
		synced(t, f, tokenAt(now-10, "eng"))
		assert.Len(t, p.reports, cap(p.reports)-1, "given back")
	})
	t.Run("cost", func(t *testing.T) {
		f := start(t)
		f.server.budgetSyncService.Stop() // its first cycle reads in the background
		reads, writes := 0, 0
		read, write := func(*gorm.DB) { reads++ }, func(*gorm.DB) { writes++ }
		cb := f.db.Callback()
		require.NoError(t, cb.Query().Before("gorm:query").Register("test:q", read))
		require.NoError(t, cb.Row().Before("gorm:row").Register("test:r", read))
		require.NoError(t, cb.Update().Before("gorm:update").Register("test:u", write))
		require.NoError(t, cb.Create().Before("gorm:create").Register("test:c", write))
		require.NoError(t, cb.Delete().Before("gorm:delete").Register("test:d", write))
		require.NoError(t, cb.Raw().Before("gorm:raw").Register("test:x", write))
		synced(t, f, tokenAt(now-20, "eng"))
		t.Logf("%d reads, %d writes", reads, writes)
		assert.LessOrEqual(t, reads, 8)
		assert.Equal(t, 1, writes)
		synced(t, f, tokenAt(now-20, "eng"))
		assert.Equal(t, 1, writes, "a repeat writes nothing")
	})
}
