package services

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// groupsValidator authenticates alice|<client>|<iat>|<group>,... for
// issuer 7; "-" for the groups leaves the claim out. An iat of 0 is none.
type groupsValidator struct{}

func (groupsValidator) Update(tokenauth.Config) {}

func (groupsValidator) Validate(_ context.Context, credential string, _ []uint) (*tokenauth.Result, error) {
	p := strings.Split(tokenauth.BearerToken(credential), "|")
	claims := map[string]any{}
	if iat, _ := strconv.ParseFloat(p[2], 64); iat != 0 {
		claims["iat"] = iat
	}
	if p[3] != "-" {
		groups := []any{}
		for _, g := range strings.Split(p[3], ",") {
			groups = append(groups, g)
		}
		claims["groups"] = groups
	}
	return &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", TenantID: "t", ClientID: p[1], Subject: p[0], Claims: claims,
		Identity: &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: p[0], Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: p[1]}}}, nil
}

// fakeHub answers SyncTokenUser with answer, and records the tokens.
type fakeHub struct {
	mu     sync.Mutex
	tokens []string
	answer func(token string) (*pb.SyncTokenUserResponse, error)
}

func (h *fakeHub) SyncTokenUser(_ context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error) {
	h.mu.Lock()
	h.tokens = append(h.tokens, req.Token)
	answer := h.answer
	h.mu.Unlock()
	return answer(req.Token)
}

func (h *fakeHub) asked() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.tokens)
}

const groupEng, groupOps = 11, 12

// linkWithGroups is alice's link once a token issued at iat gave her groups;
// each group entitles to the LLM with its id.
func linkWithGroups(iat int64, groups ...uint32) *pb.TokenUserLink {
	l := tokenUserLink("alice", edgeUser, 1)
	l.Entitlements = &pb.UserEntitlements{LlmIds: groups}
	l.Groups = &pb.TokenUserGroups{IssuerId: 7, GroupIds: groups, IssuedAt: iat}
	return l
}

type groupsFixture struct {
	a     *TokenAuthenticator
	store *TokenBindingStore
	hub   *fakeHub
}

func newGroupsFixture(t *testing.T) *groupsFixture {
	t.Helper()
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // each connection to :memory: has a database of its own
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1)
	installUserIssuer(t, false)
	installedIssuer(7).GroupsClaim = "groups"
	installedIssuer(7).GroupMapping = map[string]uint32{"eng": groupEng, "ops": groupOps}
	tokenauth.Register(func() tokenauth.Validator { return groupsValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	f := &groupsFixture{a: NewTokenAuthenticator(db, tokenFakeDecrypt, store), store: store}
	f.hub = &fakeHub{answer: func(string) (*pb.SyncTokenUserResponse, error) { return nil, errors.New("not expected") }}
	f.a.SetCredentialSync(currentCredentialList(t, db))
	f.a.SetTokenUserSyncer(f.hub)
	return f
}

func (f *groupsFixture) hold(t *testing.T, l *pb.TokenUserLink) {
	t.Helper()
	require.NoError(t, f.store.ApplyUserLinks(true, []*pb.TokenUserLink{l}))
}

func (f *groupsFixture) auth(token string) error {
	_, err := f.a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
	return err
}

func (f *groupsFixture) llms(t *testing.T) []uint {
	t.Helper()
	e, ok := f.store.EntitlementsOf(edgeUser)
	require.True(t, ok)
	return e.LLMs
}

func synced(l ...*pb.TokenUserLink) func(string) (*pb.SyncTokenUserResponse, error) {
	return func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED, UserLinks: l}, nil
	}
}

// znqr.312: a token whose groups differ from the ones the user was last
// given is taken to the hub before it is served, and served with the
// entitlements the hub answers. A token with the same groups and an
// older one are not.
func TestFollowGroups(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng, groupOps))
	require.NoError(t, f.auth("alice|cli|200|ops,eng,unmapped"), "the same groups")
	require.NoError(t, f.auth("alice|cli|50|ops"), "an older token")
	assert.Zero(t, f.hub.asked())

	f.hub.answer = synced(linkWithGroups(200, groupOps))
	require.NoError(t, f.auth("alice|cli|200|ops"))
	assert.Equal(t, []uint{groupOps}, f.llms(t), "the removed group's entitlements are gone with this request")
	require.NoError(t, f.auth("alice|cli|200|ops"))
	require.NoError(t, f.auth("alice|cli|100|eng,ops"), "the token of before the change")
	assert.Equal(t, []string{"alice|cli|200|ops"}, f.hub.tokens, "asked once")
	assert.Equal(t, []uint{groupOps}, f.llms(t), "and gives nothing back")

	f.hub.answer = synced(linkWithGroups(300, groupEng, groupOps))
	require.NoError(t, f.auth("alice|cli|300|eng,ops"))
	assert.Equal(t, []uint{groupEng, groupOps}, f.llms(t), "an added group")

	// A push read before the change arrives after it: the token is taken
	// to the hub again.
	f.hold(t, linkWithGroups(200, groupOps))
	require.NoError(t, f.auth("alice|cli|300|eng,ops"))
	assert.Equal(t, 3, f.hub.asked())
	assert.Equal(t, []uint{groupEng, groupOps}, f.llms(t))
}

// The same for an agent acting for the user: its App's requests are
// narrowed to the entitlements the user has with the token's groups.
func TestFollowGroups_Delegated(t *testing.T) {
	f := newGroupsFixture(t)
	table := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "agent"}: 5})
	table.AgentApps, table.AgentAppsSet = []uint32{5}, true
	require.NoError(t, f.store.Apply(table))
	f.hold(t, linkWithGroups(100, groupEng, groupOps))
	f.hub.answer = synced(linkWithGroups(200, groupOps))
	got, err := f.a.AuthenticateRequest(context.Background(), "Bearer alice|agent|200|ops", EndpointTokenAuthSetting{}, "")
	require.NoError(t, err)
	assert.EqualValues(t, 5, got.AppID)
	assert.EqualValues(t, edgeUser, got.ForUserID)
	assert.Equal(t, []uint{groupOps}, f.llms(t))

	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) { return nil, errors.New("down") }
	err = f.auth("alice|agent|300|eng")
	assert.ErrorIs(t, err, ErrTokenUserUnavailable)
	assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "the gateway answers it with a retryable 503")
}

// Without a verdict of the hub a token that would change the groups is not
// served: the groups held may be wider. Nothing is remembered, so the
// client's retry succeeds.
func TestFollowGroups_HubFaults(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng, groupOps))
	for _, fault := range []error{
		errors.New("not connected"),
		status.Error(codes.Unavailable, "the issuer could not be read"),
		status.Error(codes.FailedPrecondition, "namespace is not licensed"),
		context.DeadlineExceeded,
	} {
		f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) { return nil, fault }
		assert.ErrorIs(t, f.auth("alice|cli|200|ops"), ErrTokenUserUnavailable, "%v", fault)
	}
	assert.Equal(t, []uint{groupEng, groupOps}, f.llms(t))
	require.NoError(t, f.auth("alice|cli|200|eng,ops"), "a token with the same groups needs no hub")
	f.hub.answer = synced(linkWithGroups(200, groupOps))
	require.NoError(t, f.auth("alice|cli|200|ops"))
}

// The hub's verdict on the token refuses it: invalid_token (401), or
// subject_not_provisioned (403). It is kept for a while.
func TestFollowGroups_Refused(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	for token, want := range map[string]struct {
		status pb.SyncTokenUserResponse_Status
		code   string
	}{
		"alice|cli|0|ops":   {pb.SyncTokenUserResponse_INVALID_TOKEN, authidentity.ErrInvalidToken},
		"alice|cli|200|ops": {pb.SyncTokenUserResponse_REFUSED, authidentity.ErrSubjectNotProvisioned},
	} {
		f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
			return &pb.SyncTokenUserResponse{Status: want.status, Reason: "r"}, nil
		}
		before := f.hub.asked()
		assert.Equal(t, want.code, identityCode(t, f.auth(token)))
		assert.Equal(t, want.code, identityCode(t, f.auth(token)))
		assert.Equal(t, before+1, f.hub.asked(), "kept")
	}
}

// Older hubs, and a hub that maps the token differently or no longer
// manages the groups, are asked once per token, not on every request.
func TestFollowGroups_AskedOnce(t *testing.T) {
	for name, answer := range map[string]func(string) (*pb.SyncTokenUserResponse, error){
		"a hub that predates the call":        func(string) (*pb.SyncTokenUserResponse, error) { return nil, status.Error(codes.Unimplemented, "") },
		"the hub no longer manages groups":    synced(),
		"the hub maps the groups differently": synced(linkWithGroups(200, 99)),
	} {
		t.Run(name, func(t *testing.T) {
			f := newGroupsFixture(t)
			f.hold(t, linkWithGroups(100, groupEng))
			f.hub.answer = answer
			for range 3 {
				require.NoError(t, f.auth("alice|cli|200|ops"))
			}
			assert.Equal(t, 1, f.hub.asked())
			// New settings of the issuer on this edge ask again.
			installedIssuer(7).GroupMapping["ops"] = 13
			require.NoError(t, f.auth("alice|cli|200|ops"))
			assert.Equal(t, 2, f.hub.asked())
		})
	}
}

// Requests with one token share a question; one that ends stops waiting.
func TestFollowGroups_OneQuestionAtATime(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	release := make(chan struct{})
	f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
		<-release
		return synced(linkWithGroups(200, groupOps))(tok)
	}
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.auth("alice|cli|200|ops"); err != nil {
				t.Log(err)
				failed.Add(1)
			}
		}()
	}
	require.Eventually(t, func() bool { return f.hub.asked() == 1 }, 5*time.Second, 5*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := f.a.AuthenticateRequest(ctx, "Bearer alice|cli|200|ops", EndpointTokenAuthSetting{}, "")
	assert.ErrorIs(t, err, ErrTokenUserUnavailable)
	close(release)
	wg.Wait()
	assert.Zero(t, failed.Load())
	assert.Equal(t, 1, f.hub.asked())
}

// Nothing changes for an issuer that does not decide groups, or without a
// hub to ask.
func TestFollowGroups_NotAsked(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	installedIssuer(7).GroupsClaim = ""
	require.NoError(t, f.auth("alice|cli|200|ops"))
	installedIssuer(7).GroupsClaim = "groups"
	f.a.SetTokenUserSyncer(nil)
	require.NoError(t, f.auth("alice|cli|200|ops"))
	assert.Zero(t, f.hub.asked())

	// A token without the claim gives the default groups, as at SSO login.
	f.a.SetTokenUserSyncer(f.hub)
	f.hub.answer = synced(linkWithGroups(200))
	require.NoError(t, f.auth("alice|cli|200|-"))
	assert.Equal(t, 1, f.hub.asked())
	assert.Empty(t, f.llms(t))
}

// One user's links are replaced in memory and in the store; the others stay.
func TestTokenBindingStore_ReplaceUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	store, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	old := linkWithGroups(100, groupEng)
	gone := linkWithGroups(100, groupEng)
	gone.Subject = "alice-old"
	bob := tokenUserLink("bob", 43, 0)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{old, gone, bob}))
	links, groups := store.UserLinksHash(), store.UserGroupsHash()

	next := linkWithGroups(200, groupOps)
	require.NoError(t, store.ReplaceUser([]*pb.TokenUserLink{next}))
	assert.Equal(t, []string{links, groups}, []string{store.UserLinksHash(), store.UserGroupsHash()}, "until the next message")
	check := func(s *TokenBindingStore) {
		t.Helper()
		l, ok := s.LookupUser(7, "alice")
		require.True(t, ok)
		assert.Equal(t, &UserGroups{IssuerID: 7, GroupIDs: []uint32{groupOps}, IssuedAt: 200}, l.Groups)
		e, ok := s.EntitlementsOf(edgeUser)
		require.True(t, ok)
		assert.Equal(t, []uint{groupOps}, e.LLMs)
		_, ok = s.LookupUser(7, "alice-old")
		assert.False(t, ok)
		_, ok = s.LookupUser(7, "bob")
		assert.True(t, ok)
	}
	check(store)
	restarted, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	check(restarted)
	assert.Equal(t, tokenbinding.UserGroupsHash([]*pb.TokenUserLink{next, bob}), restarted.UserGroupsHash())
}
