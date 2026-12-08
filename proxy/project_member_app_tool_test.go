package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/require"
)

// A tool removed from a project's assets is refused for a member key on the
// embedded gateway's next request (midsommar-clean-uise.7): the fan-out
// changes the member App, which the gateway reads per request.
func TestMemberKeyLosesToolWithTheProjectSet(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)

	p := &models.Project{Name: "Apollo", BudgetCode: "APL-7P", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	tool := func(tl *models.Tool) projects.Asset {
		return projects.Asset{Type: models.ProjectAssetTool, ID: strconv.FormatUint(uint64(tl.ID), 10)}
	}
	app, err := f.service.CreateMemberApp(context.Background(), projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: f.userA.ID, Name: "Apollo: owner-a",
		Assets: []projects.Asset{tool(f.toolA), tool(f.toolB)},
	})
	require.NoError(t, err)
	key := app.Credential.Secret
	require.NotEmpty(t, key)

	call := func(tl *models.Tool) int {
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, restToolRequest(t, tl.Slug, key))
		return rr.Code
	}
	require.Equal(t, http.StatusOK, call(f.toolA))
	require.Equal(t, http.StatusOK, call(f.toolB))

	var after func()
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		after, err = f.service.ApplyMemberAppAssets(context.Background(), tx, []uint{app.ID}, []projects.Asset{tool(f.toolB)}, f.userB.ID)
		return err
	}))
	after()
	require.Equal(t, http.StatusUnauthorized, call(f.toolA), "the removed tool is refused on the next request")
	require.Equal(t, http.StatusOK, call(f.toolB))
}
