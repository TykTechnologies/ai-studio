package api

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// edgeTokenIDPattern is the <id> part of edg_<id>_<secret>.
var edgeTokenIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// EdgeTokenResponse is an edge token as the API shows it: never the token
// itself, which only the create response carries.
type EdgeTokenResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Namespace  string     `json:"namespace"`
		Name       string     `json:"name"`
		Prefix     string     `json:"prefix"`
		CreatedBy  uint       `json:"created_by"`
		LastUsedAt *time.Time `json:"last_used_at"`
		RevokedAt  *time.Time `json:"revoked_at"`
		CreatedAt  time.Time  `json:"created_at"`
	} `json:"attributes"`
}

// EdgeTokenListResponse is a list of edge tokens.
type EdgeTokenListResponse struct {
	Data []EdgeTokenResponse `json:"data"`
}

// CreateEdgeTokenInput is the body of POST /edge-tokens.
type CreateEdgeTokenInput struct {
	Name string `json:"name" binding:"required"`
	// Namespace the token is for; empty is the default namespace.
	Namespace string `json:"namespace"`
}

// CreateEdgeTokenResponse carries the token, shown this once.
type CreateEdgeTokenResponse struct {
	Data  EdgeTokenResponse `json:"data"`
	Token string            `json:"token"`
}

func serializeEdgeToken(t *models.EdgeToken) EdgeTokenResponse {
	r := EdgeTokenResponse{Type: "edge-tokens", ID: t.ID}
	r.Attributes.Namespace = t.Namespace
	r.Attributes.Name = t.Name
	r.Attributes.Prefix = t.Prefix
	r.Attributes.CreatedBy = t.CreatedBy
	r.Attributes.LastUsedAt = t.LastUsedAt
	r.Attributes.RevokedAt = t.RevokedAt
	r.Attributes.CreatedAt = t.CreatedAt
	return r
}

// checkEdgeTokenNamespace validates a namespace from the request; empty is
// the default namespace (or, for the list, every namespace).
func checkEdgeTokenNamespace(c *gin.Context, namespace string) bool {
	if namespace == "" || namespace == models.DefaultNamespace {
		return true
	}
	if err := validateNamespace(namespace); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return false
	}
	return true
}

func sendEdgeTokenError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrEdgeTokenInput):
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
	case errors.Is(err, models.ErrEdgeTokenNotFound):
		helpers.SendErrorResponse(c, helpers.NewNotFoundError("Edge token not found"))
	default:
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("edge token operation failed"))
	}
}

// @Summary List edge tokens
// @Description List the edge tokens of a namespace, or of every namespace (Community Edition: the default namespace only). Token values are never returned.
// @Tags edges
// @Produce json
// @Param namespace query string false "Only this namespace"
// @Success 200 {object} EdgeTokenListResponse
// @Failure 400 {object} ErrorResponse
// @Router /edge-tokens [get]
// @Security BearerAuth
func (a *API) listEdgeTokens(c *gin.Context) {
	namespace := c.Query("namespace")
	if !checkEdgeTokenNamespace(c, namespace) {
		return
	}
	rows, err := a.service.ListEdgeTokens(namespace)
	if err != nil {
		sendEdgeTokenError(c, err)
		return
	}
	out := EdgeTokenListResponse{Data: make([]EdgeTokenResponse, 0, len(rows))}
	for i := range rows {
		out.Data = append(out.Data, serializeEdgeToken(&rows[i]))
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Create an edge token
// @Description Create a token an edge gateway uses to connect to this hub, bound to one namespace (Community Edition: the default namespace only). The token is in this response only; it cannot be read again.
// @Tags edges
// @Accept json
// @Produce json
// @Param body body CreateEdgeTokenInput true "Token name and namespace"
// @Success 201 {object} CreateEdgeTokenResponse
// @Failure 400 {object} ErrorResponse
// @Router /edge-tokens [post]
// @Security BearerAuth
func (a *API) createEdgeToken(c *gin.Context) {
	var in CreateEdgeTokenInput
	if err := c.ShouldBindJSON(&in); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("name is required"))
		return
	}
	if !checkEdgeTokenNamespace(c, in.Namespace) {
		return
	}
	var createdBy uint
	if u, ok := c.Get("user"); ok {
		if user, ok := u.(*models.User); ok {
			createdBy = user.ID
		}
	}
	token, row, err := a.service.CreateEdgeToken(in.Namespace, in.Name, createdBy)
	if err != nil {
		sendEdgeTokenError(c, err)
		return
	}
	c.JSON(http.StatusCreated, CreateEdgeTokenResponse{Data: serializeEdgeToken(row), Token: token})
}

// @Summary Revoke an edge token
// @Description Revoke an edge token. An edge connected with it is disconnected at its next heartbeat and cannot reconnect with it. The token stays listed as revoked.
// @Tags edges
// @Produce json
// @Param id path string true "Edge token ID"
// @Success 200 {object} EdgeTokenResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /edge-tokens/{id} [delete]
// @Security BearerAuth
func (a *API) revokeEdgeToken(c *gin.Context) {
	id := c.Param("id")
	if !edgeTokenIDPattern.MatchString(id) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("invalid edge token ID"))
		return
	}
	row, err := a.service.RevokeEdgeToken(id)
	if err != nil {
		sendEdgeTokenError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeEdgeToken(row)})
}
