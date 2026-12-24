package services

import (
	"context"
	"crypto/sha256"
	"errors"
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
// and changes nothing. Tokens with the groups the user has are not taken to
// the control plane, so each edge notes the newest one it has served
// (seenGroups): an older token does not count as newer than that one either.
// The note is this edge's own and does not outlive a restart, so the edge also
// reports such a token to the control plane afterwards (token_user_reports.go).
//
// While the control plane cannot be asked, such a token is answered with a
// retryable 503. The groups held may be wider than the token's.

// ErrTokenUserUnavailable: the groups of a token's user could not be brought
// up to date. It is a coresvc.ErrCredentialCheckUnavailable, so the request is
// answered 503 and can be sent again. syncUser logs why.
var ErrTokenUserUnavailable = coresvc.ErrTokenUserUnavailable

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
	// userSyncAnsweredTTL is how long another answer is kept. It matters only
	// for a token that this edge still takes for one of other groups after
	// the answer: the control plane has other settings of the issuer, and may
	// change them again without a word to this edge.
	userSyncAnsweredTTL = time.Minute
	// userSyncsMax bounds the answers kept.
	userSyncsMax = 10000
	// userSyncTries is how often one request asks when the user's links
	// change while the control plane answers.
	userSyncTries = 3
	// userSeenMax bounds the users whose newest token is noted.
	userSeenMax = 100000
)

// makeRoom deletes entries of a full map m until it has room for one more:
// the expired ones among a few, or else any one. It never reads the whole map.
func makeRoom[K comparable, V any](m map[K]V, limit int, expired func(V) bool) {
	read := 0
	for k, v := range m {
		if len(m) < limit || read == 50 {
			break
		}
		read++
		if expired(v) {
			delete(m, k)
		}
	}
	for k := range m {
		if len(m) < limit {
			return
		}
		delete(m, k)
	}
}

// seenGroups is the newest token this edge has served with the groups its
// user had, and those groups. It counts only while the user has them.
type seenGroups struct {
	issuerID uint32
	groupIDs []uint32
	issuedAt int64
	// reported is the issuedAt of the last token taken for a report.
	reported int64
}

func (s seenGroups) of(held *UserGroups) bool {
	return held != nil && s.issuerID == held.IssuerID && slices.Equal(s.groupIDs, held.GroupIDs)
}

// userSyncKey names a question to the control plane: a user, a token by its
// SHA-256, and the groups the issuer's settings on this edge map it to.
type userSyncKey struct {
	user   uint
	token  [sha256.Size]byte
	groups string
}

// userSyncAnswer is the control plane's answer. It stands while the user's
// record is still groups, and until its time is up: without this, a token whose groups the control
// plane maps differently (its settings are newer than this edge's) would be
// taken to it on every request.
type userSyncAnswer struct {
	groups *UserGroups
	err    error // the refusal
	until  time.Time
}

// userSyncs is the edge's side of SyncTokenUser.
type userSyncs struct {
	syncer TokenUserSyncer
	// flights make the requests with one token share one question.
	flights singleflight.Group
	// answered, when set (tests only), is called with an answer held and
	// before the link it gave is read.
	answered func()

	mu      sync.Mutex
	answers map[userSyncKey]userSyncAnswer

	// seenMu is apart from mu: every request reads seen.
	seenMu sync.RWMutex
	seen   map[uint]seenGroups

	reports userReports
}

// newest is when the newest token known to have the groups held was issued.
func (u *userSyncs) newest(user uint, held *UserGroups) int64 {
	u.seenMu.RLock()
	defer u.seenMu.RUnlock()
	if s := u.seen[user]; s.of(held) && s.issuedAt > held.IssuedAt {
		return s.issuedAt
	}
	return held.IssuedAt
}

// see notes a token with the groups held. One from the future counts as
// issued now, so it does not hold up the tokens issued before then.
func (u *userSyncs) see(user uint, held *UserGroups, issuedAt int64, now time.Time) {
	if n := now.Unix(); issuedAt > n {
		issuedAt = n
	}
	if issuedAt <= u.newest(user, held) {
		return
	}
	u.seenMu.Lock()
	defer u.seenMu.Unlock()
	s, ok := u.seen[user]
	if s.of(held) && s.issuedAt >= issuedAt {
		return
	}
	if u.seen == nil {
		u.seen = map[uint]seenGroups{}
	}
	if !ok {
		makeRoom(u.seen, userSeenMax, func(seenGroups) bool { return false })
	}
	reported := int64(0)
	if s.of(held) {
		reported = s.reported
	}
	u.seen[user] = seenGroups{issuerID: held.IssuerID, groupIDs: held.GroupIDs, issuedAt: issuedAt, reported: reported}
}

func (u *userSyncs) answer(k userSyncKey, held *UserGroups, now time.Time) (userSyncAnswer, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	a, ok := u.answers[k]
	if !ok || !a.groups.equal(held) || now.After(a.until) {
		return userSyncAnswer{}, false
	}
	return a, true
}

func (u *userSyncs) remember(k userSyncKey, a userSyncAnswer, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.answers == nil {
		u.answers = map[userSyncKey]userSyncAnswer{}
	}
	if _, ok := u.answers[k]; !ok {
		makeRoom(u.answers, userSyncsMax, func(a userSyncAnswer) bool { return now.After(a.until) })
	}
	u.answers[k] = a
}

// SetTokenUserSyncer has the authenticator take tokens whose groups differ
// from their user's to the control plane; without one they are answered 503.
func (a *TokenAuthenticator) SetTokenUserSyncer(s TokenUserSyncer) { a.userSyncs.syncer = s }

// followGroups returns link, the link of a validated token's subject, once
// the user's groups are up to date with the token. A refusal is an
// *authidentity.Error; ErrTokenUserUnavailable means that the control plane
// could not decide.
func (a *TokenAuthenticator) followGroups(ctx context.Context, res *tokenauth.Result, link UserLink, credential string) (UserLink, error) {
	is := installedIssuer(res.IssuerID)
	if is == nil { // gone since the token was validated
		return UserLink{}, fmt.Errorf("%w: the token's issuer is no longer installed", ErrTokenUserUnavailable)
	}
	if is.GroupsClaim == "" {
		return link, nil
	}
	token := tokenauth.GroupsOf(res, is.GroupsClaim)
	if token.Keep {
		return link, nil
	}
	mapped := issuerGroups(is, token.Values)
	same := func(held *UserGroups) bool {
		return held != nil && held.IssuerID == is.Id && slices.Equal(held.GroupIDs, mapped)
	}
	upToDate := func(l UserLink) bool {
		return same(l.Groups) ||
			l.Groups != nil && token.IssuedAt != 0 && token.IssuedAt < a.userSyncs.newest(l.UserID, l.Groups)
	}
	if same(link.Groups) {
		a.userSyncs.see(link.UserID, link.Groups, token.IssuedAt, a.now())
		if a.userSyncs.reportDue(link.UserID, link.Groups, token.IssuedAt) {
			a.reportToken(link.UserID, token, is.Id, credential)
		}
	}
	if upToDate(link) {
		return link, nil
	}
	if a.userSyncs.syncer == nil {
		return UserLink{}, fmt.Errorf("%w: this gateway has no control plane to ask", ErrTokenUserUnavailable)
	}

	bearer := tokenauth.BearerToken(credential)
	key := userSyncKey{user: link.UserID, token: sha256.Sum256([]byte(bearer)), groups: fmt.Sprint(is.Id, mapped)}
	if ans, ok := a.userSyncs.answer(key, link.Groups, a.now()); ok {
		return link, ownRefusal(ans.err)
	}
	// The question runs to its own timeout, for every request that waits;
	// a request that ends stops waiting.
	ch := a.userSyncs.flights.DoChan(fmt.Sprintf("%d/%x/%s", key.user, key.token, key.groups), func() (any, error) {
		l, err := a.syncUser(ctx, res, key, bearer, upToDate)
		if errors.Is(err, ErrTokenUserUnavailable) && token.IssuedAt != 0 {
			// The client may not come back with it before it expires.
			a.reportToken(link.UserID, token, is.Id, credential)
		}
		return l, err
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return UserLink{}, ownRefusal(r.Err)
		}
		return r.Val.(UserLink), nil
	case <-ctx.Done():
		return UserLink{}, fmt.Errorf("%w: %w", ErrTokenUserUnavailable, ctx.Err())
	}
}

// issuerGroups maps the values of a token's groups claim with the issuer's
// settings, as the control plane does (tokenauth.MapGroups).
func issuerGroups(is *pb.TokenIssuerConfig, values []string) []uint32 {
	return tokenauth.MapGroups(values, is.GroupMapping, is.DefaultGroupId)
}

// ownRefusal is a copy of a refusal that other requests hold too, so a
// caller may complete it (authidentity.Error is not safe to share).
func ownRefusal(err error) error {
	if e, ok := err.(*authidentity.Error); ok {
		c := *e
		return &c
	}
	return err
}

// syncUser is followGroups's question to the control plane, asked again when
// the user's links change before the answer is here: the answer may then be
// older than the change. upToDate reports whether a held link needs no
// question.
func (a *TokenAuthenticator) syncUser(ctx context.Context, res *tokenauth.Result, key userSyncKey, token string, upToDate func(UserLink) bool) (UserLink, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), userSyncTimeout)
	defer cancel()
	log := log.With().Uint("issuer_id", res.IssuerID).Str("issuer", res.IssuerSlug).Uint("user_id", key.user).Logger()
	// current is the subject's link as held now, which the answer or a push
	// may have changed or taken away.
	current := func() (UserLink, error) {
		user := a.tokenUser(res)
		if !user.linked {
			return UserLink{}, authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "no user is linked to the subject on this gateway")
		}
		if user.link.Disabled { // since the request was checked
			return UserLink{}, authidentity.NewError(authidentity.ErrSubjectNotProvisioned, userDisabledDetail)
		}
		return user.link, nil
	}
	// kind is one of a few: the warnings are limited by it.
	unavailable := func(kind string, err error) (UserLink, error) {
		event := log.Debug()
		if a.warnings.Allow("token-user-groups " + kind) {
			event = log.Warn()
		}
		event.Err(err).Msg("Token auth: the control plane could not bring a token user's groups up to date; tokens whose groups changed are answered 503")
		return UserLink{}, fmt.Errorf("%w: %w", ErrTokenUserUnavailable, err)
	}
	for try := range userSyncTries {
		asked := a.bindings.UserLinksSeq()
		link, err := current()
		if err != nil || (try > 0 && upToDate(link)) {
			return link, err
		}
		key.user = link.UserID // the subject may be another user's by now
		remember := func(groups *UserGroups, err error, ttl time.Duration) {
			now := a.now()
			a.userSyncs.remember(key, userSyncAnswer{groups: groups, err: err, until: now.Add(ttl)}, now)
		}
		refuse := func(err error) (UserLink, error) {
			remember(link.Groups, err, userSyncRefusedTTL)
			return UserLink{}, err
		}
		resp, err := a.userSyncs.syncer.SyncTokenUser(ctx, &pb.SyncTokenUserRequest{IssuerId: uint32(res.IssuerID), Token: token})
		switch {
		case status.Code(err) == codes.Unimplemented:
			// A control plane that predates it: as before, the groups follow
			// when Studio next resolves the user.
			resp = &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}
		case err != nil:
			// The control plane says why: its fault, or that it is a
			// headless one, which does not update users' groups.
			return unavailable(status.Code(err).String(), err)
		}
		switch resp.Status {
		case pb.SyncTokenUserResponse_SYNCED:
		case pb.SyncTokenUserResponse_INVALID_TOKEN:
			return refuse(authidentity.NewError(authidentity.ErrInvalidToken, "the control plane refused the token: "+resp.Reason))
		case pb.SyncTokenUserResponse_REFUSED:
			return refuse(authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "the control plane has no user for the subject: "+resp.Reason))
		default:
			return unavailable("status", fmt.Errorf("unknown status %d", resp.Status))
		}
		answer := link // the control plane does not decide the groups by the token: it predates that, or its settings of the issuer say so
		if len(resp.UserLinks) > 0 {
			if resp.ReadAt == nil {
				return unavailable("time", errors.New("the control plane's answer does not say when it read the user's links"))
			}
			err := a.bindings.ReplaceUser(asked, resp.UserLinks, resp.ReadAt.AsTime())
			if errors.Is(err, errUserLinksChanged) {
				log.Debug().Msg("Token auth: the user's links changed while the control plane was asked; asking again")
				continue
			} else if err != nil {
				log.Error().Err(err).Msg("Token auth: a token user's links are used, but a restart before the next change loads the previous ones")
			}
			answer = UserLink{UserID: uint(resp.UserLinks[0].UserId), Groups: userGroups(resp.UserLinks[0].Groups)}
		}
		key.user = answer.UserID
		remember(answer.Groups, nil, userSyncAnsweredTTL)
		if a.userSyncs.answered != nil {
			a.userSyncs.answered()
		}
		// Read again, as a push may have changed the link since: it serves
		// the token only as the answer has it.
		link, err = current()
		if err != nil || link.UserID == answer.UserID && link.Groups.equal(answer.Groups) {
			return link, err
		}
	}
	return unavailable("changed", errUserLinksChanged)
}
