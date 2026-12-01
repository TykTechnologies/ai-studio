package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// Helpers the by-external-id adopters share (external_id.go is the
// framework): relationship ids given by external_id or by id, checked
// before anything is written, and the external_id errors of POST and PATCH.

// externalIDsAttrProbe reads the attributes of a body as raw values.
type externalIDsAttrProbe struct {
	Data struct {
		Attributes map[string]json.RawMessage `json:"attributes"`
	} `json:"data"`
}

// resolveExternalIDsAttr reads the list of external_ids in
// data.attributes.<attr> (e.g. filter_external_ids) from the body (bound
// with ShouldBindBodyWith) and resolves it to ids of kind, in the given
// order, before anything is written. present is false when the body does
// not have it. numericSent says the body also gives the relationship by id:
// both is a 400. It writes the response (400, or 422 naming the unknown
// external_ids) and returns ok false on a failure.
func (a *API) resolveExternalIDsAttr(c *gin.Context, attr string, kind services.ExternalKind, numericSent bool) (ids []uint, present, ok bool) {
	var probe externalIDsAttrProbe
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false, false
	}
	raw, present := probe.Data.Attributes[attr]
	if !present {
		return nil, false, true
	}
	var refs []string
	if err := json.Unmarshal(raw, &refs); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", attr+" must be a list of external_ids")
		return nil, true, false
	}
	if numericSent {
		simpleError(c, http.StatusBadRequest, "Bad Request", "send the relationship by id or by "+attr+", not both")
		return nil, true, false
	}
	ids, err := services.ResolveExternalIDs(a.service.DB, kind, refs)
	if err != nil {
		a.writeExternalIDError(c, kind, "", err)
		return nil, true, false
	}
	return ids, true, true
}

// requireLiveIDs answers 422, naming the missing ones, when a relationship
// given by id names objects of kind that do not exist (or are deleted)
// (services.RequireLiveIDs), so a write refuses it before anything is
// written, like an unknown external_id. It reports whether the request may
// go on.
func (a *API) requireLiveIDs(c *gin.Context, kind services.ExternalKind, ids []uint) bool {
	if err := services.RequireLiveIDs(a.service.DB, kind, ids); err != nil {
		a.writeExternalIDError(c, kind, "", err)
		return false
	}
	return true
}

// externalRefWriteError reports whether a POST or PATCH write failed on the
// external_id (invalid, taken, immutable): writeExternalIDError answers it.
func externalRefWriteError(err error) bool {
	return errors.Is(err, models.ErrInvalidExternalID) || errors.Is(err, models.ErrInvalidManagedBy) ||
		errors.Is(err, models.ErrExternalIDImmutable) || models.IsUniqueViolation(err)
}

// numericIDsAttr reads a list of ids in data.attributes.<attr> (a
// relationship given by id), present false when the body does not have it.
func numericIDsAttr(c *gin.Context, attr string) (ids []uint, present, ok bool) {
	var probe externalIDsAttrProbe
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false, false
	}
	raw, present := probe.Data.Attributes[attr]
	if !present {
		return nil, false, true
	}
	if err := json.Unmarshal(raw, &ids); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", attr+" must be a list of ids")
		return nil, true, false
	}
	return ids, true, true
}
