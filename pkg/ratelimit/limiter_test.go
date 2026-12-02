package ratelimit

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// t0 is the start of a bucket for every window the tests use.
var t0 = time.Unix(1_800_000_000-1_800_000_000%3600, 0)

func newLimiter(store Store, failOpen bool, now *time.Time) *Limiter {
	l := New(store, failOpen)
	l.now = func() time.Time { return *now }
	return l
}

func rule(name string, typ LimitType, limit int, dims ...string) Rule {
	return Rule{
		Name: name, Enabled: true, Action: ActionEnforce, LimitType: typ, LimitValue: limit,
		WindowSeconds: 60, Dimensions: dims, CounterGroup: "group-" + name,
	}
}

func evaluate(t *testing.T, l *Limiter, rules []Rule, req Request) *Result {
	t.Helper()
	return l.Evaluate(context.Background(), rules, req)
}

func TestEvaluate_NoRulesAllows(t *testing.T) {
	l := New(NewMemoryStore(), true)
	res := evaluate(t, l, nil, Request{AppID: 1})
	if res.Decision != Allow || res.Headers != nil {
		t.Errorf("got %+v", res)
	}
	res.Release()
}

func TestEvaluate_RequestsRule(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0.Add(5 * time.Second)
		l := newLimiter(b.store, true, &now)
		rules := []Rule{rule("rpm", LimitRequests, 3, DimAppID)}
		req := Request{AppID: 1}

		for i := 1; i <= 3; i++ {
			res := evaluate(t, l, rules, req)
			if res.Decision != Allow {
				t.Fatalf("request %d refused", i)
			}
			// Remaining counts this request: N-1 on the first of N
			if got := res.Headers[HeaderRemaining]; got != strconv.Itoa(3-i) {
				t.Errorf("request %d: remaining %s, want %d", i, got, 3-i)
			}
			if res.Headers[HeaderLimit] != "3" || res.Headers[HeaderReset] != strconv.FormatInt(now.Add(time.Minute).Unix(), 10) {
				t.Errorf("request %d: headers %v", i, res.Headers)
			}
		}
		res := evaluate(t, l, rules, req)
		if res.Decision != Refuse || res.RefusedBy == nil || res.RefusedBy.RuleName != "rpm" {
			t.Fatalf("4th request: %+v", res)
		}
		h := res.Headers
		if h[HeaderLimit] != "3" || h[HeaderRemaining] != "0" || h[HeaderRetryAfter] != "60" || h[HeaderReset] == "" {
			t.Errorf("refusal headers %v", h)
		}

		// Another app has its own counter
		if evaluate(t, l, rules, Request{AppID: 2}).Decision != Allow {
			t.Error("app 2 refused")
		}

		// Still refused while the previous bucket weighs in, admitted once a
		// full window has passed. The previous bucket holds 4: the refused
		// 4th request was counted too (the plugin counts every request it
		// checks), so 5 s into the next window the count is
		// floor(4 * 55/60) = 3, which is the limit.
		now = t0.Add(65 * time.Second)
		if evaluate(t, l, rules, req).Decision != Refuse {
			t.Error("admitted while the sliding window still holds the requests")
		}
		now = t0.Add(125 * time.Second)
		if evaluate(t, l, rules, req).Decision != Allow {
			t.Error("refused after the window passed")
		}
	})
}

func TestEvaluate_ConcurrentRule(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0
		l := newLimiter(b.store, true, &now)
		rules := []Rule{rule("conc", LimitConcurrent, 2, DimGlobal)}

		first := evaluate(t, l, rules, Request{})
		second := evaluate(t, l, rules, Request{})
		if first.Decision != Allow || second.Decision != Allow {
			t.Fatal("first two refused")
		}
		if first.Headers[HeaderRemaining] != "1" || second.Headers[HeaderRemaining] != "0" {
			t.Errorf("remaining %s, %s", first.Headers[HeaderRemaining], second.Headers[HeaderRemaining])
		}
		if evaluate(t, l, rules, Request{}).Decision != Refuse {
			t.Fatal("third concurrent request admitted")
		}

		// Release gives the slot back; a second Release does nothing
		first.Release()
		first.Release()
		third := evaluate(t, l, rules, Request{})
		if third.Decision != Allow {
			t.Fatal("refused after a release")
		}
		second.Release()
		third.Release()
		third.Release()
		// Both slots free, the counter never below zero: exactly 2 admitted
		a, b2, c := evaluate(t, l, rules, Request{}), evaluate(t, l, rules, Request{}), evaluate(t, l, rules, Request{})
		if a.Decision != Allow || b2.Decision != Allow || c.Decision != Refuse {
			t.Errorf("after releases: %v %v %v, want allow allow refuse", a.Decision, b2.Decision, c.Decision)
		}
	})
}

// A refusal by a later rule gives back the slots earlier rules took.
func TestEvaluate_RefusalReleasesEarlierSlots(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0
		l := newLimiter(b.store, true, &now)
		conc := rule("conc", LimitConcurrent, 1, DimGlobal)
		rpm := rule("rpm", LimitRequests, 1, DimAppID)
		rpm.Position = 1
		rules := []Rule{conc, rpm}

		ok := evaluate(t, l, rules, Request{AppID: 1})
		if ok.Decision != Allow {
			t.Fatal("first refused")
		}
		ok.Release()
		refused := evaluate(t, l, rules, Request{AppID: 1}) // conc takes the slot, rpm refuses
		if refused.Decision != Refuse || refused.RefusedBy.RuleName != "rpm" {
			t.Fatalf("got %+v", refused)
		}
		refused.Release() // nothing left to release
		// The slot is free: another app gets it
		if evaluate(t, l, rules, Request{AppID: 2}).Decision != Allow {
			t.Error("the refused request kept its concurrent slot")
		}
	})
}

// fail_open=false: a storage error answers 503 and gives back earlier slots.
func TestEvaluate_StorageErrorFollowsFailOpen(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0
		conc := rule("conc", LimitConcurrent, 1, DimGlobal)
		rpm := rule("rpm", LimitRequests, 10, DimGlobal)
		rpm.Position = 1
		rules := []Rule{conc, rpm}
		for _, epoch := range []int64{t0.Unix(), t0.Unix() - 60} {
			b.corrupt(t, windowKey(rpm.CounterGroup, LimitRequests, 60, "global:_", epoch))
		}

		open := newLimiter(b.store, true, &now).Evaluate(context.Background(), rules, Request{})
		if open.Decision != Allow || open.Headers[HeaderError] != "storage_unavailable" {
			t.Errorf("fail_open=true: %+v", open)
		}
		open.Release()

		closed := newLimiter(b.store, false, &now).Evaluate(context.Background(), rules, Request{})
		if closed.Decision != StorageUnavailable {
			t.Errorf("fail_open=false: %+v", closed)
		}
		// The concurrent slot was given back
		res := evaluate(t, newLimiter(b.store, true, &now), []Rule{conc}, Request{})
		if res.Decision != Allow {
			t.Error("the 503 kept its concurrent slot")
		}
	})
}

// A shadow (log) rule signals only through X-RateLimit-Shadow-Breach: it
// never sets the limit headers, which describe enforced limits.
// With fail_open, the first storage error ends the evaluation: the rules
// after it are not tried against the failing store (each would wait for
// it). The slots taken before are released with the request.
func TestEvaluate_FailOpenStopsAtTheFirstStorageError(t *testing.T) {
	now := t0
	mem := NewMemoryStore()
	defer mem.Close()
	store := &countingStore{Store: mem, failAfter: 1}
	l := newLimiter(store, true, &now)
	conc := rule("conc", LimitConcurrent, 1, DimGlobal)
	rpm := rule("rpm", LimitRequests, 10, DimGlobal)
	rpm.Position = 1
	tpm := rule("tpm", LimitTokens, 10, DimGlobal)
	tpm.Position = 2
	res := evaluate(t, l, []Rule{conc, rpm, tpm}, Request{})
	if res.Decision != Allow || res.Headers[HeaderError] != "storage_unavailable" {
		t.Fatalf("got %+v", res)
	}
	if store.calls != 2 {
		t.Errorf("%d store calls, want 2 (the slot, then the failing call; the token rule not tried)", store.calls)
	}
	res.Release()
	if n, _, _ := mem.IncrementIfBelow(context.Background(), concurrentKey("group-conc", "global:_"), 1, time.Minute); n != 0 {
		t.Errorf("the concurrent slot was not released: count %d", n)
	}
}

// A corrupt counter is one key's problem: with fail_open, the later rules
// are still checked, and an enforced one still refuses.
func TestEvaluate_CorruptCounterDoesNotSkipLaterRules(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0
		l := newLimiter(b.store, true, &now)
		broken := rule("broken", LimitRequests, 10, DimGlobal)
		limit := rule("limit", LimitRequests, 1, DimGlobal)
		limit.Position = 1
		for _, epoch := range []int64{t0.Unix(), t0.Unix() - 60} {
			b.corrupt(t, windowKey(broken.CounterGroup, LimitRequests, 60, "global:_", epoch))
		}
		rules := []Rule{broken, limit}
		first := evaluate(t, l, rules, Request{})
		if first.Decision != Allow || first.Headers[HeaderError] != "storage_unavailable" {
			t.Fatalf("first: %+v", first)
		}
		if res := evaluate(t, l, rules, Request{}); res.Decision != Refuse || res.RefusedBy.RuleName != "limit" {
			t.Errorf("the later enforced rule was skipped: %+v", res)
		}
	})
}

// countingStore counts the counter operations and fails them after the
// first failAfter (decrements, the release, always pass through).
type countingStore struct {
	Store
	calls, failAfter int
}

func (c *countingStore) fail() bool { c.calls++; return c.calls > c.failAfter }

func (c *countingStore) EvalSlidingWindow(ctx context.Context, cur, prev string, w int, now int64, d int, ttl time.Duration) (int, error) {
	if c.fail() {
		return 0, errors.New("store down")
	}
	return c.Store.EvalSlidingWindow(ctx, cur, prev, w, now, d, ttl)
}

func (c *countingStore) IncrementIfBelow(ctx context.Context, key string, limit int, ttl time.Duration) (int, bool, error) {
	if c.fail() {
		return 0, false, errors.New("store down")
	}
	return c.Store.IncrementIfBelow(ctx, key, limit, ttl)
}

func TestEvaluate_ShadowBreach(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	r := rule("shadow", LimitRequests, 1, DimGlobal)
	r.Action = ActionLog
	res := evaluate(t, l, []Rule{r}, Request{})
	if res.Decision != Allow || res.Headers != nil {
		t.Errorf("under the limit, only a shadow rule: %+v", res)
	}
	res = evaluate(t, l, []Rule{r}, Request{})
	if res.Decision != Allow || res.Headers[HeaderShadowBreach] != "shadow" {
		t.Fatalf("got %+v", res)
	}
	for _, h := range []string{HeaderLimit, HeaderRemaining, HeaderReset} {
		if _, ok := res.Headers[h]; ok {
			t.Errorf("a shadow rule set %s", h)
		}
	}
}

// With enforced and shadow rules, the limit headers come from the enforced
// rules only, even when a shadow rule has less left.
func TestEvaluate_LimitHeadersFromEnforcedRulesOnly(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	shadow := rule("shadow", LimitRequests, 1, DimGlobal)
	shadow.Action = ActionLog
	enforced := rule("enforced", LimitRequests, 10, DimGlobal)
	evaluate(t, l, []Rule{shadow, enforced}, Request{})
	res := evaluate(t, l, []Rule{shadow, enforced}, Request{})
	if res.Headers[HeaderShadowBreach] != "shadow" {
		t.Errorf("shadow breach header %v", res.Headers)
	}
	if res.Headers[HeaderLimit] != "10" || res.Headers[HeaderRemaining] != "8" {
		t.Errorf("limit headers %v, want the enforced rule's 10 / 8", res.Headers)
	}
}

// The first enforced breach refuses; a logged breach before it does not.
func TestEvaluate_FirstEnforcedBreachRefuses(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	shadow := rule("shadow", LimitRequests, 1, DimGlobal)
	shadow.Action = ActionLog
	a := rule("a", LimitRequests, 1, DimGlobal)
	a.Position = 1
	b := rule("b", LimitRequests, 1, DimGlobal)
	b.Position = 2
	rules := []Rule{b, a, shadow}
	evaluate(t, l, rules, Request{})
	res := evaluate(t, l, rules, Request{})
	if res.Decision != Refuse || res.RefusedBy.RuleName != "a" {
		t.Errorf("got %+v", res)
	}
}

func TestEvaluate_MostRestrictiveHeaders(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	wide := rule("wide", LimitRequests, 100, DimGlobal)
	tight := rule("tight", LimitRequests, 5, DimGlobal)
	res := evaluate(t, l, []Rule{wide, tight}, Request{})
	if res.Headers[HeaderLimit] != "5" || res.Headers[HeaderRemaining] != "4" {
		t.Errorf("headers %v", res.Headers)
	}
}

func TestEvaluate_TokenRule(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0.Add(10 * time.Second)
		l := newLimiter(b.store, true, &now)
		rules := []Rule{rule("tpm", LimitTokens, 1000, DimAppID)}
		req := Request{AppID: 1}

		res := evaluate(t, l, rules, req)
		if res.Decision != Allow || len(res.TokenRefs) != 1 {
			t.Fatalf("got %+v", res)
		}
		// A token rule counts nothing for the request itself
		if res.Headers[HeaderRemaining] != "1000" {
			t.Errorf("remaining %s", res.Headers[HeaderRemaining])
		}
		if err := res.AddTokens(context.Background(), 600); err != nil {
			t.Fatal(err)
		}
		res = evaluate(t, l, rules, req)
		if res.Decision != Allow || res.Headers[HeaderRemaining] != "400" {
			t.Fatalf("after 600 tokens: %+v", res)
		}
		if err := res.AddTokens(context.Background(), 400); err != nil {
			t.Fatal(err)
		}
		if res := evaluate(t, l, rules, req); res.Decision != Refuse {
			t.Errorf("1000 tokens used, got %v", res.Decision)
		}
		// Other apps are not affected; no tokens add nothing
		other := evaluate(t, l, rules, Request{AppID: 2})
		if other.Decision != Allow || other.AddTokens(context.Background(), 0) != nil {
			t.Error("app 2")
		}
		var nilResult *Result
		if nilResult.AddTokens(context.Background(), 5) != nil {
			t.Error("nil result")
		}
	})
}

func TestTokenTotal(t *testing.T) {
	if got := TokenTotal(100, 50, 180); got != 180 {
		t.Errorf("vendor total: %d", got)
	}
	if got := TokenTotal(30, 70, 0); got != 100 {
		t.Errorf("fallback to input+output: %d", got)
	}
	if got := TokenTotal(30, 70, 60); got != 100 {
		t.Errorf("a total below input+output counts input+output: %d", got)
	}
	if got := TokenTotal(0, 0, 0); got != 0 {
		t.Errorf("no usage: %d", got)
	}
	if TokensUsedHeader(0) != "" || TokensUsedHeader(42) != "42" {
		t.Error("TokensUsedHeader")
	}
}

// Tokens of a response that ends after the bucket boundary go to the bucket
// that was current when the request was checked, as the plugin added them.
func TestEvaluate_TokensAfterTheBucketBoundary(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0.Add(50 * time.Second)
		l := newLimiter(b.store, true, &now)
		rules := []Rule{rule("tpm", LimitTokens, 1000, DimGlobal)}

		res := evaluate(t, l, rules, Request{})
		if res.Decision != Allow {
			t.Fatalf("got %+v", res)
		}
		// The response ends in the next bucket; cancelled request context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := res.AddTokens(ctx, 600); err != nil {
			t.Fatal(err)
		}
		// Read the buckets directly: the check-time bucket holds the 600, the
		// next one nothing
		if n, err := b.store.EvalSlidingWindow(context.Background(), windowKey("group-tpm", LimitTokens, 60, "global:_", t0.Unix()), "unused", 60, t0.Unix()+59, 0, time.Minute); err != nil || n != 600 {
			t.Errorf("check-time bucket: %d, %v; want 600", n, err)
		}
		if n, err := b.store.EvalSlidingWindow(context.Background(), windowKey("group-tpm", LimitTokens, 60, "global:_", t0.Unix()+60), "unused2", 60, t0.Unix()+60, 0, time.Minute); err != nil || n != 0 {
			t.Errorf("next bucket: %d, %v; want 0", n, err)
		}
		// Seen from the next bucket, the previous one weighs in
		now = t0.Add(90 * time.Second) // weight (60-30)/60 = 0.5 → 300 counted
		if res := evaluate(t, l, rules, Request{}); res.Headers[HeaderRemaining] != "700" {
			t.Errorf("remaining %s, want 700", res.Headers[HeaderRemaining])
		}
	})
}

// Rules with the same counter group share a counter across LLMs.
func TestEvaluate_CounterGroupSharing(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0
		l := newLimiter(b.store, true, &now)
		onA := rule("imported", LimitRequests, 2, DimAppID)
		onB := onA // the same plugin rule copied onto LLM B
		other := rule("own", LimitRequests, 2, DimAppID)

		evaluate(t, l, []Rule{onA}, Request{AppID: 1, LLMSlug: "llm-a"})
		evaluate(t, l, []Rule{onB}, Request{AppID: 1, LLMSlug: "llm-b"})
		if evaluate(t, l, []Rule{onB}, Request{AppID: 1, LLMSlug: "llm-b"}).Decision != Refuse {
			t.Error("same counter group on two LLMs does not share the counter")
		}
		if evaluate(t, l, []Rule{other}, Request{AppID: 1, LLMSlug: "llm-b"}).Decision != Allow {
			t.Error("a different counter group shares the counter")
		}
	})
}

// One counter group on two LLMs shares a counter only between rules that
// count the same thing over the same window: tokens are not requests, and a
// 10 s bucket is not a 60 s one, though their epochs coincide.
func TestEvaluate_CounterGroupKeyedByTypeAndWindow(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		now := t0.Add(5 * time.Second)
		l := newLimiter(b.store, true, &now)

		requests := rule("x", LimitRequests, 5, DimGlobal)
		tokens := rule("x", LimitTokens, 100000, DimGlobal) // same group
		res := evaluate(t, l, []Rule{tokens}, Request{LLMSlug: "b"})
		if err := res.AddTokens(context.Background(), 600); err != nil {
			t.Fatal(err)
		}
		if res := evaluate(t, l, []Rule{requests}, Request{LLMSlug: "a"}); res.Decision != Allow || res.Headers[HeaderRemaining] != "4" {
			t.Errorf("tokens counted as requests: %+v", res)
		}

		long := rule("y", LimitRequests, 3, DimGlobal)
		short := long // same group
		short.WindowSeconds = 10
		short.LimitValue = 1000
		for i := 0; i < 3; i++ {
			evaluate(t, l, []Rule{short}, Request{LLMSlug: "b"})
		}
		if res := evaluate(t, l, []Rule{long}, Request{LLMSlug: "a"}); res.Decision != Allow || res.Headers[HeaderRemaining] != "2" {
			t.Errorf("a 10 s window shares the 60 s bucket: %+v", res)
		}
	})
}

// Rules with different windows count independently.
func TestEvaluate_PerRuleWindows(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	short := rule("short", LimitRequests, 2, DimGlobal)
	short.WindowSeconds = 10
	long := rule("long", LimitRequests, 3, DimGlobal)
	long.WindowSeconds = 3600
	rules := []Rule{short, long}

	evaluate(t, l, rules, Request{})
	evaluate(t, l, rules, Request{})
	res := evaluate(t, l, rules, Request{})
	if res.Decision != Refuse || res.RefusedBy.RuleName != "short" {
		t.Fatalf("got %+v", res)
	}
	// Two 10 s windows later the short rule admits again; the hour does not
	now = t0.Add(20 * time.Second)
	res = evaluate(t, l, rules, Request{})
	if res.Decision != Allow {
		t.Fatalf("short window passed, got %+v", res)
	}
	if res.Headers[HeaderLimit] != "3" || res.Headers[HeaderRemaining] != "0" {
		t.Errorf("the hour rule is the most restrictive now: %v", res.Headers)
	}
	if res := evaluate(t, l, rules, Request{}); res.Decision != Refuse || res.RefusedBy.RuleName != "long" {
		t.Errorf("hour rule: %+v", res)
	}
}

func TestEvaluate_ModelsFilter(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	forA := rule("model-a", LimitRequests, 1, DimGlobal)
	forA.Models = []string{"model-a"}
	evaluate(t, l, []Rule{forA}, Request{Model: "model-a"})
	if evaluate(t, l, []Rule{forA}, Request{Model: "model-b"}).Decision != Allow {
		t.Error("a rule for model A applied to model B")
	}
	if evaluate(t, l, []Rule{forA}, Request{Model: "model-a"}).Decision != Refuse {
		t.Error("a rule for model A did not apply to model A")
	}

	all := rule("all", LimitRequests, 1, DimGlobal)
	evaluate(t, l, []Rule{all}, Request{Model: "model-a"})
	if evaluate(t, l, []Rule{all}, Request{Model: "model-b"}).Decision != Refuse {
		t.Error("an empty models filter does not cover every model")
	}
}

// llm_slug keys by the LLM, model by the requested model.
func TestEvaluate_LLMSlugAndModelDimensions(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	byModel := rule("by-model", LimitRequests, 1, DimModel)
	evaluate(t, l, []Rule{byModel}, Request{LLMSlug: "llm", Model: "m1"})
	if evaluate(t, l, []Rule{byModel}, Request{LLMSlug: "llm", Model: "m2"}).Decision != Allow {
		t.Error("model dimension: m2 shares m1's counter")
	}
	if evaluate(t, l, []Rule{byModel}, Request{LLMSlug: "llm", Model: "m1"}).Decision != Refuse {
		t.Error("model dimension: m1 not counted")
	}

	bySlug := rule("by-slug", LimitRequests, 1, DimLLMSlug)
	evaluate(t, l, []Rule{bySlug}, Request{LLMSlug: "llm", Model: "m1"})
	if evaluate(t, l, []Rule{bySlug}, Request{LLMSlug: "llm", Model: "m2"}).Decision != Refuse {
		t.Error("llm_slug dimension: models of one LLM do not share the counter")
	}
	if evaluate(t, l, []Rule{bySlug}, Request{LLMSlug: "other", Model: "m1"}).Decision != Allow {
		t.Error("llm_slug dimension: another LLM shares the counter")
	}
}

// A per-app override: a match rule for app 1 and a general rule for all.
func TestEvaluate_MatchOverride(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	vip := rule("vip", LimitRequests, 3, DimAppID)
	vip.Match = map[string]string{DimAppID: "1"}
	general := rule("general", LimitRequests, 1, DimUserID)
	general.Match = map[string]string{DimAppID: "2"}
	rules := []Rule{vip, general}

	for i := 0; i < 3; i++ {
		if evaluate(t, l, rules, Request{AppID: 1, UserID: 9}).Decision != Allow {
			t.Fatalf("app 1 request %d refused", i+1)
		}
	}
	if evaluate(t, l, rules, Request{AppID: 1, UserID: 9}).Decision != Refuse {
		t.Error("app 1 over its limit")
	}
	evaluate(t, l, rules, Request{AppID: 2, UserID: 9})
	if evaluate(t, l, rules, Request{AppID: 2, UserID: 9}).Decision != Refuse {
		t.Error("app 2 over its limit")
	}
	// A rule whose dimension the request lacks is skipped
	if evaluate(t, l, rules, Request{AppID: 2}).Decision != Allow {
		t.Error("a request without a user was limited by a user rule")
	}
}

func TestEvaluate_DisabledRuleSkipped(t *testing.T) {
	now := t0
	l := newLimiter(NewMemoryStore(), true, &now)
	r := rule("off", LimitRequests, 1, DimGlobal)
	r.Enabled = false
	for i := 0; i < 3; i++ {
		if res := evaluate(t, l, []Rule{r}, Request{}); res.Decision != Allow || res.Headers != nil {
			t.Fatalf("got %+v", res)
		}
	}
}

func TestInfoRemaining(t *testing.T) {
	if r := (Info{Limit: 100, Current: 60}).Remaining(); r != 40 {
		t.Errorf("got %d", r)
	}
	if r := (Info{Limit: 100, Current: 60, Counted: 1}).Remaining(); r != 39 {
		t.Errorf("got %d", r)
	}
	if r := (Info{Limit: 100, Current: 150}).Remaining(); r != 0 {
		t.Errorf("floored: got %d", r)
	}
}

func TestRefusalHeaders_RetryAfterAtLeastOne(t *testing.T) {
	h := refusalHeaders(Info{Limit: 5, ResetAt: t0}, t0.Add(time.Second))
	if h[HeaderRetryAfter] != "1" {
		t.Errorf("Retry-After %s", h[HeaderRetryAfter])
	}
}
