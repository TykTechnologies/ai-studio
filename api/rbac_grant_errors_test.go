package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

// The no-grant-beyond-your-own refusals (E-H2) are 403 permission_denied,
// and the detail names the permissions the caller lacks.
func TestRBACErrorResponse_GrantBeyondOwn(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, tc := range map[string]struct {
		err    error
		detail string
	}{
		"missing permissions": {
			err:    fmt.Errorf("create role: %w", &rbac.GrantBeyondOwnError{Missing: []string{"llms:write", "roles:write"}}),
			detail: "missing: llms:write, roles:write",
		},
		"full admin required": {err: rbac.ErrFullAdminRequired, detail: "full administrator"},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			rbacErrorResponse(c, tc.err)
			require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			var eb authz.ErrorBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &eb))
			require.Len(t, eb.Errors, 1)
			assert.Equal(t, authz.CodePermissionDenied, eb.Errors[0].Code)
			assert.Contains(t, eb.Errors[0].Detail, tc.detail)
		})
	}
	assert.ErrorIs(t, &rbac.GrantBeyondOwnError{Missing: []string{"x:read"}}, rbac.ErrGrantBeyondOwn)
}
