package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// writeProjectRefusal answers only what projects.AsError recognises, so
// handlers outside the projects API can fall back to their own mapping.
func TestWriteProjectRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(err error) (*httptest.ResponseRecorder, bool) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		return w, writeProjectRefusal(c, err)
	}

	w, ok := run(fmt.Errorf("save app: %w", models.ErrManagedByProject))
	assert.True(t, ok)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), string(projects.CodeManagedByProject))

	w, ok = run(projects.ErrEnterpriseFeature)
	assert.True(t, ok)
	assert.Equal(t, http.StatusPaymentRequired, w.Code)

	for _, err := range []error{nil, errors.New("boom"), projects.ErrNotFound} {
		w, ok = run(err)
		assert.False(t, ok, "%v", err)
		assert.Zero(t, w.Body.Len(), "%v: nothing written", err)
	}

	// writeProjectError answers the rest.
	w = httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeProjectError(c, projects.ErrNotFound)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// A refused allocation names the team and its amounts only to callers who may
// read team budgets.
func TestWriteProjectError_TeamBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	err := fmt.Errorf("%w: 12.34 of the budget of team \"Ops\" is unallocated", team_budget.ErrAllocationExceedsPool)
	for name, tc := range map[string]struct {
		perms   authz.Set
		amounts bool
	}{
		"reads groups":   {authz.NewSet(authz.Read("groups")), true},
		"writes only":    {authz.NewSet(authz.Write("projects")), false},
		"no permissions": {authz.NewSet(), false},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			authz.WithContext(c, authz.NewContext(1, false, func() (authz.Set, error) { return tc.perms, nil }))
			writeProjectError(c, fmt.Errorf("%w: %w", projects.ErrValidation, err)) // first, whatever wraps it
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Equal(t, tc.amounts, strings.Contains(w.Body.String(), "12.34"), w.Body.String())
			assert.Equal(t, tc.amounts, strings.Contains(w.Body.String(), "Ops"), w.Body.String())
			assert.Equal(t, !tc.amounts, strings.Contains(w.Body.String(), "Ask an administrator"), w.Body.String())
		})
	}
}

// writeProjectError maps each service error to its status, wrapped or not,
// and hides unknown errors behind a 500.
func TestWriteProjectErrorMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"refusal first", fmt.Errorf("save: %w", models.ErrManagedByProject), http.StatusConflict, string(projects.CodeManagedByProject)},
		{"edition", projects.ErrEnterpriseFeature, http.StatusPaymentRequired, ""},
		{"workspace not found", fmt.Errorf("land: %w", services.ErrWorkspaceNotFound), http.StatusUnprocessableEntity, "Invalid Workspace"},
		{"not found", fmt.Errorf("get: %w", projects.ErrNotFound), http.StatusNotFound, "Project not found"},
		{"validation", fmt.Errorf("%w: unknown llm 7", projects.ErrValidation), http.StatusBadRequest, "unknown llm 7"},
		{"invalid external_id", models.ErrInvalidExternalID, http.StatusBadRequest, ""},
		{"invalid managed_by", models.ErrInvalidManagedBy, http.StatusBadRequest, ""},
		{"team budget", fmt.Errorf("%w: requested 5.00 more", team_budget.ErrAllocationExceedsPool), http.StatusBadRequest, "Ask an administrator"},
		{"duplicate budget code", projects.ErrDuplicateBudgetCode, http.StatusConflict, ""},
		{"conflict", fmt.Errorf("move: %w", projects.ErrConflict), http.StatusConflict, ""},
		{"external_id immutable", models.ErrExternalIDImmutable, http.StatusConflict, ""},
		{"forbidden", projects.ErrForbidden, http.StatusForbidden, ""},
		{"unique violation", gorm.ErrDuplicatedKey, http.StatusConflict, "another project has that external_id"},
		{"unique violation by message", errors.New("UNIQUE constraint failed: projects.external_id"), http.StatusConflict, "another project has that external_id"},
		{"anything else", errors.New("connection reset: secret detail"), http.StatusInternalServerError, "the request could not be completed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			writeProjectError(c, tc.err)
			assert.Equal(t, tc.status, w.Code)
			assert.True(t, c.IsAborted())
			if tc.body != "" {
				assert.Contains(t, w.Body.String(), tc.body)
			}
			if tc.status == http.StatusInternalServerError {
				assert.NotContains(t, w.Body.String(), "secret detail", "a 500 does not leak the error")
			}
		})
	}
}
