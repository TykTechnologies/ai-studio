package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// requireFilterEdition answers 403 in Community Edition, where filters
// cannot be written, and reports whether the request may go on.
func requireFilterEdition(c *gin.Context) bool {
	if config.IsEnterprise() {
		return true
	}
	c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}{{"Enterprise Feature", "Filter scripting is an Enterprise feature. Visit https://tyk.io/enterprise for more information."}}})
	return false
}

// filterWrite is what the write checks of a filter look at.
type filterWrite struct {
	// Stored is the filter as stored, nil on create.
	Stored *models.Filter
	// Workspace is where the secret references are checked: where a
	// create lands, or the filter's Workspace (or a move's destination).
	Workspace uint
	// Input is the requested attributes; the check replaces a redacted
	// connection secret in it with the stored one (RestoreFrom).
	Input *FilterInputAttributes
	// RestoreFrom is the stored config a redacted connection secret
	// stands for: the stored filter's on PATCH, nil where there is
	// nothing to stand for (create, and a PUT by external_id, which sets
	// the value).
	RestoreFrom map[string]interface{}
}

// checkFilterWrite runs the checks every write of a filter makes, whichever
// endpoint writes it (POST and PATCH /filters, PUT
// /filters/by-external-id/...), so a check added here applies to all of
// them: the attributes every kind needs, the redaction placeholder, $SECRET/
// references in the guardrail connection, and allow_internal_host
// (administrators). It returns the new connection's credential fields (for
// a move's check). It writes the response and returns false when the write
// is refused.
func (a *API) checkFilterWrite(c *gin.Context, w filterWrite) (map[string]string, bool) {
	if msg := validateFilterInput(FilterInput{Data: struct {
		Type       string                `json:"type"`
		Attributes FilterInputAttributes `json:"attributes"`
	}{Attributes: *w.Input}}); msg != "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", msg)
		return nil, false
	}
	restored, err := restoreRedactedConnection(w.RestoreFrom, w.Input.Config)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	w.Input.Config = restored

	var storedConfig map[string]interface{}
	if w.Stored != nil {
		storedConfig = w.Stored.Config
	}
	newConn, ok := a.requireGuardrailSecretRefsIn(c, w.Workspace, storedConfig, w.Input.Config)
	if !ok {
		return nil, false
	}
	allow := guardrailAllowInternalHost(w.Input.Config)
	if _, ok := allowInternalHostUpdate(c, guardrailAllowInternalHost(storedConfig), &allow,
		w.Stored != nil && services.GuardrailInternalHostRetargeted(storedConfig, w.Input.Config)); !ok {
		return nil, false
	}
	return newConn, true
}
