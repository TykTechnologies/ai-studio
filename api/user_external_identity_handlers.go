package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// The token subjects linked to a user (identity contract R12): a verified
// token of a linked subject acts as the user. Full administrators, since a
// link hands the user's access to whoever holds the subject's tokens;
// Enterprise, like the rest of token authentication (402 otherwise).

// UserExternalIdentityInput links an issuer's subject to a user.
type UserExternalIdentityInput struct {
	IssuerID uint `json:"issuer_id"`
	// Subject is the subject id the issuer's tokens carry for the person:
	// sub, or oid for Entra. Never an email or a client id.
	Subject string `json:"subject"`
}

// UserExternalIdentityResponse is a linked subject, with its issuer's name
// and slug.
type UserExternalIdentityResponse struct {
	models.UserExternalIdentity
	IssuerName string `json:"issuer_name"`
	IssuerSlug string `json:"issuer_slug"`
}

func (a *API) serializeExternalIdentities(links []models.UserExternalIdentity) ([]UserExternalIdentityResponse, error) {
	issuers, err := a.tokenAuth.ListIssuers()
	if err != nil {
		return nil, err
	}
	byID := make(map[uint]models.TokenIssuer, len(issuers))
	for _, i := range issuers {
		byID[i.ID] = i
	}
	out := make([]UserExternalIdentityResponse, len(links))
	for n, l := range links {
		out[n] = UserExternalIdentityResponse{UserExternalIdentity: l, IssuerName: byID[l.IssuerID].Name, IssuerSlug: byID[l.IssuerID].Slug}
	}
	return out, nil
}

// externalIdentityUser reads the user of the path, answering 400 or 404.
func (a *API) externalIdentityUser(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid user id")
		return 0, false
	}
	if err := a.service.DB.WithContext(c.Request.Context()).Select("id").First(&models.User{}, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(c, http.StatusNotFound, "Not Found", "User not found")
		} else {
			jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not read the user")
		}
		return 0, false
	}
	return uint(id), true
}

// @Summary List a user's token subjects
// @Description Lists the token subjects linked to the user: a verified token of one acts as the user (contract R12). Full administrators; Enterprise (402 otherwise).
// @Tags token-auth
// @Produce json
// @Param id path int true "User ID"
// @Success 200 {array} UserExternalIdentityResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /users/{id}/external-identities [get]
// @Security BearerAuth
func (a *API) listUserExternalIdentities(c *gin.Context) {
	userID, ok := a.externalIdentityUser(c)
	if !ok {
		return
	}
	links, err := a.service.ListUserExternalIdentities(userID)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not list the user's token subjects")
		return
	}
	out, err := a.serializeExternalIdentities(links)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Link a token subject to a user
// @Description Links an issuer's subject id (sub, or oid for Entra; never an email or a client id) to the user, so a verified token of that subject acts as the user. A subject is linked to one user at most (409 when it is linked already). Not for service accounts. Full administrators; Enterprise (402 otherwise).
// @Tags token-auth
// @Accept json
// @Produce json
// @Param id path int true "User ID"
// @Param identity body UserExternalIdentityInput true "Subject"
// @Success 201 {object} UserExternalIdentityResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /users/{id}/external-identities [post]
// @Security BearerAuth
func (a *API) linkUserExternalIdentity(c *gin.Context) {
	userID, ok := a.externalIdentityUser(c)
	if !ok {
		return
	}
	var in UserExternalIdentityInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	link, err := a.service.LinkUserExternalIdentity(userID, in.IssuerID, in.Subject)
	var he helpers.ErrorResponse
	switch {
	case errors.Is(err, services.ErrExternalIdentityTaken):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
		return
	case errors.As(err, &he):
		helpers.SendErrorResponse(c, he)
		return
	case err != nil:
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not link the token subject")
		return
	}
	out, err := a.serializeExternalIdentities([]models.UserExternalIdentity{*link})
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": out[0]})
}

// @Summary Unlink a token subject from a user
// @Description Removes the link: the subject's tokens no longer act as the user. Full administrators; Enterprise (402 otherwise).
// @Tags token-auth
// @Param id path int true "User ID"
// @Param identityId path int true "Link ID"
// @Success 204
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /users/{id}/external-identities/{identityId} [delete]
// @Security BearerAuth
func (a *API) unlinkUserExternalIdentity(c *gin.Context) {
	userID, ok := a.externalIdentityUser(c)
	if !ok {
		return
	}
	linkID, err := strconv.ParseUint(c.Param("identityId"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid link id")
		return
	}
	if err := a.service.UnlinkUserExternalIdentity(userID, uint(linkID)); errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "Not found")
		return
	} else if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not unlink the token subject")
		return
	}
	c.Status(http.StatusNoContent)
}
