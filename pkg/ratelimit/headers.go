package ratelimit

import (
	"strconv"
	"time"
)

// Header names set on client responses.
const (
	HeaderLimit        = "X-RateLimit-Limit"
	HeaderRemaining    = "X-RateLimit-Remaining"
	HeaderReset        = "X-RateLimit-Reset"
	HeaderRetryAfter   = "Retry-After"
	HeaderShadowBreach = "X-RateLimit-Shadow-Breach"
	HeaderError        = "X-RateLimit-Error"
	HeaderTokensUsed   = "X-RateLimit-Tokens-Used"
)

// storageUnavailable is X-RateLimit-Error's value when a counter could not
// be read or written and fail_open let the request through.
const storageUnavailable = "storage_unavailable"

// Info is the state of one evaluated rule.
type Info struct {
	RuleName  string
	LimitType LimitType
	Limit     int
	// Current is the count before this request.
	Current int
	// Counted is what this request added to it: 1 for a request or a
	// concurrent slot, 0 for a token rule, whose tokens are known only when
	// the response is.
	Counted int
	Action  Action
	ResetAt time.Time
}

// Remaining is what is left of the limit once this request is counted,
// floored at 0: with a limit of N the first allowed request has N-1 left and
// the last has 0.
func (i Info) Remaining() int {
	if rem := i.Limit - i.Current - i.Counted; rem > 0 {
		return rem
	}
	return 0
}

// mostRestrictiveHeaders sets the limit headers of the enforced rule with
// the least remaining. It sets nothing for no rules (only shadow rules
// matched).
func mostRestrictiveHeaders(h map[string]string, infos []Info) {
	if len(infos) == 0 {
		return
	}
	best := infos[0]
	for _, info := range infos[1:] {
		if info.Remaining() < best.Remaining() {
			best = info
		}
	}
	h[HeaderLimit] = strconv.Itoa(best.Limit)
	h[HeaderRemaining] = strconv.Itoa(best.Remaining())
	h[HeaderReset] = strconv.FormatInt(best.ResetAt.Unix(), 10)
}

// refusalHeaders are the headers of a 429 for a breach of info's rule.
func refusalHeaders(info Info, now time.Time) map[string]string {
	retryAfter := int(info.ResetAt.Sub(now).Seconds())
	if retryAfter < 1 {
		retryAfter = 1
	}
	return map[string]string{
		HeaderLimit:      strconv.Itoa(info.Limit),
		HeaderRemaining:  "0",
		HeaderReset:      strconv.FormatInt(info.ResetAt.Unix(), 10),
		HeaderRetryAfter: strconv.Itoa(retryAfter),
	}
}

// TokensUsedHeader is X-RateLimit-Tokens-Used's value for a buffered
// response, or "" when the response used no tokens.
func TokensUsedHeader(total int) string {
	if total <= 0 {
		return ""
	}
	return strconv.Itoa(total)
}
