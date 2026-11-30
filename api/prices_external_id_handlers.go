package api

import (
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// modelPriceExternalIDRoutes are the by-external-id routes of model prices,
// the reference adopter of the external_id API framework (external_id.go):
//
//	PUT    /model-prices/by-external-id/{external_id}  create or update
//	GET    /model-prices/by-external-id/{external_id}
//	DELETE /model-prices/by-external-id/{external_id}
//
// The body of PUT is the create input (POST /model-prices) and replaces
// every price attribute (an omitted price is 0). A PUT never adopts an
// existing price of the same model and vendor: that is a 409 naming it,
// and PATCH /model-prices/{id} with an external_id adopts it.
func (a *API) modelPriceExternalIDRoutes() externalIDRoutes[models.ModelPrice] {
	return externalIDRoutes[models.ModelPrice]{
		resource: "model-prices",
		kind:     services.ExternalKindModelPrice,
		decode: func(c *gin.Context) (*models.ModelPrice, bool) {
			var input ModelPriceInput
			if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
				simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
				return nil, false
			}
			if title, detail := modelPriceInputProblem(&input); title != "" {
				simpleError(c, http.StatusBadRequest, title, detail)
				return nil, false
			}
			attrs := input.Data.Attributes
			return services.ModelPriceSpec{
				ModelName: attrs.ModelName, Vendor: attrs.Vendor, CPT: attrs.CPT, CPIT: attrs.CPIT,
				CacheWritePT: attrs.CacheWritePT, CacheReadPT: attrs.CacheReadPT, Currency: attrs.Currency,
				CacheWrite1hPT: attrs.CacheWrite1hPT,
			}.ModelPrice(), true
		},
		apply: func(c *gin.Context, extID string, desired *models.ModelPrice, managedBy string) (services.ApplyResult[models.ModelPrice], error) {
			return services.Apply(c.Request.Context(), a.service.DB, a.service.ModelPriceApplyAdapter(), extID, desired,
				services.ApplyOptions[models.ModelPrice]{ManagedBy: managedBy})
		},
		load: func(c *gin.Context, id uint) (*models.ModelPrice, error) {
			return a.service.GetModelPriceByID(id)
		},
		remove: func(c *gin.Context, p *models.ModelPrice) error {
			return a.service.DeleteModelPrice(p.ID)
		},
		serialize: func(p *models.ModelPrice) interface{} { return serializeModelPrice(p) },
		idOf:      func(p *models.ModelPrice) uint { return p.ID },
		updatedAt: func(p *models.ModelPrice) time.Time { return p.UpdatedAt },
	}
}
