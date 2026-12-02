package ratelimit

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// concurrentTTL is a concurrent counter's TTL, refreshed by every request
// that touches it. Slots are released by Result.Release; the TTL only bounds
// slots a gateway that stopped mid-request never gave back to a shared Redis.
const concurrentTTL = 5 * time.Minute

// releaseTimeout bounds giving slots back and adding tokens, which run after
// the request, possibly with its context already cancelled.
const releaseTimeout = 5 * time.Second

// Decision is the outcome of Evaluate.
type Decision int

const (
	// Allow lets the request through.
	Allow Decision = iota
	// Refuse answers 429: an enforced rule is breached (Result.RefusedBy).
	Refuse
	// StorageUnavailable answers 503: a counter could not be read or
	// written and fail_open is off.
	StorageUnavailable
)

// StorageUnavailableBody is the 503 body for StorageUnavailable.
const StorageUnavailableBody = `{"error":"rate limiter storage unavailable"}`

// Limiter evaluates rules against one counter store. It is safe for
// concurrent use; a gateway builds a new one when the storage settings
// change.
type Limiter struct {
	store    Store
	failOpen bool
	now      func() time.Time
}

// New returns a limiter counting in store. With failOpen, a storage error
// lets the request through with X-RateLimit-Error; without, it refuses with
// 503.
func New(store Store, failOpen bool) *Limiter {
	return &Limiter{store: store, failOpen: failOpen, now: time.Now}
}

// TokenRef is the counter of a token rule a request was checked against. The
// response's tokens are added to it (Result.AddTokens).
type TokenRef struct {
	CounterGroup  string
	DimensionKey  string
	WindowSeconds int
	// BucketEpoch is the bucket current when the request was checked: the
	// tokens are added there, as the plugin added them.
	BucketEpoch int64
}

// Result is what Evaluate decided for a request.
type Result struct {
	Decision Decision
	// RefusedBy is the breached rule when Decision is Refuse.
	RefusedBy *Info
	// Headers go on the client response: the 429's headers for Refuse; for
	// Allow, the most restrictive rule's limit headers, and the shadow breach
	// and storage error headers when they apply. Never on the upstream
	// request.
	Headers map[string]string
	// TokenRefs are the token rule counters the request was checked against.
	TokenRefs []TokenRef

	store   Store
	slots   []string
	release sync.Once
}

// Release gives back every concurrent slot the request took. It is safe to
// call more than once and on a nil Result; only the first call releases.
// Evaluate has already released the slots of a request it did not allow.
func (r *Result) Release() {
	if r == nil {
		return
	}
	r.releaseWith(context.Background())
}

// releaseWith gives the slots back once, even when ctx (the request's) is
// already cancelled.
func (r *Result) releaseWith(ctx context.Context) {
	r.release.Do(func() {
		if len(r.slots) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		releaseSlots(ctx, r.store, r.slots)
	})
}

func releaseSlots(ctx context.Context, store Store, keys []string) {
	for _, key := range keys {
		if _, err := store.DecrementCounter(ctx, key, concurrentTTL); err != nil {
			log.Warn().Err(err).Msg("rate limit: failed to release a concurrent slot")
		}
	}
}

// AddTokens adds a response's tokens (see TokenTotal) to the request's token
// rule counters. It does nothing for a nil Result or no tokens. It runs after
// the response, so ctx being cancelled (the request's) does not stop it.
func (r *Result) AddTokens(ctx context.Context, tokens int) error {
	if r == nil || tokens <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	var errs []error
	now := time.Now().Unix()
	for _, ref := range r.TokenRefs {
		w := ref.WindowSeconds
		cur := windowKey(ref.CounterGroup, LimitTokens, w, ref.DimensionKey, ref.BucketEpoch)
		prev := windowKey(ref.CounterGroup, LimitTokens, w, ref.DimensionKey, ref.BucketEpoch-int64(w))
		if _, err := r.store.EvalSlidingWindow(ctx, cur, prev, w, now, tokens, windowTTL(w)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// TokenTotal is what a response adds to token rules: the vendor's total,
// but never less than input plus output (requestformat.ParseUsage's total,
// which the plugin counted). Cache reads and writes are not added, as the
// plugin did not add them.
func TokenTotal(input, output, total int) int {
	return max(total, input+output)
}

// windowTTL keeps a bucket while it can still be the previous bucket.
func windowTTL(windowSeconds int) time.Duration {
	return time.Duration(2*windowSeconds) * time.Second
}

// Evaluate checks the LLM's rules for a request. Requests rules count the
// request, concurrent rules take a slot, token rules check the tokens
// counted so far. The first enforced breach refuses the request and gives
// back the slots earlier rules took; a logged breach adds a shadow breach
// header. The caller defers Result.Release for an allowed request.
func (l *Limiter) Evaluate(ctx context.Context, rules []Rule, req Request) *Result {
	res := &Result{Decision: Allow, store: l.store}
	sel := selectRules(rules, req.withAPIKeyHash())
	if len(sel) == 0 {
		return res
	}
	now := l.now()
	headers := make(map[string]string)
	var infos []Info

	for _, s := range sel {
		r := s.rule
		w := r.WindowSeconds
		if w == 0 {
			w = DefaultWindowSeconds // concurrent rules have no window; their Reset is a minute out
		}
		var (
			count   int
			counted int
			err     error
		)
		switch r.LimitType {
		case LimitRequests, LimitTokens:
			epoch := bucketEpoch(now.Unix(), w)
			cur := windowKey(r.CounterGroup, r.LimitType, w, s.dimKey, epoch)
			prev := windowKey(r.CounterGroup, r.LimitType, w, s.dimKey, epoch-int64(w))
			if r.LimitType == LimitRequests {
				counted = 1
			}
			count, err = l.store.EvalSlidingWindow(ctx, cur, prev, w, now.Unix(), counted, windowTTL(w))
			if r.LimitType == LimitTokens {
				res.TokenRefs = append(res.TokenRefs, TokenRef{
					CounterGroup: r.CounterGroup, DimensionKey: s.dimKey, WindowSeconds: w, BucketEpoch: epoch,
				})
			}
		case LimitConcurrent:
			key := concurrentKey(r.CounterGroup, s.dimKey)
			var allowed bool
			count, allowed, err = l.store.IncrementIfBelow(ctx, key, r.LimitValue, concurrentTTL)
			if err == nil && allowed {
				res.slots = append(res.slots, key)
				counted = 1
			}
		}

		if err != nil {
			log.Warn().Err(err).Str("rule", r.Name).Msg("rate limit: storage error")
			if l.failOpen {
				headers[HeaderError] = storageUnavailable
				if errors.Is(err, ErrCorruptCounter) {
					continue // one key's counter: the other rules' keys are fine
				}
				// The store is failing: the remaining rules would each wait
				// for it too. The request goes on with the rules checked so
				// far (their slots are released with the request).
				break
			}
			res.releaseWith(ctx) // no response follows: give back the slots taken so far
			return &Result{Decision: StorageUnavailable}
		}

		info := Info{
			RuleName: r.Name, LimitType: r.LimitType, Limit: r.LimitValue,
			Current: count, Counted: counted, Action: r.Action,
			// The sliding window blends in the previous bucket, so counts
			// fully expire one window from now, not at the bucket boundary.
			ResetAt: now.Add(time.Duration(w) * time.Second),
		}
		if r.Action != ActionLog {
			// Shadow rules signal only through X-RateLimit-Shadow-Breach:
			// the limit headers describe the limits that are enforced.
			infos = append(infos, info)
		}

		if count < r.LimitValue {
			continue
		}
		if r.Action == ActionLog {
			log.Info().Str("rule", r.Name).Str("limit_type", string(r.LimitType)).
				Int("count", count).Int("limit", r.LimitValue).Msg("rate limit: shadow breach")
			headers[HeaderShadowBreach] = r.Name
			continue
		}
		log.Info().Str("rule", r.Name).Str("limit_type", string(r.LimitType)).
			Int("count", count).Int("limit", r.LimitValue).Msg("rate limit: request refused")
		res.releaseWith(ctx) // no response follows: give back the slots taken so far
		return &Result{Decision: Refuse, RefusedBy: &info, Headers: refusalHeaders(info, now)}
	}

	mostRestrictiveHeaders(headers, infos)
	if len(headers) > 0 {
		res.Headers = headers
	}
	return res
}
