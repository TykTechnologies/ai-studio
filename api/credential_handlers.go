package api

import (
	"bytes"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// @Summary Create a new credential
// @Description Create a new credential
// @Tags credentials
// @Accept json
// @Produce json
// @Success 201 {object} CredentialResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials [post]
// @Security BearerAuth
func (a *API) createCredential(c *gin.Context) {
	credential, err := a.service.CreateCredential()
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"data": serializeCredential(credential)})
}

// @Summary Get a credential by ID
// @Description Get details of a credential by its ID
// @Tags credentials
// @Accept json
// @Produce json
// @Param id path int true "Credential ID"
// @Success 200 {object} CredentialResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /credentials/{id} [get]
// @Security BearerAuth
func (a *API) getCredential(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid credential ID"}},
		})
		return
	}

	credential, err := a.service.GetCredentialByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Credential not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeCredential(credential)})
}

// @Summary Get a credential by Key ID
// @Description Get details of a credential by its Key ID
// @Tags credentials
// @Accept json
// @Produce json
// @Param keyId path string true "Credential Key ID"
// @Success 200 {object} CredentialResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /credentials/key/{keyId} [get]
// @Security BearerAuth
func (a *API) getCredentialByKeyID(c *gin.Context) {
	keyID := c.Param("keyId")

	credential, err := a.service.GetCredentialByKeyID(keyID)
	if err != nil {
		credentialNotFound(c)
		return
	}
	// A credential whose App the caller may not see answers as a missing one.
	if !a.requireOnAppCredential(c, strconv.FormatUint(uint64(credential.ID), 10), authz.Read("credentials"), a.appWorkspaceOfCredential, credentialNotFound) {
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeCredential(credential)})
}

// @Summary Update a credential
// @Description Update an existing credential's information. Setting active true for the key of an agent App that awaits approval approves the agent and needs apps:publish as well (403 without it). 409 when active is true for the key of an agent App that is suspended (resume the agent instead) or revoked (final).
// @Tags credentials
// @Accept json
// @Produce json
// @Param id path int true "Credential ID"
// @Param credential body CredentialInput true "Updated credential information"
// @Success 200 {object} CredentialResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials/{id} [patch]
// @Security BearerAuth
func (a *API) updateCredential(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid credential ID"}},
		})
		return
	}

	var input CredentialInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	credential, err := a.service.GetCredentialByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Credential not found"}},
		})
		return
	}

	prev := credential.Active
	// An omitted active keeps the stored switch (96e).
	present, err := boundAttributeKeys(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	if _, ok := present["active"]; ok {
		// Only the switch is written, so nothing else changed since the read
		// above is undone. A key that is off already keeps the reason it is
		// off for.
		if input.Data.Attributes.Active {
			mayApprove, ok := a.mayApproveAgentKey(c, "credential_id = ?", credential.ID)
			if !ok {
				return
			}
			err = a.service.ActivateCredentialFor(credential.ID, mayApprove)
		} else if credential.Active {
			err = a.service.DeactivateCredential(credential.ID)
		} else {
			err = a.service.CompleteCredentialOff(credential.ID)
		}
		if err == nil {
			credential, err = a.service.GetCredentialByID(credential.ID)
		}
	}
	if err != nil {
		if writeProjectRefusal(c, err) || writeAgentError(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	if prev == false && credential.Active == true {
		// notify the end user that the credential has been activated
		app, err := a.service.GetAppByCredentialID(credential.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: err.Error()}},
			})
			return
		}

		err = a.sendCredentialsApprovedEmail(app, credential)
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: err.Error()}},
			})
			return
		}

		a.notifyAppOwnerOfApproval(c, app, credential)
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeCredential(credential)})
}

// notifyAppOwnerOfApproval records an in-app notification for the app owner
// when their credentials are approved. The email has already gone out through
// sendCredentialsApprovedEmail, so this is stored without a second email. The
// approving administrator is the actor and is skipped if they own the app.
func (a *API) notifyAppOwnerOfApproval(c *gin.Context, app *models.App, creds *models.Credential) {
	if a.service == nil || a.service.NotificationService == nil {
		return
	}

	var actorID uint
	if user, exists := c.Get("user"); exists {
		if currentUser, ok := user.(*models.User); ok {
			actorID = currentUser.ID
		}
	}

	notificationID := fmt.Sprintf("app_credential_approved_%d", creds.ID)
	content := fmt.Sprintf("Your app \"%s\" has been approved and its credentials are active.", app.Name)
	if err := a.service.NotificationService.NotifyWithOptions(notificationID, "App Credentials Approved", content, app.UserID, services.NotifyOptions{
		Type:      "app",
		Link:      fmt.Sprintf("/portal/apps/%d", app.ID),
		ActorID:   actorID,
		SkipEmail: true,
	}); err != nil {
		slog.Warn("failed to record app approval notification", "app_id", app.ID, "error", err)
	}
}

func (a *API) sendCredentialsApprovedEmail(app *models.App, creds *models.Credential) error {
	subject := "App Credentials Approved"
	appDetailsURL := fmt.Sprintf("%s/portal/apps/%d", a.config.FrontendURL, app.ID)

	user, err := a.service.GetUserByID(app.UserID)
	if err != nil {
		return fmt.Errorf("failed to get user by ID: %w", err)
	}

	var body string
	var tmpl *template.Template
	text, err := templates.Read("user-app-approved-notification.tmpl")
	if err == nil {
		tmpl, err = template.New("user-app-approved-notification.tmpl").Parse(string(text))
	}
	if err != nil {
		// If template is not found, use a simple string
		body = fmt.Sprintf("Your app has been approved:\n\nName: %s\n\nView app details: %s\n",
			app.Name, appDetailsURL)
		slog.Warn("failed to parse email template", "error", err)
	} else {
		var buf bytes.Buffer
		err = tmpl.Execute(&buf, map[string]interface{}{
			"UserName": user.Name,
			"AppName":  app.Name,
			"KeyID":    creds.KeyID,
			"AppURL":   appDetailsURL,
		})
		if err != nil {
			return fmt.Errorf("failed to execute email template: %w", err)
		}
		body = buf.String()
	}

	err = a.auth.SendEmail(user.Email, subject, body)
	if err != nil {
		return fmt.Errorf("failed to send email: %w", err)
	}

	return nil
}

// @Summary Delete a credential
// @Description Delete a credential by its ID
// @Tags credentials
// @Accept json
// @Produce json
// @Param id path int true "Credential ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials/{id} [delete]
// @Security BearerAuth
func (a *API) deleteCredential(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid credential ID"}},
		})
		return
	}

	err = a.service.DeleteCredential(uint(id))
	if err != nil {
		if writeProjectRefusal(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Activate a credential
// @Description Activate a credential by its ID. For the key of an agent App that awaits approval this approves the agent and needs apps:publish as well (403 without it). 409 for the key of an agent App that is suspended (resume the agent instead) or revoked (final).
// @Tags credentials
// @Accept json
// @Produce json
// @Param id path int true "Credential ID"
// @Success 200 {object} CredentialResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials/{id}/activate [post]
// @Security BearerAuth
func (a *API) activateCredential(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid credential ID"}},
		})
		return
	}

	mayApprove, ok := a.mayApproveAgentKey(c, "credential_id = ?", uint(id))
	if !ok {
		return
	}
	err = a.service.ActivateCredentialFor(uint(id), mayApprove)
	if err != nil {
		if writeProjectRefusal(c, err) || writeAgentError(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	credential, _ := a.service.GetCredentialByID(uint(id))
	c.JSON(http.StatusOK, gin.H{"data": serializeCredential(credential)})
}

// @Summary Deactivate a credential
// @Description Deactivate a credential by its ID
// @Tags credentials
// @Accept json
// @Produce json
// @Param id path int true "Credential ID"
// @Success 200 {object} CredentialResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials/{id}/deactivate [post]
// @Security BearerAuth
func (a *API) deactivateCredential(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid credential ID"}},
		})
		return
	}

	err = a.service.DeactivateCredential(uint(id))
	if err != nil {
		if writeProjectRefusal(c, err) {
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	credential, _ := a.service.GetCredentialByID(uint(id))
	c.JSON(http.StatusOK, gin.H{"data": serializeCredential(credential)})
}

// @Summary List all credentials
// @Description Get a list of all credentials
// @Tags credentials
// @Accept json
// @Produce json
// @Success 200 {array} CredentialResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials [get]
// @Security BearerAuth
func (a *API) listCredentials(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)

	scopes, ok := a.credentialListScopes(c)
	if !ok {
		return
	}
	credentials, totalCount, totalPages, err := a.service.GetAllCredentials(pageSize, pageNumber, all, scopes...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": serializeCredentials(credentials)})
}

// @Summary List active credentials
// @Description Get a list of all active credentials
// @Tags credentials
// @Accept json
// @Produce json
// @Success 200 {array} CredentialResponse
// @Failure 500 {object} ErrorResponse
// @Router /credentials/active [get]
// @Security BearerAuth
func (a *API) listActiveCredentials(c *gin.Context) {
	scopes, ok := a.credentialListScopes(c)
	if !ok {
		return
	}
	credentials, err := a.service.GetActiveCredentials(scopes...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeCredentials(credentials)})
}

func serializeCredential(credential *models.Credential) CredentialResponse {
	return CredentialResponse{
		Type: "credentials",
		ID:   strconv.FormatUint(uint64(credential.ID), 10),
		Attributes: struct {
			KeyID  string `json:"key_id"`
			Secret string `json:"secret"`
			Active bool   `json:"active"`
		}{
			KeyID:  credential.KeyID,
			Secret: credential.Secret,
			Active: credential.Active,
		},
	}
}

func serializeCredentials(credentials models.Credentials) []CredentialResponse {
	result := make([]CredentialResponse, len(credentials))
	for i, credential := range credentials {
		result[i] = CredentialResponse{
			Type: "credentials",
			ID:   strconv.FormatUint(uint64(credential.ID), 10),
			Attributes: struct {
				KeyID  string `json:"key_id"`
				Secret string `json:"secret"`
				Active bool   `json:"active"`
			}{
				KeyID:  credential.KeyID,
				Secret: credential.Secret,
				Active: credential.Active,
			},
		}
	}
	return result
}

// credentialNotFound is the credential routes' not-found answer, also given
// for a credential whose App the caller may not see (onAppCredential).
var credentialNotFound = notFoundBody("Credential not found")
