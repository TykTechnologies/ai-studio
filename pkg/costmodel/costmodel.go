// Package costmodel estimates what a recorded session costs, and what it
// would have cost with its request bodies changed, without calling a vendor.
//
// Tokens are counted by an estimator. Which of them the vendor would serve
// from its prompt cache follows from the prefix each request shares with the
// one before it (TurnUsage), and the result is priced with the gateway's own
// formula (models.ChatRecordCostTTL). Results are estimates: use them to
// compare two versions of the same session, not as a bill.
//
// It is ported from the Prompt Compressor plugin (internal/eval and
// compress/tokens.go in ai-studio-community-plugins) and gives the same
// results on the plugin's session fixtures (testdata/README.md).
package costmodel

import (
	"bytes"
	"context"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// Usage is the billed token split of one or more requests, with the cache
// tokens apart from the uncached input.
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheWrite int `json:"cache_write"`
	// CacheWrite1h is the part of CacheWrite written with the 1 hour TTL;
	// CacheWrite includes it.
	// TurnUsage never sets it: it models every write as a 5 minute one.
	CacheWrite1h int `json:"cache_write_1h"`
	CacheRead    int `json:"cache_read"`
}

// Add returns u + o.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		Input:        u.Input + o.Input,
		Output:       u.Output + o.Output,
		CacheWrite:   u.CacheWrite + o.CacheWrite,
		CacheWrite1h: u.CacheWrite1h + o.CacheWrite1h,
		CacheRead:    u.CacheRead + o.CacheRead,
	}
}

// PromptTotal is every input-side token: uncached, written and read.
func (u Usage) PromptTotal() int { return u.Input + u.CacheWrite + u.CacheRead }

// CacheReadShare is the share of input-side tokens served from cache.
func (u Usage) CacheReadShare() float64 {
	if u.PromptTotal() == 0 {
		return 0
	}
	return float64(u.CacheRead) / float64(u.PromptTotal())
}

// Cost is what u costs at p, in units of p.Currency. It is what the gateway
// records for the same usage, including its rule that an unset cache price
// on OpenAI and Google bills at the input price.
func Cost(p models.ModelPrice, u Usage) float64 {
	return models.ChatRecordCostTTL(p.Vendor, p.CPT, p.CPIT, p.CacheWritePT, p.CacheWrite1hPT, p.CacheReadPT,
		u.Input, u.Output, u.CacheWrite, u.CacheWrite1h, u.CacheRead) / 10000
}

// CacheRule is how a vendor's prompt cache treats a request.
type CacheRule struct {
	// MinTokens is the shortest prefix the vendor caches; 0 means it has no
	// prompt cache.
	MinTokens int
	// Step rounds a cached prefix down (OpenAI caches in 128-token steps
	// after the first 1024).
	Step int
	// Explicit vendors cache only up to client breakpoints (cache_control,
	// cachePoint) and bill the newly written part as cache writes; implicit
	// ones cache every long prefix automatically and charge no write.
	Explicit bool
}

// CacheRuleFor is the rule for a request format (segments.Format*), the same
// for all its models, though vendors set some models' minimum higher. A
// format without a known prompt cache gets the zero rule: nothing is cached.
func CacheRuleFor(format string) CacheRule {
	switch strings.ToLower(format) {
	case segments.FormatAnthropic, segments.FormatBedrock:
		return CacheRule{MinTokens: 1024, Explicit: true}
	case segments.FormatOpenAI, segments.FormatOpenAIResponses:
		return CacheRule{MinTokens: 1024, Step: 128}
	case segments.FormatGoogleAI, segments.FormatVertex:
		return CacheRule{MinTokens: 1024}
	}
	return CacheRule{}
}

// TurnUsage models the usage of one request of a session: the whole prefix it
// shares byte for byte with the previous request counts as read from cache.
//
// tokens is the request's input token count and shared that of the prefix it
// shares with the previous request (0 on the first). explicit says the body
// carries cache breakpoints; an explicit vendor caches nothing without them.
// For an explicit vendor the rest of the request counts as a cache write.
//
// Where the breakpoints are makes no difference, only whether there are any.
// That fits clients that move the last one to the newest message every turn.
// The vendor caches only up to the last breakpoint, so for a session marked
// on the system prompt alone both reads and writes come out too high: the
// history after it is really uncached input every turn. Nor does it know when
// cache entries expire, or whether the previous request had a breakpoint: the
// first marked request after unmarked ones counts the shared prefix as read,
// though the vendor would have to write it first.
func TurnUsage(rule CacheRule, tokens, shared int, explicit bool, output int) Usage {
	u := Usage{Output: output}
	if rule.MinTokens == 0 || (rule.Explicit && !explicit) {
		u.Input = tokens
		return u
	}
	read := 0
	if shared >= rule.MinTokens {
		read = shared
		if rule.Step > 0 {
			read = rule.MinTokens + (shared-rule.MinTokens)/rule.Step*rule.Step
		}
	}
	read = min(read, tokens)
	u.CacheRead = read
	if rule.Explicit && tokens > read && tokens >= rule.MinTokens {
		u.CacheWrite = tokens - read
	} else {
		u.Input = tokens - read
	}
	return u
}

// Tokenizer counts a text's tokens.
type Tokenizer interface {
	// Name says how the count is made, to show beside the results.
	Name() string
	Count(text string) int
}

// Turn is one request of a session.
type Turn struct {
	// Body is the request body as the client sent it.
	Body []byte
	// OutputTokens is the length of the response.
	OutputTokens int
}

// Session is the requests of one conversation, oldest first.
type Session struct {
	// Format is the request format (segments.Format*). It picks the cache
	// rule. To project onto another vendor, set that vendor's format and
	// leave the bodies as they are.
	Format string
	// Chained: the vendor keeps the history (previous_response_id) and each
	// request carries only the new items, so no prefix is shared.
	Chained bool
	Turns   []Turn
}

// Rewrite returns the body to send instead of body. It must be a pure
// function of its input, as anything else would lose the prompt cache in
// production too.
type Rewrite func(body []byte) ([]byte, error)

// Projection is what a session is estimated to use and cost.
type Projection struct {
	// TokensBefore and TokensAfter are the input tokens over all turns, as
	// recorded and as rewritten.
	TokensBefore int     `json:"tokens_before"`
	TokensAfter  int     `json:"tokens_after"`
	Usage        Usage   `json:"usage"`
	Cost         float64 `json:"cost"`
	// FailedTurns are the turns whose rewrite failed; they are counted with
	// their recorded body, so with any the projection is not the rewrite's
	// alone.
	FailedTurns int `json:"failed_turns"`
}

// Project estimates s at price p. rewrite changes each body first; nil
// leaves them as recorded, which gives the baseline to compare with.
//
// It counts the whole JSON body as text, so inline images and files count for
// far more than the vendor bills.
//
// A long session can take seconds. Project checks ctx before each turn and
// returns its error with no projection once it is done. It sets no limit on
// the size of a session: that is for the caller to do.
func Project(ctx context.Context, s Session, p models.ModelPrice, tk Tokenizer, rewrite Rewrite) (Projection, error) {
	var r Projection
	rule := CacheRuleFor(s.Format)
	var prev []byte
	prevTokens := 0
	for i, turn := range s.Turns {
		if err := ctx.Err(); err != nil {
			return Projection{}, err
		}
		body := turn.Body
		if rewrite != nil {
			if out, err := rewrite(turn.Body); err == nil {
				body = out
			} else {
				r.FailedTurns++
			}
		}
		tokens := tk.Count(string(body))
		before := tokens
		if !bytes.Equal(body, turn.Body) {
			before = tk.Count(string(turn.Body))
		}
		r.TokensBefore += before
		r.TokensAfter += tokens
		explicit := rule.Explicit && hasBreakpoint(body)
		shared := 0
		if i > 0 && !s.Chained && rule.MinTokens > 0 && explicit == rule.Explicit { // else TurnUsage ignores it
			switch n := commonPrefix(prev, body); n {
			case len(body):
				shared = tokens
			case len(prev):
				shared = prevTokens
			default:
				shared = tk.Count(string(body[:n]))
			}
		}
		r.Usage = r.Usage.Add(TurnUsage(rule, tokens, shared, explicit, turn.OutputTokens))
		prev, prevTokens = body, tokens
	}
	r.Cost = Cost(p, r.Usage)
	return r, nil
}

// hasBreakpoint reports whether body carries a cache breakpoint, in either
// shape that has them: a session projected onto another vendor keeps its
// recorded bodies. A body that cannot be read has none.
func hasBreakpoint(body []byte) bool {
	for _, format := range []string{segments.FormatAnthropic, segments.FormatBedrock} {
		if bps, err := segments.CacheBreakpoints(format, body); err == nil && len(bps) > 0 {
			return true
		}
	}
	return false
}

func commonPrefix(a, b []byte) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}
