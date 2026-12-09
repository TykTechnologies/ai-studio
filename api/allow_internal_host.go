package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// allowInternalHostUpdate resolves an asset's allow_internal_host (the
// per-asset "Allow internal host" switch, epic w4e) from a request: an
// omitted value (nil) keeps stored; a change needs an administrator
// (IsAdmin), anyone else is answered 403. On create pass stored false. It
// returns the value to save and whether the handler may go on; when it
// returns false the response has been written.
//
// The switch exempts the asset's own hosts, so it does not follow the asset
// to new ones (C-M6): retargeted (the write changes those hosts,
// services.InternalHostRetargeted) with the switch on needs an
// administrator too, and keeps the switch only when the request sets it
// again (an omitted value clears it; the service layer clears it as well).
//
// The switch lets the asset's own hosts be internal addresses, so it is
// never settable by a non-admin, a submission or a plugin (object hooks
// and the plugin service API keep the stored value, and clear it when they
// change the hosts).
func allowInternalHostUpdate(c *gin.Context, stored bool, requested *bool, retargeted bool) (bool, bool) {
	if stored && retargeted {
		if !requireInternalHostAdmin(c, "Only an administrator may change the hosts of an asset whose allow_internal_host is on") {
			return stored, false
		}
		return requested != nil && *requested, true
	}
	if requested == nil || *requested == stored {
		return stored, true
	}
	if !requireInternalHostAdmin(c, "Only an administrator may change allow_internal_host") {
		return stored, false
	}
	return *requested, true
}

// requireInternalHostAdmin answers 403 with detail unless the caller is an
// administrator.
func requireInternalHostAdmin(c *gin.Context, detail string) bool {
	if user, ok := currentUser(c); ok && user.IsAdmin {
		return true
	}
	c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}{{Title: "Forbidden", Detail: detail}}})
	return false
}

// internalHostRequested is the requested switch and whether the request set
// it (false: absent, the stored value is kept).
func internalHostRequested(requested *bool) (bool, bool) {
	if requested == nil {
		return false, false
	}
	return *requested, true
}
