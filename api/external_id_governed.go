package api

import (
	"encoding/json"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/gin-gonic/gin"
)

// externalIDMetaKey holds the top-level meta of a by-external-id PUT
// response (externalIDRoutes.put): a governed metadata write error, as POST
// and PATCH answer it.
const externalIDMetaKey = "external_id.meta"

// applyGovernedMetadata stores the governed metadata (Enterprise) of a PUT
// by external_id, like persistGovernedMetadata does for POST and PATCH, but
// only when values differ from the stored record: a no-op apply writes
// nothing (no record, audit entry or event). A failed write is reported in
// the response meta (externalIDMetaKey), as POST and PATCH report it. nil
// values leave the record alone.
func (a *API) applyGovernedMetadata(c *gin.Context, objectType, objectID string, values *map[string]interface{}) {
	if values == nil || !governed_metadata.IsEnterpriseAvailable() {
		return
	}
	rec, err := a.governedMetadata().GetObjectMetadata(objectType, objectID)
	if err == nil && rec != nil && sameJSON(map[string]interface{}(rec.Values), *values) {
		return
	}
	if err != nil && !errors.Is(err, governed_metadata.ErrNotFound) {
		logger.Warnf("governed metadata for %s/%s not read: %v", objectType, objectID, err)
		c.Set(externalIDMetaKey, gin.H{"governed_metadata_error": gin.H{"code": "metadata_write_failed",
			"detail": "the stored governed metadata could not be read; it was not written"}})
		return
	}
	if rec == nil && len(*values) == 0 {
		return // nothing stored, nothing asked for
	}
	if meta := a.persistGovernedMetadata(c, objectType, objectID, values); meta != nil {
		c.Set(externalIDMetaKey, meta)
	}
}

// sameJSON reports whether a and b encode to the same JSON (maps sorted by
// key, numbers as decoded from JSON). The stored values come back from a
// JSON column and the requested ones from a request body, so their Go types
// can differ where the JSON does not (an int and a float64 of the same
// number); comparing the encodings is the comparison that matters, and the
// maps are small.
func sameJSON(a, b interface{}) bool {
	ja, err := json.Marshal(a)
	if err != nil {
		logger.Warnf("governed metadata comparison: stored values do not encode: %v", err)
		return false
	}
	jb, err := json.Marshal(b)
	if err != nil {
		logger.Warnf("governed metadata comparison: requested values do not encode: %v", err)
		return false
	}
	return string(ja) == string(jb)
}
