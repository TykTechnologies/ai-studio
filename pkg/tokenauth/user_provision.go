package tokenauth

import (
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// UserProvisionTopic is the event an edge sends up to the hub (DirUp) when
// a verified token subject has no user there and its issuer has
// just-in-time provisioning on (identity contract R12, TAS-84 znqr.27).
// The hub takes it off the edge's stream before its event bus (the token
// reaches no plugin or other replica), validates the token itself and
// resolves its subject (services.ResolveTokenUser: the user is created,
// its groups set and the creation audited). The link reaches the edges
// with the token binding table once the user has a project member App
// there. Until then the edge refuses the subject with
// subject_not_provisioned; the client retries.
// The edge writes it on its control stream directly, never on its event
// bus, where gateway plugins would see the token; plugins cannot publish
// it (eventbridge.PluginPublishRefusal).
const UserProvisionTopic = eventbridge.TokenUserProvisionTopic

// UserProvisionRequest is UserProvisionTopic's payload: the token whose
// subject the edge has no user for, and the issuer the edge verified it
// against. The hub trusts neither: it validates the token against its own
// configuration of the issuer and reads the subject, email, name and
// groups from the claims it verified. Never logged.
type UserProvisionRequest struct {
	IssuerID uint   `json:"issuer_id"`
	Token    string `json:"token"`
}

// claimAt returns the value at a dot path of claims, or nil.
func claimAt(claims map[string]any, path string) any {
	if path == "" {
		return nil
	}
	if v, ok := claims[path]; ok {
		return v
	}
	var cur any = claims
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[part]; !ok {
			return nil
		}
	}
	return cur
}

// ClaimText is the string at a dot path of claims, or "".
func ClaimText(claims map[string]any, path string) string {
	s, _ := claimAt(claims, path).(string)
	return s
}

// ClaimTexts is the list of strings at a dot path of claims (a string is a
// list of one), or nil.
func ClaimTexts(claims map[string]any, path string) []string {
	switch v := claimAt(claims, path).(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	}
	return nil
}

// UserSubject is the subject of a token's identity context that may be
// resolved to a Studio user (identity contract R12): verified (an asserted
// subject never is) and not the token's client id (a client is never a
// user, whatever the issuer's subject mode). ok is false when the token
// has none.
func UserSubject(id *authidentity.IdentityContext, clientID string) (subject string, ok bool) {
	if id == nil || !id.Subject.Verified() || id.Subject.ID == clientID {
		return "", false
	}
	return id.Subject.ID, true
}
