package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// secretExternalIDRoutes are the by-external-id routes of secrets (TAS-49):
//
//	PUT    /secrets/by-external-id/{external_id}  create or update
//	GET    /secrets/by-external-id/{external_id}
//	DELETE /secrets/by-external-id/{external_id}
//
// The body of PUT is the create input (POST /secrets): var_name and value,
// both required. The value is write-only: no response carries it (they
// show the $SECRET/<name> reference), and no log line does. It is compared
// with the stored plaintext, so re-applying the same value writes nothing
// (no re-encryption, no event). A value that is itself a $SECRET/
// reference, or the "[redacted]" placeholder, is refused (400): a secret
// holds a value. A PUT never moves a secret to another Workspace (PATCH
// does). Like every secrets route they answer 503 without
// TYK_AI_SECRET_KEY.
func (a *API) secretExternalIDRoutes() externalIDRoutes[secrets.Secret] {
	return externalIDRoutes[secrets.Secret]{
		resource:  "secrets",
		kind:      services.ExternalKindSecret,
		decode:    a.decodeSecretApply,
		authorize: a.authorizeSecretExternalID,
		apply: func(c *gin.Context, extID string, desired *secrets.Secret, managedBy string) (services.ApplyResult[secrets.Secret], error) {
			adapter := a.service.SecretApplyAdapter()
			adapter.AfterCommit = func(s *secrets.Secret, created bool) {
				topic, action := services.TopicSecretUpdated, "updated"
				if created {
					topic, action = services.TopicSecretCreated, "created"
				}
				if a.service.SystemEvents != nil {
					a.service.SystemEvents.EmitObjectEventWithExternalID(topic, "secret", action, s.ID, currentUserID(c), s.ExternalID)
				}
			}
			res, err := services.Apply(c.Request.Context(), a.service.DB, adapter, extID, desired,
				services.ApplyOptions[secrets.Secret]{ManagedBy: managedBy})
			if err != nil {
				var referenced *services.SecretReferencedError
				if errors.Is(err, services.ErrSecretNameTaken) || errors.Is(err, services.ErrSecretDuplicateName) || errors.As(err, &referenced) {
					err = withStatus(http.StatusConflict, err)
				}
			}
			return res, err
		},
		load: func(c *gin.Context, id uint) (*secrets.Secret, error) {
			// preserveRef true: the $SECRET/ reference, nothing decrypted.
			const preserveRef = true
			return secrets.GetSecretByID(a.config.DB, id, preserveRef)
		},
		remove: func(c *gin.Context, s *secrets.Secret) error {
			// A delete fails with 409 only on a referenced secret; the name
			// errors come from create and update.
			err := a.service.DeleteSecret(s.ID)
			var referenced *services.SecretReferencedError
			if errors.As(err, &referenced) {
				return withStatus(http.StatusConflict, err)
			}
			return err
		},
		serialize: func(s *secrets.Secret) interface{} {
			// Never the value: a copy that answers with the reference.
			out := *s
			out.PreserveReference()
			resp := a.secretIn(serializeSecret(&out, a.secretReferencesFor([]string{out.VarName})), out.WorkspaceID)
			resp.Attributes.ExternalRefAttributes = externalRefAttributes(s.ExternalRef, s.UpdatedAt)
			return resp
		},
		idOf:      func(s *secrets.Secret) uint { return s.ID },
		updatedAt: func(s *secrets.Secret) time.Time { return s.UpdatedAt },
	}
}

const (
	secretApplyDesiredKey = "external_id.secret.desired"
)

// decodeSecretApply binds the body of a PUT by external_id and builds the
// desired secret; the value is never logged or echoed.
func (a *API) decodeSecretApply(c *gin.Context) (*secrets.Secret, bool) {
	if !checkSecretKey(c) {
		return nil, false
	}
	var input SecretInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "the body is not a secret input")
		return nil, false
	}
	attrs := input.Data.Attributes
	switch {
	case strings.TrimSpace(attrs.VarName) == "":
		simpleError(c, http.StatusBadRequest, "Bad Request", "var_name is required")
		return nil, false
	case secrets.IsSecretReference(attrs.Value) || strings.HasPrefix(attrs.Value, secrets.SecretRefPrefix):
		simpleError(c, http.StatusBadRequest, "Bad Request", "value is a $SECRET/ reference; a secret holds a value")
		return nil, false
	case attrs.Value == services.REDACTED_VALUE:
		simpleError(c, http.StatusBadRequest, "Bad Request", errRedactedCredential("value").Error())
		return nil, false
	}
	desired := &secrets.Secret{VarName: attrs.VarName, Value: attrs.Value}
	c.Set(secretApplyDesiredKey, desired)
	return desired, true
}

// authorizeSecretExternalID runs the checks of POST, PATCH, GET and DELETE
// /secrets on a by-external-id request.
func (a *API) authorizeSecretExternalID(c *gin.Context, op externalIDOp, stored *secrets.Secret) bool {
	if !checkSecretKey(c) {
		return false
	}
	switch op {
	case externalIDGet:
		return a.requireVisible(c, "secrets", stored.WorkspaceID, nil)
	case externalIDDelete:
		return a.requireOnObject(c, &secrets.Secret{}, stored.ID, authz.Delete("secrets"))
	}
	v, _ := c.Get(secretApplyDesiredKey)
	desired, _ := v.(*secrets.Secret)
	if desired == nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request was not decoded")
		return false
	}
	if stored == nil {
		ws, ok := a.resolveCreateFromBody(c, "secrets")
		desired.WorkspaceID = ws
		return ok
	}
	if !a.requireVisible(c, "secrets", stored.WorkspaceID, nil) ||
		!a.refuseWorkspaceMove(c, stored.WorkspaceID, "secret", "/secrets/{id}") {
		return false
	}
	_, ok := a.checkObjectUpdate(c, "secrets", stored.WorkspaceID, nil)
	return ok
}
