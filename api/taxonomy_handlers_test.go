package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

func TestTaxonomies(t *testing.T) {
	api, _ := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	call := func(want int, method, path string, body, out any) string {
		t.Helper()
		w := performRequest(api.router, method, "/api/v1"+path, body)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}
	var list TaxonomyListResponse
	if !config.IsEnterprise() {
		for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"PUT", "/1"}, {"GET", "/1/versions/1"}, {"POST", "/1/draft"}, {"PUT", "/1/draft"},
			{"DELETE", "/1/draft"}, {"POST", "/1/publish"}} {
			call(http.StatusPaymentRequired, r[0], "/taxonomies"+r[1], nil, nil)
		}
		return
	}

	// A fresh install has the starter taxonomy, published.
	call(http.StatusOK, "GET", "/taxonomies", nil, &list)
	require.Len(t, list.Data, 1)
	starter := list.Data[0]
	assert.True(t, starter.Builtin)
	require.NotNil(t, starter.CurrentVersionID)
	var version TaxonomyVersionResponse
	call(http.StatusOK, "GET", fmt.Sprintf("/taxonomies/%d/versions/1", starter.ID), nil, &version)
	assert.Len(t, version.Data.Categories, len(contextledger.StarterCategories))
	call(http.StatusConflict, "POST", fmt.Sprintf("/taxonomies/%d/draft", starter.ID), nil, nil)

	var forked struct{ Data Taxonomy }
	call(http.StatusBadRequest, "POST", "/taxonomies", gin.H{"from_version_id": *starter.CurrentVersionID, "slug": "Not a slug", "name": "Ours"}, nil)
	call(http.StatusNotFound, "POST", "/taxonomies", gin.H{"from_version_id": 999, "slug": "ours", "name": "Ours"}, nil)
	call(http.StatusCreated, "POST", "/taxonomies", gin.H{"from_version_id": *starter.CurrentVersionID, "slug": "ours", "name": "Ours"}, &forked)
	call(http.StatusConflict, "POST", "/taxonomies", gin.H{"from_version_id": *starter.CurrentVersionID, "slug": "ours", "name": "Ours"}, nil)
	require.Len(t, forked.Data.Versions, 1)
	path := fmt.Sprintf("/taxonomies/%d", forked.Data.ID)
	var draft TaxonomyVersionResponse
	call(http.StatusOK, "GET", path+"/versions/1", nil, &draft)
	assert.Nil(t, draft.Data.PublishedAt)

	call(http.StatusBadRequest, "PUT", path, gin.H{"description": "no name"}, nil)
	call(http.StatusBadRequest, "PUT", path, gin.H{"name": "  "}, nil)
	call(http.StatusNotFound, "PUT", "/taxonomies/999", gin.H{"name": "Ours"}, nil)
	call(http.StatusConflict, "PUT", fmt.Sprintf("/taxonomies/%d", starter.ID), gin.H{"name": "Ours"}, nil)
	require.Empty(t, trail.changes)
	call(http.StatusOK, "PUT", path, gin.H{"name": " Our own ", "description": "For us"}, &forked)
	assert.Equal(t, "Our own", forked.Data.Name)
	assert.Equal(t, "For us", forked.Data.Description)
	assert.Equal(t, "ours", forked.Data.Slug)
	assert.Len(t, forked.Data.Versions, 1)
	require.Len(t, trail.changes, 1)
	assert.Equal(t, fmt.Sprint(forked.Data.ID), trail.changes[0].ID)
	assert.Equal(t, "Ours", trail.changes[0].Old.(*models.Taxonomy).Name)
	assert.Equal(t, "Our own", trail.changes[0].New.(*models.Taxonomy).Name)
	trail.changes = nil
	call(http.StatusOK, "GET", "/taxonomies", nil, &list)
	require.Len(t, list.Data, 2)
	assert.Equal(t, "Our own", list.Data[1].Name)

	settings := gin.H{"enabled": true, "retention_days": 1, "taxonomy_version_id": draft.Data.ID}
	assert.Contains(t, call(http.StatusBadRequest, "PUT", "/ledger-settings", settings, nil), "not a published version")

	// The draft as it was read goes back, with one category more.
	categories := append(draft.Data.Categories, version.Data.Categories[0])
	categories[len(categories)-1].Key, categories[len(categories)-1].Name = "legal", "Legal"
	var saved TaxonomyVersionResponse
	call(http.StatusBadRequest, "PUT", path+"/draft", gin.H{"categories": categories}, nil)
	call(http.StatusBadRequest, "PUT", path+"/draft", gin.H{"updated_at": draft.Data.UpdatedAt, "categories": categories[:0]}, nil)
	call(http.StatusOK, "PUT", path+"/draft", gin.H{"updated_at": draft.Data.UpdatedAt, "categories": categories}, &saved)
	assert.Equal(t, contextledger.FirstCustomCategory, saved.Data.Categories[len(categories)-1].ID)
	stale := gin.H{"updated_at": draft.Data.UpdatedAt, "categories": categories}
	assert.Contains(t, call(http.StatusConflict, "PUT", path+"/draft", stale, nil), "read it again")
	call(http.StatusConflict, "POST", path+"/publish", stale, nil)
	readAt := func(at time.Time) string {
		return path + "/draft?updated_at=" + url.QueryEscape(at.Format(time.RFC3339Nano))
	}
	call(http.StatusConflict, "DELETE", readAt(draft.Data.UpdatedAt), nil, nil)
	call(http.StatusBadRequest, "DELETE", path+"/draft", nil, nil)

	call(http.StatusOK, "POST", path+"/publish", gin.H{"updated_at": saved.Data.UpdatedAt}, &version)
	assert.NotNil(t, version.Data.PublishedAt)
	call(http.StatusNotFound, "PUT", path+"/draft", gin.H{"updated_at": version.Data.UpdatedAt, "categories": categories}, nil)

	var got LedgerSettingsResponse
	call(http.StatusOK, "GET", "/ledger-settings", nil, &got)
	assert.Zero(t, got.Data.TaxonomyVersionID)
	call(http.StatusOK, "PUT", "/ledger-settings", settings, &got)
	assert.Equal(t, version.Data.ID, got.Data.TaxonomyVersionID)
	call(http.StatusOK, "PUT", "/ledger-settings", gin.H{"enabled": true, "retention_days": 1}, &got)
	assert.Equal(t, version.Data.ID, got.Data.TaxonomyVersionID, "kept when left out")
	require.NotEmpty(t, trail.changes)
	assert.Zero(t, trail.changes[0].Old.(*models.LedgerSettings).TaxonomyVersionID)
	assert.Equal(t, version.Data.ID, trail.changes[0].New.(*models.LedgerSettings).TaxonomyVersionID)

	call(http.StatusCreated, "POST", path+"/draft", nil, &draft)
	assert.Equal(t, 2, draft.Data.Version)
	call(http.StatusNoContent, "DELETE", readAt(draft.Data.UpdatedAt), nil, nil)
	call(http.StatusNotFound, "GET", path+"/versions/2", nil, nil)
	call(http.StatusOK, "GET", "/taxonomies", nil, &list)
	assert.Len(t, list.Data, 2)
}
