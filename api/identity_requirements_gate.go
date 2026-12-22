package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// IdentityRequirementsEdgesError is the 409 of a write that would give a
// resource identity requirements while Microgateways that would receive it
// cannot enforce them: Edges lists those (TAS-123).
type IdentityRequirementsEdgesError struct {
	Errors []struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	} `json:"errors"`
	Edges []services.OlderProjectEdge `json:"edges"`
}

// identityRequirementsWrite is a write of an LLM's or datasource's
// identity requirements: the requested ones (nil leaves them as stored) and
// namespace, and the stored ones (Stored nil on create).
type identityRequirementsWrite struct {
	Next            *models.IdentityRequirements
	Stored          *models.IdentityRequirements
	Namespace       string
	StoredNamespace string
}

// checkAgentMinAssuranceWrite is checkIdentityRequirementsWrite for an agent
// App's min_assurance, the one identity requirement an agent has
// (znqr.288). next is the requested value (nil leaves it as stored); stored
// is nil on create. An App's namespace is set on create and never changes.
func (a *API) checkAgentMinAssuranceWrite(c *gin.Context, next *string, stored *models.App, namespace string) bool {
	w := identityRequirementsWrite{Namespace: namespace, StoredNamespace: namespace}
	if next != nil {
		w.Next = &models.IdentityRequirements{MinAssurance: *next}
	}
	if stored != nil {
		w.Stored = &models.IdentityRequirements{MinAssurance: stored.MinAssurance}
	}
	return a.checkIdentityRequirementsWrite(c, w)
}

// checkIdentityRequirementsWrite checks an LLM's or datasource's identity
// requirements on a write (TAS-123). Bad values are 400. Setting or
// changing them is Enterprise, with token authentication: without it
// (Community Edition) the write is 402, though clearing them, or writing
// back the stored ones, is allowed. A write that leaves the resource with
// requirements it did not have where it is (new or changed requirements, a
// create, or a move to another namespace) is 409 while a Microgateway that
// would receive the resource has not reported that it enforces them: an
// older one would serve it without them. It writes the response and
// returns false when the write is refused.
func (a *API) checkIdentityRequirementsWrite(c *gin.Context, w identityRequirementsWrite) bool {
	var stored models.IdentityRequirements
	if w.Stored != nil {
		stored = models.NormalizeIdentityRequirements(*w.Stored)
	}
	effective := stored
	if w.Next != nil {
		if err := w.Next.ValidateIdentityRequirements(); err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
			return false
		}
		effective = models.NormalizeIdentityRequirements(*w.Next)
		if a.tokenAuth == nil && !effective.IsZeroIdentityRequirements() && effective != stored {
			c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired(
				"Identity requirements need the Enterprise Edition"))
			return false
		}
	}
	if effective.IsZeroIdentityRequirements() {
		return true
	}
	moved := w.Stored == nil || strings.TrimSpace(w.Namespace) != strings.TrimSpace(w.StoredNamespace)
	if !moved && effective == stored {
		return true
	}
	edges, err := a.service.EdgeService.EdgesWithoutIdentityRequirements(c.Request.Context(), w.Namespace)
	if err != nil {
		logger.Errorf("identity requirements: listing edges: %v", err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "could not check the Microgateways")
		return false
	}
	if len(edges) == 0 {
		return true
	}
	ids := make([]string, len(edges))
	for i, e := range edges {
		ids[i] = e.EdgeID
	}
	body := IdentityRequirementsEdgesError{Edges: edges}
	body.Errors = append(body.Errors, struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}{"Microgateways Cannot Enforce Identity Requirements", fmt.Sprintf(
		"These Microgateways would receive this resource but do not enforce identity requirements (they predate them): %s. Upgrade them, or remove them, before setting identity requirements.",
		strings.Join(ids, ", "))})
	c.AbortWithStatusJSON(http.StatusConflict, body)
	return false
}
