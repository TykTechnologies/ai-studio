package services

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// groupsValidator authenticates alice|<client>|<iat>|<group>,... for
// issuer 7; "-" for the groups leaves the claim out, "left-out" says that the
// identity provider did, and "act:<id>" that it is a delegated token without
// one. An iat of 0 is none. A fifth part is the exp.
type groupsValidator struct{}

func (groupsValidator) Update(tokenauth.Config) {}

func (groupsValidator) Validate(_ context.Context, credential string, _ []uint) (*tokenauth.Result, error) {
	p := strings.Split(tokenauth.BearerToken(credential), "|")
	claims := map[string]any{}
	if iat, _ := strconv.ParseFloat(p[2], 64); iat != 0 {
		claims["iat"] = iat
	}
	if len(p) > 4 {
		claims["exp"], _ = strconv.ParseFloat(p[4], 64)
	}
	id := &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: p[0], Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: p[1]}}
	actor, delegated := strings.CutPrefix(p[3], "act:")
	switch {
	case p[3] == "-":
	case p[3] == "left-out":
		claims["_claim_names"] = map[string]any{"groups": "src1"}
	case delegated:
		id.Actor = &authidentity.Principal{ID: actor, Verification: authidentity.VerificationVerified}
	default:
		groups := []any{}
		for _, g := range strings.Split(p[3], ",") {
			groups = append(groups, g)
		}
		claims["groups"] = groups
	}
	return &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", TenantID: "t", ClientID: p[1], Subject: p[0], Claims: claims, Identity: id}, nil
}

// fakeHub answers SyncTokenUser with answer, and records the tokens. Reports
// are apart: they get report's answer, or are taken.
type fakeHub struct {
	mu     sync.Mutex
	tokens []string
	report func(token string) (*pb.SyncTokenUserResponse, error)
	answer func(token string) (*pb.SyncTokenUserResponse, error)
}

func (h *fakeHub) SyncTokenUser(_ context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error) {
	if req.Report {
		if h.report != nil {
			return h.report(req.Token)
		}
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}, nil
	}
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
	t.Cleanup(store.Close)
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
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED, UserLinks: l, ReadAt: timestamppb.Now()}, nil
	}
}

// hubClock is the hub's database clock at n in a test's order of events.
func hubClock(n int) time.Time { return time.Unix(1_700_000_000, int64(n)) }

// answerAt is synced with links read at n.
func answerAt(n int, l ...*pb.TokenUserLink) func(string) (*pb.SyncTokenUserResponse, error) {
	return func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED, UserLinks: l, ReadAt: timestamppb.New(hubClock(n))}, nil
	}
}

// listAt applies the hub's list, which it began to read at n.
func listAt(t *testing.T, s *TokenBindingStore, n int, l ...*pb.TokenUserLink) {
	t.Helper()
	require.NoError(t, s.ApplyUserLinksFrom(true, true, l, hubClock(n)))
	checkUserLinkIndex(t, s)
}

// replaceAt applies an answer of the hub, whose links it had read at n.
func replaceAt(t *testing.T, s *TokenBindingStore, n int, l ...*pb.TokenUserLink) {
	t.Helper()
	require.NoError(t, s.ReplaceUser(s.UserLinksSeq(), l, hubClock(n)))
	checkUserLinkIndex(t, s)
}

// disabledUser is l as the hub sends it for a disabled user.
func disabledUser(l *pb.TokenUserLink) *pb.TokenUserLink {
	return &pb.TokenUserLink{IssuerId: l.IssuerId, IssuerKey: l.IssuerKey, Subject: l.Subject, UserId: l.UserId, Disabled: true}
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

	// A list without a time counts, whatever the hub answered: the token is
	// taken to it again.
	f.hold(t, linkWithGroups(200, groupOps))
	require.NoError(t, f.auth("alice|cli|300|eng,ops"))
	assert.Equal(t, 3, f.hub.asked())
	assert.Equal(t, []uint{groupEng, groupOps}, f.llms(t))
}

// A token with the groups the user has needs no question, and still makes
// older tokens older: one issued before it changes nothing, though it is newer
// than the token the control plane recorded.
func TestFollowGroups_NewestTokenSeen(t *testing.T) {
	now := time.Now().Unix()
	token := func(age int64, groups string) string {
		return "alice|cli|" + strconv.FormatInt(now-age, 10) + "|" + groups
	}
	start := func(t *testing.T) *groupsFixture {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(now-300, groupEng))
		return f
	}
	t.Run("an older token with other groups", func(t *testing.T) {
		f := start(t)
		require.NoError(t, f.auth(token(100, "eng")))
		require.NoError(t, f.auth(token(150, "eng")), "the newest one counts")
		require.NoError(t, f.auth(token(120, "eng,ops")))
		assert.Zero(t, f.hub.asked())
		assert.Equal(t, []uint{groupEng}, f.llms(t))
		// Also once the list is sent again.
		f.hold(t, linkWithGroups(now-300, groupEng))
		require.NoError(t, f.auth(token(120, "eng,ops")))
		assert.Zero(t, f.hub.asked())

		f.hub.answer = synced(linkWithGroups(now-50, groupOps))
		require.NoError(t, f.auth(token(50, "ops")), "a newer one still changes them")
		assert.Equal(t, []uint{groupOps}, f.llms(t))
	})
	t.Run("the control plane has other groups since", func(t *testing.T) {
		f := start(t)
		require.NoError(t, f.auth(token(100, "eng")))
		f.hold(t, linkWithGroups(now-200, groupOps))
		f.hub.answer = synced(linkWithGroups(now - 150))
		require.NoError(t, f.auth(token(150, "none")), "what was seen says nothing about the new groups")
		assert.Equal(t, 1, f.hub.asked())
	})
	t.Run("a token from the future", func(t *testing.T) {
		f := start(t)
		require.NoError(t, f.auth(token(-3600, "eng")))
		f.hub.answer = synced(linkWithGroups(now+60, groupOps))
		require.NoError(t, f.auth(token(-60, "ops")), "does not hold up later ones")
		assert.Equal(t, 1, f.hub.asked())
	})
}

// A list that the hub read before its answer can come after it, once or
// again and again from its cache. It serves no token the old groups and asks
// no question, whatever the times of the tokens are: a token without one, or
// two of the same second, used to make it count.
func TestFollowGroups_LateList(t *testing.T) {
	for name, iat := range map[string]int64{"newer token": 200, "same second": 100, "no iat": 0} {
		t.Run(name, func(t *testing.T) {
			f := newGroupsFixture(t)
			adapter := &GatewayServiceAdapter{}
			adapter.SetUserEntitlements(f.store)
			listAt(t, f.store, 1, linkWithGroups(100, groupEng))
			f.hub.answer = answerAt(3, linkWithGroups(iat, groupOps))
			require.NoError(t, f.auth("alice|cli|200|ops"))
			for range 2 {
				listAt(t, f.store, 2, linkWithGroups(100, groupEng))
				for _, token := range []string{"alice|cli|200|ops", "alice|cli|300|act:helper"} {
					require.NoError(t, f.auth(token), token)
				}
				e, err := adapter.UserEntitlements(context.Background(), edgeUser)
				require.NoError(t, err)
				assert.Equal(t, []uint{groupOps}, e.LLMs, "of a delegated request too")
				assert.Equal(t, replacedLinksHash, f.store.UserLinksHash(), "the next heartbeat asks for the list")
			}
			assert.Equal(t, 1, f.hub.asked())
			now := []*pb.TokenUserLink{linkWithGroups(400, groupEng, groupOps)}
			listAt(t, f.store, 4, now...)
			assert.Equal(t, []uint{groupEng, groupOps}, f.llms(t), "a newer list counts")
			assert.Equal(t, tokenbinding.UserLinksHash(now), f.store.UserLinksHash())
		})
	}
}

// Which of a list and an answer the hub read later, by its clock. On equal
// times the answer stays: the list's is from before it was read. A list
// without a time comes from an older control plane, or says that the
// namespace is not licensed: it counts, and so does any list after it.
func TestTokenBindingStore_ListAgainstAnswer(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		answer, list := linkWithGroups(200, groupOps), linkWithGroups(100, groupEng)
		bob, bobNow := tokenUserLink("bob", 43, 0), tokenUserLink("bob", 43, 8)
		start := func(t *testing.T) *TokenBindingStore {
			s, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(s.Close)
			require.NoError(t, s.ApplyUserLinks(true, []*pb.TokenUserLink{list, bob}))
			replaceAt(t, s, 5, answer)
			return s
		}
		has := func(t *testing.T, s *TokenBindingStore, want *pb.TokenUserLink, when string) {
			t.Helper()
			for _, s := range []*TokenBindingStore{s, reopened(t, s)} {
				l, ok := s.LookupUser(7, "alice")
				require.True(t, ok, when)
				assert.Equal(t, userGroups(want.Groups), l.Groups, when)
				e, _ := s.EntitlementsOf(edgeUser)
				require.NotNil(t, e, when)
				assert.Equal(t, tokenbinding.Entitlements(want.Entitlements), e, when)
			}
		}
		t.Run("times", func(t *testing.T) {
			for at, want := range map[int]*pb.TokenUserLink{4: answer, 5: answer, 6: list} {
				s := start(t)
				listAt(t, s, at, list, bobNow)
				has(t, s, want, strconv.Itoa(at))
				b, _ := s.LookupUser(7, "bob")
				assert.EqualValues(t, 8, b.DefaultProjectID, "the list counts for the others")
			}
		})
		t.Run("no time", func(t *testing.T) {
			s := start(t)
			require.NoError(t, s.ApplyUserLinks(true, []*pb.TokenUserLink{list, bob}))
			has(t, s, list, "an older control plane's")
			listAt(t, s, 4, answer, bob)
			has(t, s, answer, "the next one")
			replaceAt(t, s, 5, answer)
			require.NoError(t, s.ApplyUserLinks(true, nil))
			assert.Empty(t, s.users.links, "not licensed")
			assert.Error(t, s.ReplaceUser(s.UserLinksSeq(), []*pb.TokenUserLink{answer}, time.Time{}), "an answer needs one")
			assert.Error(t, s.ReplaceUser(s.UserLinksSeq(), nil, hubClock(9)), "and links")
			assert.Empty(t, s.users.links)
		})
		t.Run("a restart", func(t *testing.T) {
			s := reopened(t, start(t))
			listAt(t, s, 4, list, bob)
			has(t, s, answer, "of the edge, then a list of another replica's cache")

			bare := linkWithGroups(0, groupOps)
			bare.Groups = nil
			replaceAt(t, s, 5, bare)
			s = reopened(t, s)
			listAt(t, s, 4, list, bob)
			has(t, s, bare, "no groups recorded")
			listAt(t, s, 6, list, bob)
			has(t, s, list, "a newer list")
		})
		t.Run("a newer list, then an older one", func(t *testing.T) {
			s := start(t)
			newest := linkWithGroups(300, groupEng, groupOps)
			listAt(t, s, 6, newest, bob)
			listAt(t, s, 4, list, bob)
			has(t, s, newest, "a reconnect to another replica")
			s = reopened(t, s)
			listAt(t, s, 4, list, bob)
			has(t, s, newest, "after a restart")
		})
		t.Run("the clock is set back", func(t *testing.T) {
			s := start(t)
			replaceAt(t, s, 2, linkWithGroups(300, groupOps))
			listAt(t, s, 3, list, bob)
			has(t, s, list, "the last answer's time counts, not the highest")
		})
	})
}

// reopened is the store as an edge that starts now loads it.
func reopened(t *testing.T, running *TokenBindingStore) *TokenBindingStore {
	t.Helper()
	waitStored(t, running.lists)
	s, err := NewTokenBindingStore(running.db)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	checkUserLinkIndex(t, s)
	return s
}

// An older list that has the user as disabled disables the user all the same,
// until a newer one. A user enabled again meanwhile waits for that one.
func TestTokenBindingStore_OlderListDisables(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		alice := linkWithGroups(200, groupOps)
		alice.DefaultProjectId, alice.HasMemberApp = 1, true
		replaceAt(t, s, 5, alice)
		listAt(t, s, 4, disabledUser(alice))
		listAt(t, s, 4, linkWithGroups(100, groupEng)) // older still
		for _, s := range []*TokenBindingStore{s, reopened(t, s)} {
			l, ok := s.LookupUser(7, "alice")
			require.True(t, ok)
			assert.True(t, l.Disabled)
			assert.False(t, l.HasMemberApp)
			assert.Zero(t, l.DefaultProjectID)
			_, ok = s.EntitlementsOf(edgeUser)
			assert.False(t, ok)
		}
		assert.Equal(t, replacedLinksHash, s.UserLinksHash(), "so the next heartbeat asks for the list")
		listAt(t, s, 6, alice)
		l, _ := s.LookupUser(7, "alice")
		assert.False(t, l.Disabled)
	})
}

// Bob is disabled in an older list that has him by a subject only, which has
// moved to alice since: he is disabled by the one he has now.
func TestTokenBindingStore_OlderListDisablesWithAMovedSubject(t *testing.T) {
	link := func(subject string, user uint32) *pb.TokenUserLink { return tokenUserLink(subject, user, 0) }
	for range 30 { // the users are read in any order
		held := newUserLinks([]*pb.TokenUserLink{link("s", 42), link("b", 43)}, false)
		held.answered = map[uint]time.Time{42: hubClock(5), 43: hubClock(5)}
		list := newUserLinks([]*pb.TokenUserLink{disabledUser(link("s", 43))}, false)
		list.keep(&held, hubClock(4))
		require.True(t, list.links[userLinkKey{7, "b"}].Disabled, "the list has the user as disabled")
		require.False(t, list.links[userLinkKey{7, "s"}].Disabled, "the subject is another user's now")
		require.NotContains(t, list.entitlements, uint(43))
	}
}

// A subject has moved from bob to alice, as the answer about her says. An
// older list has it as bob's: it stays hers, and bob, who has no other, has
// no link. A newer list takes it away.
func TestTokenBindingStore_OlderListOfAMovedSubject(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		link := tokenUserLink
		before := []*pb.TokenUserLink{link("a", 42, 0), link("s", 43, 0), link("c", 44, 0)}
		listAt(t, s, 1, before...)
		replaceAt(t, s, 5, link("a", 42, 0), link("s", 42, 0))
		listAt(t, s, 4, before...)
		holders := func(s *TokenBindingStore) map[string]uint {
			got := map[string]uint{}
			for k, l := range s.users.links {
				got[k.subject] = l.UserID
			}
			return got
		}
		for _, s := range []*TokenBindingStore{s, reopened(t, s)} {
			assert.Equal(t, map[string]uint{"a": 42, "s": 42, "c": 44}, holders(s))
			_, ok := s.EntitlementsOf(43)
			assert.False(t, ok)
		}
		listAt(t, s, 6, link("a", 42, 0), link("c", 44, 0))
		listAt(t, s, 4, before...)
		assert.Equal(t, map[string]uint{"a": 42, "s": 43, "c": 44}, holders(s), "of alice, only what the newer one had")
	})
}

// What is applied between the answer and the reading of its link: the token
// is served when that has the answer's groups or the token's, else the hub is
// asked again.
func TestFollowGroups_ListAfterTheAnswer(t *testing.T) {
	const token = "alice|cli|200|ops"
	for name, tc := range map[string]struct {
		list  *pb.TokenUserLink
		at    int
		asked int
		code  string
	}{
		"older":                  {linkWithGroups(100, groupEng), 2, 1, ""},
		"newer, the same groups": {linkWithGroups(300, groupOps), 4, 1, ""},
		"newer, other groups":    {linkWithGroups(150, groupEng), 4, 2, ""},
		"newer, disabled":        {disabledUser(linkWithGroups(0)), 4, 1, authidentity.ErrSubjectNotProvisioned},
		"older, disabled":        {disabledUser(linkWithGroups(0)), 2, 1, authidentity.ErrSubjectNotProvisioned},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGroupsFixture(t)
			listAt(t, f.store, 1, linkWithGroups(100, groupEng))
			f.hub.answer = answerAt(3, linkWithGroups(200, groupOps))
			var once sync.Once
			f.a.userSyncs.answered = func() {
				once.Do(func() { listAt(t, f.store, tc.at, tc.list) })
			}
			err := f.auth(token)
			assert.Equal(t, tc.asked, f.hub.asked())
			if tc.code != "" {
				assert.Equal(t, tc.code, identityCode(t, err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []uint{groupOps}, f.llms(t))
		})
	}
	t.Run("it never ends", func(t *testing.T) {
		f := newGroupsFixture(t)
		listAt(t, f.store, 1, linkWithGroups(100, groupEng))
		f.hub.answer = answerAt(3, linkWithGroups(200, groupOps))
		f.a.userSyncs.answered = func() { listAt(t, f.store, 4, linkWithGroups(150, groupEng)) }
		assert.ErrorIs(t, f.auth(token), ErrTokenUserUnavailable)
		assert.Equal(t, userSyncTries, f.hub.asked())
	})
	// The answer was about alice's user; the link the subject has now is
	// another one's, whose groups it says nothing about.
	t.Run("the subject is another user's", func(t *testing.T) {
		f := newGroupsFixture(t)
		listAt(t, f.store, 1, linkWithGroups(100, groupEng))
		f.hub.answer = answerAt(3, linkWithGroups(200, 99)) // the hub maps the token otherwise
		other := linkWithGroups(200, 99)
		other.UserId = 43
		var once sync.Once
		f.a.userSyncs.answered = func() { once.Do(func() { listAt(t, f.store, 4, other) }) }
		_ = f.auth(token)
		assert.Equal(t, 2, f.hub.asked())
	})
}

// The clock orders a list after an answer, never an answer after a list: a
// list is read over some time, so one with an earlier time than the answer
// can have a later change.
func TestFollowGroups_ListDuringTheQuestion(t *testing.T) {
	const token = "alice|cli|200|ops"
	t.Run("the user is disabled", func(t *testing.T) {
		f := newGroupsFixture(t)
		listAt(t, f.store, 0, linkWithGroups(100, groupEng))
		f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
			listAt(t, f.store, 1, disabledUser(linkWithGroups(0)))
			return answerAt(2, linkWithGroups(200, groupOps))(tok)
		}
		for range 2 {
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
		}
		assert.Equal(t, 1, f.hub.asked())
	})
	t.Run("the clock was set back", func(t *testing.T) {
		f := newGroupsFixture(t)
		listAt(t, f.store, 9, linkWithGroups(100, groupEng))
		f.hub.answer = answerAt(3, linkWithGroups(200, groupOps))
		require.NoError(t, f.auth(token))
		assert.Equal(t, []uint{groupOps}, f.llms(t), "the answer counts all the same")
		assert.Equal(t, 1, f.hub.asked())
	})
}

// The hub's clock is set back after an answer, so its lists look older and the
// time held is in the future, also after a restart of the edge. A disabled
// user is refused at once all the same. One who is deleted, whom a list only
// leaves out, is served until a list is newer than the answer.
func TestFollowGroups_ClockSetBackAfterTheAnswer(t *testing.T) {
	const token = "alice|cli|200|ops"
	restart := func(t *testing.T, f *groupsFixture) {
		f.store.Close()
		store, err := NewTokenBindingStore(f.store.db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		f.store, f.a = store, NewTokenAuthenticator(store.db, tokenFakeDecrypt, store)
		f.a.SetCredentialSync(currentCredentialList(t, store.db))
		f.a.SetTokenUserSyncer(f.hub)
	}
	for name, then := range map[string]func(*testing.T, *groupsFixture){
		"running":   func(*testing.T, *groupsFixture) {},
		"restarted": restart,
	} {
		start := func(t *testing.T) *groupsFixture {
			f := newGroupsFixture(t)
			listAt(t, f.store, 1, linkWithGroups(100, groupEng))
			f.hub.answer = answerAt(5, linkWithGroups(200, groupOps))
			require.NoError(t, f.auth(token))
			then(t, f)
			return f
		}
		t.Run(name+", disabled", func(t *testing.T) {
			f := start(t)
			listAt(t, f.store, 3, disabledUser(linkWithGroups(0)))
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
			then(t, f)
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
			assert.Equal(t, 1, f.hub.asked(), "without a question")
		})
		t.Run(name+", deleted", func(t *testing.T) {
			f := start(t)
			listAt(t, f.store, 3)
			assert.NoError(t, f.auth(token))
			assert.Equal(t, replacedLinksHash, f.store.UserLinksHash(), "each heartbeat asks for the list")
			then(t, f)
			assert.NoError(t, f.auth(token))
			listAt(t, f.store, 6)
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
		})
	}
}

// An answer that does not say when its links were read is a fault.
func TestFollowGroups_AnswerWithoutATime(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED, UserLinks: []*pb.TokenUserLink{linkWithGroups(200, groupOps)}}, nil
	}
	assert.ErrorIs(t, f.auth("alice|cli|200|ops"), coresvc.ErrCredentialCheckUnavailable)
	assert.Equal(t, []uint{groupEng}, f.llms(t))
}

// An answer that cannot be stored is used, and stored when that works again.
// Until then what is stored is not what the control plane confirms (znqr.430).
func TestTokenBindingStore_ReplaceUserNotStored(t *testing.T) {
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = 10 * time.Millisecond
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	waitStored(t, f.store.lists)
	var full atomic.Bool
	var refused atomic.Int32
	full.Store(true)
	require.NoError(t, f.store.db.Callback().Create().Before("gorm:create").Register("test:fail", func(tx *gorm.DB) {
		if full.Load() && tx.Statement.Table == (database.TokenUserLink{}).TableName() {
			refused.Add(1)
			_ = tx.AddError(errors.New("no space"))
		}
	}))
	require.NoError(t, f.store.ReplaceUser(f.store.UserLinksSeq(), []*pb.TokenUserLink{linkWithGroups(200, groupOps)}, hubClock(1)))
	assert.Equal(t, []uint{groupOps}, f.llms(t), "used all the same")
	require.Eventually(t, func() bool { return refused.Load() > 1 }, 5*time.Second, time.Millisecond)
	assert.False(t, settledNow(f.store.lists))
	full.Store(false)
	restarted := reopened(t, f.store)
	l, _ := restarted.LookupUser(7, "alice")
	assert.Equal(t, []uint32{groupOps}, l.Groups.GroupIDs)
}

// Answers and lists that come while the links are being written: none is
// lost, and what an edge that stops then leaves is what it had.
func TestTokenBindingStore_ReplaceUserDuringWrites(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		link := func(user uint32, issued int64, group uint32) *pb.TokenUserLink {
			l := linkWithGroups(issued, group)
			l.Subject, l.UserId = fmt.Sprint("u", user), user
			return l
		}
		var list []*pb.TokenUserLink
		for id := range uint32(300) {
			list = append(list, link(id+1, 100, groupEng))
		}
		listAt(t, s, 1, list...)
		for id := range uint32(100) {
			replaceAt(t, s, 5, link(id+1, 200, groupOps), tokenUserLink(fmt.Sprint("second", id+1), id+1, 0))
			if id == 50 {
				listAt(t, s, 4, list...)
			}
			if id%10 == 0 {
				time.Sleep(time.Millisecond) // so that writes run between them
			}
		}
		s.Close()
		restarted := reopened(t, s)
		require.Len(t, restarted.users.links, 400)
		for k, l := range s.users.links {
			assert.Equal(t, l, restarted.users.links[k], k.subject)
		}
		assert.Equal(t, s.users.entitlements, restarted.users.entitlements)
		require.Len(t, restarted.users.answered, 100)
		for id, at := range s.users.answered {
			assert.True(t, at.Equal(restarted.users.answered[id]), "user %d", id)
		}
	})
}

// The issuer was removed after the token was validated.
func TestFollowGroups_IssuerGone(t *testing.T) {
	f := newGroupsFixture(t)
	_, err := f.a.followGroups(context.Background(), &tokenauth.Result{IssuerID: 8}, UserLink{UserID: edgeUser}, "t")
	assert.ErrorIs(t, err, ErrTokenUserUnavailable)
}

// znqr.451: a control plane that has answered, and then says nothing about the
// groups any more, is asked once per token, not on every request.
func TestFollowGroups_NoAnswerAnyMore(t *testing.T) {
	for name, answer := range map[string]func(string) (*pb.SyncTokenUserResponse, error){
		"rolled back":              func(string) (*pb.SyncTokenUserResponse, error) { return nil, status.Error(codes.Unimplemented, "") },
		"no longer manages groups": synced(),
	} {
		t.Run(name, func(t *testing.T) {
			f := newGroupsFixture(t)
			f.hold(t, linkWithGroups(100, groupEng))
			f.hub.answer = synced(linkWithGroups(200, groupOps))
			require.NoError(t, f.auth("alice|cli|200|ops"))
			bare := linkWithGroups(0, groupEng)
			bare.Groups = nil
			f.hub.answer = answer
			for range 2 { // the list comes again
				f.hold(t, bare)
				before := f.hub.asked()
				for range 20 {
					require.NoError(t, f.auth("alice|cli|200|ops"))
				}
				assert.LessOrEqual(t, f.hub.asked()-before, 1)
			}
			assert.Equal(t, 2, f.hub.asked())
		})
	}
}

// A token that says nothing about the groups is served with those held.
func TestFollowGroups_Keep(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	for _, groups := range []string{"left-out", "act:helper"} {
		require.NoError(t, f.auth("alice|cli|200|"+groups), groups)
	}
	assert.Zero(t, f.hub.asked())
	assert.Equal(t, []uint{groupEng}, f.llms(t))
	f.hub.answer = synced(linkWithGroups(150, groupOps))
	require.NoError(t, f.auth("alice|cli|150|ops"), "nor does it make a token older")
	assert.Equal(t, 1, f.hub.asked())
}

func TestMakeRoom(t *testing.T) {
	m := map[int]bool{} // expired
	for i := range 40 {
		m[i] = i%4 == 0
	}
	makeRoom(m, 41, func(e bool) bool { return e })
	assert.Len(t, m, 40, "there is room")
	makeRoom(m, 40, func(e bool) bool { return e })
	assert.Len(t, m, 39, "an expired one is enough")
	live := 0
	for _, expired := range m {
		if !expired {
			live++
		}
	}
	assert.Equal(t, 30, live)
	makeRoom(m, 39, func(bool) bool { return false })
	assert.Len(t, m, 38, "one goes when none is expired")
}

// The same for an agent acting for the user: its App's requests are
// narrowed to the entitlements the user has with the token's groups.
func TestFollowGroups_Delegated(t *testing.T) {
	f := newGroupsFixture(t)
	table := tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "agent"}: {AppID: 5}})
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
	var refused *BoundRefusal
	require.ErrorAs(t, err, &refused)
	assert.EqualValues(t, 5, refused.AppID, "the agent trace has the agent's App")
}

// certGroupsValidator is groupsValidator with certStub's X.509-SVIDs.
type certGroupsValidator struct{ groupsValidator }

func (certGroupsValidator) ValidateCertificate(ctx context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	return (&certStub{}).ValidateCertificate(ctx, chain)
}

// znqr.452: with a workload's certificate beside it, a token changes its
// user's groups as it does alone. The workload is the request's actor, not the
// token's: a token without the claim still says that the user has no groups,
// and only one that names an actor itself says nothing about them.
func TestFollowGroups_WithACertificate(t *testing.T) {
	const bot, agent = "spiffe://example.org/bot", 5
	for name, tc := range map[string]struct {
		token string
		asked int
		llms  []uint
	}{
		"no groups claim":                           {"alice|web|200|-", 1, nil},
		"other groups":                              {"alice|web|200|ops", 1, []uint{groupOps}},
		"the same groups":                           {"alice|web|200|eng", 0, []uint{groupEng}},
		"the claim left out for its size":           {"alice|web|200|left-out", 0, []uint{groupEng}},
		"a delegated token that names the bot":      {"alice|web|200|act:bot-sub", 0, []uint{groupEng}},
		"no groups claim, the agent's client":       {"alice|bot-cli|200|-", 1, nil},
		"no groups claim, an ordinary App's client": {"alice|app-cli|200|-", 1, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGroupsFixture(t)
			tokenauth.Register(func() tokenauth.Validator { return certGroupsValidator{} })
			f.a = NewTokenAuthenticator(f.a.db, tokenFakeDecrypt, f.store)
			f.a.SetTokenUserSyncer(f.hub)
			t.Cleanup(func() { installAgentApps(nil, time.Time{}, time.Time{}) })
			installAgentApps([]*pb.AgentAppConfig{{AppId: agent, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
				{Kind: models.AppBindingSPIFFE, Value: bot},
				{Kind: models.AppBindingTokenSubject, IssuerId: 7, TenantId: "t", Value: "bot-sub"},
			}}}, time.Time{}, time.Time{})
			require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{
				{IssuerID: 7, TenantID: "t", ClientID: "bot-cli"}: {AppID: agent},
				{IssuerID: 7, TenantID: "t", ClientID: "app-cli"}: {AppID: 1},
			})))
			holdSPIFFE(t, f.store, &pb.SPIFFEBinding{SpiffeId: bot, AppId: agent})
			auth := func() (*TokenAuthentication, error) {
				return f.a.AuthenticateCertificateAndToken(context.Background(), certFor(t, bot), "Bearer "+tc.token, EndpointTokenAuthSetting{})
			}

			f.hold(t, linkWithGroups(100, groupEng))
			if tc.asked > 0 {
				f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) { return nil, errors.New("down") }
				_, err := auth()
				require.ErrorIs(t, err, ErrTokenUserUnavailable, "not served with the groups held")
				f.hub.tokens = nil
			}
			var groups []uint32
			for _, id := range tc.llms {
				groups = append(groups, uint32(id))
			}
			f.hub.answer = synced(linkWithGroups(200, groups...))
			got, err := auth()
			require.NoError(t, err)
			assert.EqualValues(t, edgeUser, got.ForUserID)
			assert.Equal(t, bot, got.Identity.Actor.ID, "the agent acts, whatever the token names")
			assert.Equal(t, tc.asked, f.hub.asked())
			assert.ElementsMatch(t, tc.llms, f.llms(t))
		})
	}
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

// The client is told when to retry: without Retry-After, Codex sends about a
// request a second.
func TestEdgeGateway_GroupsNotChecked(t *testing.T) {
	g := tokenUsersGateway(t, func(store *TokenBindingStore) {
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
	})
	installedIssuer(7).GroupsClaim = "groups"
	hub := &fakeHub{}
	g.tokens.SetTokenUserSyncer(hub)
	for name, fault := range map[string]error{
		"the hub's own fault":      status.Error(codes.Unavailable, "the issuer could not be read"),
		"a headless control plane": status.Error(codes.FailedPrecondition, "this is a headless control plane"),
		"no connection":            errors.New("not connected"),
	} {
		hub.answer = func(string) (*pb.SyncTokenUserResponse, error) { return nil, fault }
		code, errCode, hdr := g.call("user:alice:cli-x", "")
		assert.Equal(t, http.StatusServiceUnavailable, code, name)
		assert.Equal(t, "credential_check_unavailable", errCode, name)
		assert.Equal(t, "5", hdr.Get("Retry-After"), name)
		assert.Nil(t, g.reached, name)
	}
	assert.Equal(t, 3, hub.asked())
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
		var refused *BoundRefusal
		require.ErrorAs(t, f.auth(token), &refused)
		assert.Equal(t, "cli", refused.ClientID, "the log and the agent trace say whose request it was")
		assert.Equal(t, "idp", refused.IssuerSlug)
		assert.Equal(t, "alice", refused.Identity.Subject.ID)
		assert.Equal(t, want.code, identityCode(t, refused))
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
			// The hub's settings may change without this edge's: no answer
			// stands for ever.
			f.a.now = func() time.Time { return time.Now().Add(userSyncAnsweredTTL + time.Second) }
			f.hub.answer = synced(linkWithGroups(200, 13))
			require.NoError(t, f.auth("alice|cli|200|ops"))
			assert.Equal(t, 3, f.hub.asked())
			assert.Equal(t, []uint{13}, f.llms(t))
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

// The hub is not asked for an issuer that does not decide groups, or when
// there is none.
func TestFollowGroups_NotAsked(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	installedIssuer(7).GroupsClaim = ""
	require.NoError(t, f.auth("alice|cli|200|ops"))
	installedIssuer(7).GroupsClaim = "groups"
	f.a.SetTokenUserSyncer(nil)
	require.NoError(t, f.auth("alice|cli|200|eng"), "no change")
	assert.ErrorIs(t, f.auth("alice|cli|200|ops"), ErrTokenUserUnavailable, "nobody to ask: never the groups held")
	assert.Zero(t, f.hub.asked())

	// A token without the claim gives the default groups, as at SSO login.
	f.a.SetTokenUserSyncer(f.hub)
	f.hub.answer = synced(linkWithGroups(200))
	require.NoError(t, f.auth("alice|cli|200|-"))
	assert.Equal(t, 1, f.hub.asked())
	assert.Empty(t, f.llms(t))
}

// A token of another issuer is taken to the hub even when its claim maps to
// the groups the user has: which issuer decides them has changed.
func TestFollowGroups_AnotherIssuer(t *testing.T) {
	f := newGroupsFixture(t)
	l := linkWithGroups(100, groupEng)
	l.Groups.IssuerId = 8
	f.hold(t, l)
	f.hub.answer = synced(linkWithGroups(200, groupEng))
	require.NoError(t, f.auth("alice|cli|200|eng"))
	assert.Equal(t, 1, f.hub.asked())
}

// znqr.363: what the edge learns while the hub answers is newer than the
// answer. A user disabled meanwhile stays refused, and other changes are not
// undone.
func TestFollowGroups_LinksChangeDuringTheCall(t *testing.T) {
	const token = "alice|cli|200|ops"
	// during runs change while the first question is answered.
	during := func(f *groupsFixture, change func(), first *pb.TokenUserLink, then ...*pb.TokenUserLink) {
		var once sync.Once
		f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
			resp := synced(then...)
			once.Do(func() { change(); resp = synced(first) })
			return resp(tok)
		}
	}
	t.Run("the user is disabled", func(t *testing.T) {
		for name, answered := range map[string][]*pb.TokenUserLink{"links": {linkWithGroups(200, groupOps)}, "no links": nil} {
			f := newGroupsFixture(t)
			f.hold(t, linkWithGroups(100, groupEng))
			f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
				assert.NoError(t, f.store.ApplyUserLinks(true, nil))
				return synced(answered...)(tok)
			}
			for range 2 {
				assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)), name)
			}
			assert.Equal(t, 1, f.hub.asked(), name)
			_, ok := f.store.LookupUser(7, "alice")
			assert.False(t, ok, name)
			assert.Equal(t, tokenbinding.UserLinksHash(nil), f.store.UserLinksHash(), name)
		}
	})
	t.Run("the user is disabled, and the hub predates the call", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
			assert.NoError(t, f.store.ApplyUserLinks(true, nil))
			return nil, status.Error(codes.Unimplemented, "")
		}
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
	})
	disabled := &pb.TokenUserLink{IssuerId: 7, IssuerKey: linkWithGroups(0).IssuerKey, Subject: "alice", UserId: edgeUser, Disabled: true}
	refusedAsDisabled := func(t *testing.T, f *groupsFixture) {
		t.Helper()
		for range 2 {
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, f.auth(token)))
		}
		assert.Equal(t, 1, f.hub.asked(), "then refused without a question")
		_, ok := f.store.EntitlementsOf(edgeUser)
		assert.False(t, ok, "no entitlements are held for a disabled user")
	}
	t.Run("the user is marked disabled", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		during(f, func() { f.hold(t, disabled) }, linkWithGroups(200, groupOps))
		refusedAsDisabled(t, f)
	})
	t.Run("the answer has the user disabled", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		f.hub.answer = synced(disabled)
		refusedAsDisabled(t, f)
	})
	t.Run("an entitlement is removed", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		less := linkWithGroups(200, groupOps)
		less.Entitlements = &pb.UserEntitlements{}
		during(f, func() { f.hold(t, less) }, linkWithGroups(200, groupOps))
		require.NoError(t, f.auth(token))
		assert.Empty(t, f.llms(t))
		assert.Equal(t, 1, f.hub.asked(), "the list says the groups are the token's")
	})
	t.Run("another change: asked again", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		during(f, func() { f.hold(t, linkWithGroups(150, groupEng)) }, linkWithGroups(200, groupEng, groupOps), linkWithGroups(200, groupOps))
		require.NoError(t, f.auth(token))
		assert.Equal(t, 2, f.hub.asked())
		assert.Equal(t, []uint{groupOps}, f.llms(t))
	})
	t.Run("a newer token's answer came first", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		during(f, func() {
			assert.NoError(t, f.store.ReplaceUser(f.store.UserLinksSeq(), []*pb.TokenUserLink{linkWithGroups(300)}, time.Now()))
		}, linkWithGroups(200, groupOps))
		require.NoError(t, f.auth(token), "the token is the older one now")
		assert.Empty(t, f.llms(t))
	})
	t.Run("it keeps changing", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
			f.hold(t, linkWithGroups(100, groupEng))
			return synced(linkWithGroups(200, groupOps))(tok)
		}
		assert.ErrorIs(t, f.auth(token), ErrTokenUserUnavailable)
		assert.Equal(t, userSyncTries, f.hub.asked())
	})
	t.Run("another user's answer is not in the way", func(t *testing.T) {
		f := newGroupsFixture(t)
		f.hold(t, linkWithGroups(100, groupEng))
		during(f, func() {
			assert.NoError(t, f.store.ReplaceUser(f.store.UserLinksSeq(), []*pb.TokenUserLink{tokenUserLink("bob", 43, 0)}, time.Now()))
		}, linkWithGroups(200, groupOps))
		require.NoError(t, f.auth(token))
		assert.Equal(t, 1, f.hub.asked())
	})
}

// Requests refused with one answer each get an error of their own.
func TestFollowGroups_RefusalsAreNotShared(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_INVALID_TOKEN}, nil
	}
	seen := map[*authidentity.Error]bool{}
	for range 3 {
		var e *authidentity.Error
		require.ErrorAs(t, f.auth("alice|cli|200|ops"), &e)
		seen[e] = true
	}
	assert.Len(t, seen, 3)
}

// While a control plane cannot answer, its reason is logged as a warning
// once per interval, not per request.
func TestFollowGroups_LogsTheReasonOnce(t *testing.T) {
	f := newGroupsFixture(t)
	f.hold(t, linkWithGroups(100, groupEng))
	var out strings.Builder
	saved := log.Logger
	log.Logger = zerolog.New(&out).Level(zerolog.WarnLevel)
	t.Cleanup(func() { log.Logger = saved })
	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		return nil, status.Error(codes.FailedPrecondition, "this is a headless control plane")
	}
	for range 3 {
		assert.ErrorIs(t, f.auth("alice|cli|200|ops"), ErrTokenUserUnavailable)
	}
	assert.Equal(t, 3, f.hub.asked())
	assert.Equal(t, 1, strings.Count(out.String(), "headless control plane"), out.String())

	f.hub.answer = func(string) (*pb.SyncTokenUserResponse, error) {
		return &pb.SyncTokenUserResponse{Status: 99}, nil
	}
	assert.ErrorIs(t, f.auth("alice|cli|200|ops"), ErrTokenUserUnavailable)
	assert.Contains(t, out.String(), "unknown status 99")
	f.hub.answer = func(tok string) (*pb.SyncTokenUserResponse, error) {
		f.hold(t, linkWithGroups(150, groupEng))
		return synced(linkWithGroups(200, groupOps))(tok)
	}
	assert.ErrorIs(t, f.auth("alice|cli|200|ops"), ErrTokenUserUnavailable)
	assert.Contains(t, out.String(), errUserLinksChanged.Error())
}

// One user's links are replaced in memory and in the store; the others stay.
func TestTokenBindingStore_ReplaceUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	store, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(store.Close)
	old := linkWithGroups(100, groupEng)
	gone := linkWithGroups(100, groupEng)
	gone.Subject = "alice-old"
	bob := tokenUserLink("bob", 43, 0)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{old, gone, bob}))
	next := linkWithGroups(200, groupOps)
	require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{next}, time.Now()))
	for _, l := range [][]*pb.TokenUserLink{{old, gone, bob}, {next, bob}} {
		assert.NotEqual(t, tokenbinding.UserLinksHash(l), store.UserLinksHash(), "the next heartbeat asks for the list, whatever the control plane has")
		assert.NotEqual(t, tokenbinding.UserGroupsHash(l), store.UserGroupsHash())
	}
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
	waitStored(t, store.lists)
	restarted, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	check(restarted)
	assert.Equal(t, tokenbinding.UserGroupsHash([]*pb.TokenUserLink{next, bob}), restarted.UserGroupsHash())
}

// An answer that comes late does not take a subject back from the user it has
// moved to since, nor give back one that was removed after such a move.
func TestTokenBindingStore_ReplaceUserLateAnswer(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		link := tokenUserLink
		holder := func(s *TokenBindingStore, subject string) uint {
			l, _ := s.LookupUser(7, subject)
			return l.UserID
		}
		store, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{link("s", 42, 0), link("a", 42, 0), link("b", 43, 0)}))
		asked := store.UserLinksSeq()
		require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{link("s", 43, 0), link("b", 43, 0)}, time.Now()))
		late := []*pb.TokenUserLink{link("s", 42, 0), link("a", 42, 0)}
		assert.ErrorIs(t, store.ReplaceUser(asked, late, time.Now()), errUserLinksChanged)
		assert.EqualValues(t, 43, holder(store, "s"))
		// The subject's new holder alone is reason enough: 44 is about no user
		// whose links changed.
		assert.ErrorIs(t, store.ReplaceUser(asked, []*pb.TokenUserLink{link("s", 44, 0)}, time.Now()), errUserLinksChanged)
		assert.EqualValues(t, 43, holder(store, "s"))
		// Then it is removed, so nobody holds it.
		require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{link("b", 43, 0)}, time.Now()))
		assert.ErrorIs(t, store.ReplaceUser(asked, late, time.Now()), errUserLinksChanged)
		assert.Zero(t, holder(store, "s"))
		// Nor one that its user has lost, which nobody has now.
		assert.ErrorIs(t, store.ReplaceUser(asked, []*pb.TokenUserLink{link("c", 43, 0)}, time.Now()), errUserLinksChanged)
		assert.Zero(t, holder(store, "c"))
		checkUserLinkIndex(t, store)

		waitStored(t, store.lists)
		restarted, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(restarted.Close)
		assert.Zero(t, holder(restarted, "s"))
		assert.EqualValues(t, 42, holder(restarted, "a"))
	})
}

// An answer is stored with its entitlements also when the list held came from
// a control plane that sends none.
func TestTokenBindingStore_ReplaceUserAfterAListWithoutEntitlements(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		store, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		require.NoError(t, store.ApplyUserLinksFrom(true, false, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1), tokenUserLink("bob", 43, 1)}, time.Time{}))
		require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{linkWithGroups(100, groupEng)}, time.Now()))
		assert.False(t, store.EntitlementsKnown(), "bob's are not known")
		waitStored(t, store.lists)
		var rows []database.TokenUserLink
		require.NoError(t, db.Find(&rows).Error)
		require.Len(t, rows, 2)
		for _, r := range rows {
			assert.Equal(t, r.Subject == "alice", r.EntitlementsSet, r.Subject)
			assert.Equal(t, r.Subject == "alice", r.Entitlements != "", r.Subject)
		}
	})
}

// checkUserLinkIndex checks that byUser names exactly the links held, and
// that entitlements are held of the users with a link who are not disabled,
// and of no other.
func checkUserLinkIndex(t *testing.T, s *TokenBindingStore) {
	t.Helper()
	n, enabled := 0, 0
	for id, keys := range s.users.byUser {
		assert.NotEmpty(t, keys, "user %d", id)
		disabled := s.users.links[keys[0]].Disabled
		if !disabled {
			enabled++
		}
		_, ok := s.EntitlementsOf(id)
		assert.Equal(t, !disabled, ok, "user %d", id)
		for _, k := range keys {
			n++
			assert.Equal(t, disabled, s.users.links[k].Disabled, "%v", k)
			assert.Equal(t, id, s.users.links[k].UserID, "%v", k)
		}
	}
	assert.Len(t, s.users.links, n)
	assert.Len(t, s.users.entitlements, enabled)
}

// A subject that moves to another user leaves the first one, who keeps the
// rest; a later answer about the first does not take it back.
func TestTokenBindingStore_ReplaceUserMovesASubject(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		store, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		link := tokenUserLink
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{link("a1", 42, 0), link("a2", 42, 0), link("b1", 43, 0)}))
		checkUserLinkIndex(t, store)
		replace := func(links ...*pb.TokenUserLink) {
			t.Helper()
			require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), links, time.Now()))
			checkUserLinkIndex(t, store)
		}
		replace(link("b1", 43, 0), link("a2", 43, 0))
		replace(link("a1", 42, 0), link("a3", 42, 0))
		// All of a user's links go to others: nothing of the user stays.
		require.NoError(t, store.ReplaceUser(store.UserLinksSeq(), []*pb.TokenUserLink{link("c1", 44, 0)}, time.Now()))
		replace(link("c1", 45, 0))
		_, ok := store.EntitlementsOf(44)
		assert.False(t, ok, "the user has no link any more")

		waitStored(t, store.lists)
		restarted, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(restarted.Close)
		for _, s := range []*TokenBindingStore{store, restarted} {
			got := map[string]uint{}
			for k, l := range s.users.links {
				got[k.subject] = l.UserID
			}
			assert.Equal(t, map[string]uint{"a1": 42, "a3": 42, "a2": 43, "b1": 43, "c1": 45}, got)
		}
	})
}
