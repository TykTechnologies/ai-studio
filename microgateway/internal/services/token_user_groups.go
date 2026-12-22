package services

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The groups of a token's user follow the token (identity contract R12,
// TAS-84 znqr.312).
//
// An issuer with a groups claim decides its users' groups, and through them
// what a user may reach. The control plane applies the claim and sends with
// each user's links which token the groups last followed. A token whose
// claim maps to other groups than that one, or of another issuer, is taken
// to the control plane before it is served: the control plane validates it,
// gives the user its groups and answers with the user's new entitlements.
//
// Tokens issued before a change stay valid after it. One that is older than
// the token the groups followed is served with the groups the user has now,
// and changes nothing.
//
// While the control plane cannot be asked, such a token is answered with a
// retryable 503. The groups held may be wider than the token's.

// ErrTokenUserUnavailable: the groups of a token's user could not be brought
// up to date. It is a coresvc.ErrCredentialCheckUnavailable, so the request is
// answered 503 and can be sent again.
var ErrTokenUserUnavailable = fmt.Errorf("the groups of the token's user could not be checked with the control plane: %w", coresvc.ErrCredentialCheckUnavailable)

// TokenUserSyncer has the control plane give a user the groups of a token
// (*grpc.SimpleEdgeClient).
type TokenUserSyncer interface {
	SyncTokenUser(ctx context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error)
}

const (
	// userSyncTimeout bounds how long a request waits for the control plane.
	userSyncTimeout = 5 * time.Second
	// userSyncRefusedTTL is how long a refusal is kept, so a client that
	// keeps sending the token does not ask on every request.
	userSyncRefusedTTL = 10 * time.Second
	// userSyncsMax bounds the answers kept.
	userSyncsMax = 10000
)

// userSyncKey names a question to the control plane: a user, a token by its
// SHA-256, and the groups the issuer's settings on this edge map it to.
type userSyncKey struct {
	user   uint
	token  [sha256.Size]byte
	groups string
}

// userSyncAnswer is the control plane's answer. It stands while the user's
// record is still groups: without this, a token whose groups the control
// plane maps differently (its settings are newer than this edge's) would be
// taken to it on every request.
type userSyncAnswer struct {
	groups *UserGroups
	err    error     // the refusal
	until  time.Time // of a refusal; zero: no end
}

// userSyncs is the edge's side of SyncTokenUser.
type userSyncs struct {
	syncer TokenUserSyncer
	// flights make the requests with one token share one question.
	flights singleflight.Group

	mu      sync.Mutex
	answers map[userSyncKey]userSyncAnswer
}

func (u *userSyncs) answer(k userSyncKey, held *UserGroups, now time.Time) (userSyncAnswer, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	a, ok := u.answers[k]
	if !ok || !a.groups.equal(held) || (!a.until.IsZero() && now.After(a.until)) {
		return userSyncAnswer{}, false
	}
	return a, true
}

func (u *userSyncs) remember(k userSyncKey, a userSyncAnswer) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.answers == nil || len(u.answers) >= userSyncsMax {
		u.answers = map[userSyncKey]userSyncAnswer{}
	}
	u.answers[k] = a
}

// SetTokenUserSyncer has the authenticator take tokens whose groups differ
// from their user's to the control plane; without one the user keeps the
// groups the control plane sent.
func (a *TokenAuthenticator) SetTokenUserSyncer(s TokenUserSyncer) { a.userSyncs.syncer = s }

// followGroups returns link, the link of a validated token's subject, once
// the user's groups are up to date with the token. A refusal is an
// *authidentity.Error; ErrTokenUserUnavailable means that the control plane
// could not decide.
func (a *TokenAuthenticator) followGroups(ctx context.Context, res *tokenauth.Result, subject string, link UserLink, credential string) (UserLink, error) {
	is := installedIssuer(res.IssuerID)
	if is == nil || is.GroupsClaim == "" || a.userSyncs.syncer == nil {
		return link, nil
	}
	token := tokenauth.GroupsOf(res, is.GroupsClaim)
	if token.Keep {
		return link, nil
	}
	mapped := issuerGroups(is, token.Values)
	if held := link.Groups; held != nil {
		if held.IssuerID == is.Id && slices.Equal(held.GroupIDs, mapped) {
			return link, nil
		}
		if token.IssuedAt != 0 && token.IssuedAt < held.IssuedAt {
			return link, nil
		}
	}

	bearer := tokenauth.BearerToken(credential)
	key := userSyncKey{user: link.UserID, token: sha256.Sum256([]byte(bearer)), groups: fmt.Sprint(is.Id, mapped)}
	if ans, ok := a.userSyncs.answer(key, link.Groups, time.Now()); ok {
		return link, ans.err
	}
	// The question runs to its own timeout, for every request that waits;
	// a request that ends stops waiting.
	ch := a.userSyncs.flights.DoChan(fmt.Sprintf("%d/%x/%s", key.user, key.token, key.groups), func() (any, error) {
		return a.syncUser(ctx, res, subject, link, key, bearer)
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return UserLink{}, r.Err
		}
		return r.Val.(UserLink), nil
	case <-ctx.Done():
		return UserLink{}, fmt.Errorf("%w: %w", ErrTokenUserUnavailable, ctx.Err())
	}
}

// issuerGroups maps the values of a token's groups claim with the issuer's
// settings, as the control plane does (tokenauth.MapGroups).
func issuerGroups(is *pb.TokenIssuerConfig, values []string) []uint32 {
	mapping := make(map[string]uint, len(is.GroupMapping))
	for v, id := range is.GroupMapping {
		mapping[v] = uint(id)
	}
	ids := tokenauth.MapGroups(values, mapping, uint(is.DefaultGroupId))
	out := make([]uint32, len(ids))
	for i, id := range ids {
		out[i] = uint32(id)
	}
	return out
}

// syncUser is followGroups's one question to the control plane.
func (a *TokenAuthenticator) syncUser(ctx context.Context, res *tokenauth.Result, subject string, link UserLink, key userSyncKey, token string) (UserLink, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userSyncTimeout)
	defer cancel()
	log := log.With().Uint("issuer_id", res.IssuerID).Str("issuer", res.IssuerSlug).Uint("user_id", link.UserID).Logger()
	refuse := func(err error) (UserLink, error) {
		a.userSyncs.remember(key, userSyncAnswer{groups: link.Groups, err: err, until: time.Now().Add(userSyncRefusedTTL)})
		return UserLink{}, err
	}
	resp, err := a.userSyncs.syncer.SyncTokenUser(ctx, &pb.SyncTokenUserRequest{IssuerId: uint32(res.IssuerID), Token: token})
	switch {
	case status.Code(err) == codes.Unimplemented:
		// A control plane that predates it: as before, the groups follow
		// when Studio next resolves the user.
		a.userSyncs.remember(key, userSyncAnswer{groups: link.Groups, until: time.Now().Add(tokenClientRefusedTTL)})
		return link, nil
	case err != nil:
		log.Warn().Err(err).Msg("Token auth: the control plane could not bring a token user's groups up to date; answering 503")
		return UserLink{}, fmt.Errorf("%w: %w", ErrTokenUserUnavailable, err)
	}
	switch resp.Status {
	case pb.SyncTokenUserResponse_SYNCED:
	case pb.SyncTokenUserResponse_INVALID_TOKEN:
		return refuse(authidentity.NewError(authidentity.ErrInvalidToken, "the control plane refused the token: "+resp.Reason))
	case pb.SyncTokenUserResponse_REFUSED:
		return refuse(authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "the control plane has no user for the subject: "+resp.Reason))
	default:
		return UserLink{}, fmt.Errorf("%w: unknown status %d", ErrTokenUserUnavailable, resp.Status)
	}
	if len(resp.UserLinks) == 0 {
		// The issuer no longer decides the groups on the control plane.
		a.userSyncs.remember(key, userSyncAnswer{groups: link.Groups})
		return link, nil
	}
	if err := a.bindings.ReplaceUser(resp.UserLinks); err != nil {
		log.Error().Err(err).Msg("Token auth: a token user's links are used, but a restart before the next change loads the previous ones")
	}
	_, link, ok := a.tokenUser(res)
	if !ok {
		return refuse(authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "no user is linked to the subject on this gateway"))
	}
	a.userSyncs.remember(key, userSyncAnswer{groups: userGroups(resp.UserLinks[0].Groups)})
	log.Debug().Msg("Token auth: the user's groups are up to date with the token")
	return link, nil
}
