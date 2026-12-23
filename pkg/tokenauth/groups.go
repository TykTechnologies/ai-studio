package tokenauth

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
)

// TokenGroups is what a verified token says about its user's groups
// (identity contract R12, TAS-84 znqr.312). The hub and the edges read it
// from the same claims, so they agree on whether the user's groups differ.
type TokenGroups struct {
	// Values are the values of the issuer's groups claim. A token without
	// the claim has none, which gives the issuer's default groups, as at
	// SSO login.
	Values []string
	// Keep: the token has no groups claim and says nothing about the
	// user's groups, so they stay as they are. The identity provider left
	// the groups out as too many (Microsoft Entra ID's overage), or the
	// token names an actor and was made for a delegation.
	Keep bool
	// IssuedAt is the token's iat in Unix seconds; 0 when it has none.
	IssuedAt int64
	// ExpiresAt is its exp, likewise.
	ExpiresAt int64
}

// GroupsOf reads the groups of a validated token's user from claim (a dot
// path), the issuer's groups claim.
func GroupsOf(res *Result, claim string) TokenGroups {
	g := TokenGroups{Values: ClaimTexts(res.Claims, claim), IssuedAt: unixSeconds(res.Claims, "iat"), ExpiresAt: unixSeconds(res.Claims, "exp")}
	if claimAt(res.Claims, claim) == nil {
		g.Keep = groupsLeftOut(res.Claims, claim) || (res.Identity != nil && res.Identity.Actor != nil)
	}
	return g
}

// groupsLeftOut reports whether the claims say that the groups claim was
// left out: _claim_names names it (OpenID Connect distributed claims, which
// Entra uses for a user with too many groups), or hasgroups is true (Entra's
// marker in tokens of the implicit flow).
func groupsLeftOut(claims map[string]any, claim string) bool {
	if names, ok := claims["_claim_names"].(map[string]any); ok {
		if _, ok := names[claim]; ok {
			return true
		}
	}
	switch v := claims["hasgroups"].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}

// unixSeconds is a time claim in Unix seconds, 0 when there is none or it is
// not a positive number.
func unixSeconds(claims map[string]any, name string) int64 {
	var f float64
	switch v := claims[name].(type) {
	case json.Number:
		f, _ = v.Float64()
	case float64:
		f = v
	case int64:
		f = float64(v)
	}
	if !(f >= 1) || f >= math.MaxInt64 {
		return 0
	}
	return int64(f)
}

// MapGroups maps the values of a token's groups claim to Studio group ids,
// as SSO login maps a profile's group field: each value found in mapping
// gives its group; when none is found, defaultGroup (0: none). The result
// is sorted, without repeats, and never nil.
func MapGroups[ID uint | uint32](values []string, mapping map[string]ID, defaultGroup ID) []ID {
	ids := []ID{}
	for _, v := range values {
		if id, ok := mapping[strings.TrimSpace(v)]; ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 && defaultGroup != 0 {
		ids = append(ids, defaultGroup)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
