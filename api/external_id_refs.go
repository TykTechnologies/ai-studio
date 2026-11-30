package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// refuseApplyOnlyRefs answers 400 when a POST or PATCH /{resource} body
// sends one of attrs: relationship references by external_id that only
// PUT /{resource}/by-external-id/{external_id} sets. Without the check
// those endpoints would drop them silently (midsommar-clean-p8a.79/.80).
// It reports whether the request may go on.
func refuseApplyOnlyRefs(c *gin.Context, resource string, attrs ...string) bool {
	var probe struct {
		Data struct {
			Attributes map[string]interface{} `json:"attributes"`
		} `json:"data"`
	}
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return false
	}
	for _, attr := range attrs {
		if _, sent := probe.Data.Attributes[attr]; sent {
			simpleError(c, http.StatusBadRequest, "Bad Request",
				attr+" is set by PUT /"+resource+"/by-external-id/{external_id}; POST and PATCH /"+resource+" do not set it")
			return false
		}
	}
	return true
}
