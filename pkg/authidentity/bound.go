package authidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// maxBoundID is the width in bytes of the columns identity values are
// stored in.
const maxBoundID = 255

// MaxPriorActors is how many prior actors are kept of a nested act chain.
const MaxPriorActors = 16

// BoundID is how an issuer or id is stored: at most 255 bytes. A longer
// value keeps its first bytes (on a UTF-8 boundary) and ends in "~" and 16
// hex digits of its SHA-256, so values that share the kept prefix stay
// distinct. Invalid UTF-8 becomes U+FFFD and NUL bytes are dropped first, as
// Postgres refuses both in text.
func BoundID(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if len(s) <= maxBoundID {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "~" + hex.EncodeToString(sum[:8])
	n := maxBoundID - len(suffix)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + suffix
}

// PriorActor is a prior actor as recorded (contract sections 8 and 9).
type PriorActor struct {
	Issuer string `json:"iss,omitempty"`
	ID     string `json:"id"`
}

// PriorActorsJSON is the prior actors as recorded on spans and analytics
// rows: a JSON array, most recent first, without the current actor, of at
// most MaxPriorActors entries with values cut by BoundID; "" for none.
// Information only, never a policy input (R11).
func (c *IdentityContext) PriorActorsJSON() string {
	if c == nil || len(c.PriorActors) == 0 {
		return ""
	}
	prior := c.PriorActors[:min(len(c.PriorActors), MaxPriorActors)]
	out := make([]PriorActor, len(prior))
	for i, p := range prior {
		out[i] = PriorActor{Issuer: BoundID(p.Issuer), ID: BoundID(p.ID)}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}
