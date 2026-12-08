package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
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
