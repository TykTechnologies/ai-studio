package api

import (
	"errors"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/gin-gonic/gin"
)

// What Tyk or the network says about a key can name hosts, addresses and
// paths. Administrators read it as it is; App owners in the portal get one of
// the texts below.

// portalKeyText is the portal's text for an error about a key.
func portalKeyText(text string) string {
	if text == "" {
		return ""
	}
	if before, _, found := strings.Cut(text, tykmcp.KeyLimitsNote); found && (before == "" || strings.HasPrefix(before, "MCP aggregator: ")) {
		return strings.TrimSpace(portalKeyText(before) + " Not every server of this app is on the key with its own limit. An administrator can see why.")
	}
	var settings []string
	for _, name := range []string{"enable_update_key_by_hash", "enable_delete_key_by_hash"} {
		if strings.Contains(text, name) {
			settings = append(settings, name)
		}
	}
	out := "Tyk refused the request or could not be reached. Try again later, or ask an administrator, who can see the details."
	switch {
	case len(settings) > 0:
		out = "Tyk does not let AI Studio change or delete this key. An administrator can allow it with " + strings.Join(settings, " and ") + " in the Tyk Dashboard's configuration."
	case strings.Contains(text, "cannot decrypt"):
		out = "AI Studio can no longer manage this key. Ask an administrator to delete it in Tyk; rotating gives you a new one."
	case strings.Contains(text, "none of the APIs"):
		out = "None of the servers this key is for exists at Tyk at the moment, so the key could not be switched off."
	}
	for _, on := range []string{"still work", "still be on", "none of the APIs", "cannot decrypt"} {
		if strings.Contains(text, on) {
			return "The key may still work. " + out
		}
	}
	return out
}

// shownError replaces the text of an error, not its kind.
type shownError struct {
	error
	text string
}

func (e shownError) Error() string { return e.text }
func (e shownError) Unwrap() error { return e.error }

// quotesTyk reports whether a text repeats an answer of Tyk: those start with
// the product, the method and the path (client.StatusError in tykmcp).
func quotesTyk(text string) bool {
	return strings.Contains(text, "tyk dashboard ") || strings.Contains(text, "tyk gateway ")
}

// portalMCPErrorResponse is tykMCPErrorResponse for every /common route.
func portalMCPErrorResponse(c *gin.Context, err error, fallback string) {
	tykMCPErrorResponse(c, portalMCPError(err), fallback)
}

// portalMCPError keeps the errors whose text AI Studio wrote itself. An error
// with KeyRefused quotes Tyk (tykmcp.keyRefusedError).
func portalMCPError(err error) error {
	var refused interface{ KeyRefused() bool }
	if errors.As(err, &refused) && refused.KeyRefused() {
		return shownError{err, portalKeyText(err.Error())}
	}
	if errors.Is(err, tykmcp.ErrInvalidBundle) && !strings.Contains(err.Error(), "per_api policy") { // the other texts can name policies
		return shownError{err, "The servers of this app cannot be on one key with the policies they have now. Ask an administrator to change the policies."}
	}
	for _, own := range []error{
		tykmcp.ErrEnterpriseFeature, tykmcp.ErrDisabled, tykmcp.ErrNotFound, tykmcp.ErrNotVisible, tykmcp.ErrConflict,
		tykmcp.ErrInvalidState, tykmcp.ErrInUse, tykmcp.ErrNotBrokerable, tykmcp.ErrCapabilityUnavailable,
		tykmcp.ErrValidation, tykmcp.ErrInvalidBundle,
	} {
		if errors.Is(err, own) && !quotesTyk(err.Error()) {
			return err
		}
	}
	return shownError{err, portalKeyText(err.Error())}
}

// portalCredential is a credential as the portal shows it: drift without its
// detail, which is for administrators.
func portalCredential(c models.MCPCredentialResponse) models.MCPCredentialResponse {
	c.LastError = portalKeyText(c.LastError)
	c.DriftDetail = ""
	return c
}
