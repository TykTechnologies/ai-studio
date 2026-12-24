//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Taxonomies are for full administrators, to read as well.
func TestRBAC_TaxonomiesNeedFullAdmin(t *testing.T) {
	f := setupRBACFixture(t)
	for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"PUT", "/1"}, {"GET", "/1/versions/1"}, {"POST", "/1/draft"}, {"PUT", "/1/draft"},
		{"DELETE", "/1/draft"}, {"POST", "/1/publish"}} {
		assert.Equal(t, http.StatusForbidden, f.do(r[0], "/api/v1/taxonomies"+r[1], nil, f.editor).Code, "%v", r)
		assert.NotEqual(t, http.StatusForbidden, f.do(r[0], "/api/v1/taxonomies"+r[1], nil, f.owner).Code, "%v", r)
	}
	assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1/taxonomies", nil, f.owner).Code)
}

func TestRBAC_LedgerClassifierNeedsFullAdmin(t *testing.T) {
	f := setupRBACFixture(t)
	assert.Equal(t, http.StatusForbidden, f.do("GET", "/api/v1/ledger-classifier", nil, f.editor).Code)
	assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1/ledger-classifier", nil, f.owner).Code)
}
