package services

import (
	"context"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetOf(typ string, id uint) projects.Asset {
	return projects.Asset{Type: typ, ID: strconv.FormatUint(uint64(id), 10)}
}

// projectWorkspaces returns the Default workspace and two others, A and B.
func projectWorkspaces(t *testing.T, f *routerFixture) (def, a, b uint) {
	def, err := f.svc.DefaultWorkspaceID()
	require.NoError(t, err)
	wa := &models.Workspace{Name: "A"}
	wb := &models.Workspace{Name: "B"}
	require.NoError(t, f.db.Create(wa).Error)
	require.NoError(t, f.db.Create(wb).Error)
	return def, wa.ID, wb.ID
}

func TestValidateProjectAssets_Empty(t *testing.T) {
	f := newRouterFixture(t)
	assert.NoError(t, f.svc.ValidateProjectAssets(context.Background(), 0, nil))
}

func TestValidateProjectAssets_RouterWorkspace(t *testing.T) {
	f := newRouterFixture(t)
	ctx := context.Background()
	def, wa, wb := projectWorkspaces(t, f)

	// prod has workspace_id 0: the Default workspace, usable from any project.
	assert.NoError(t, f.svc.ValidateProjectAssets(ctx, wa, []projects.Asset{assetOf(models.ProjectAssetModelRouter, f.prod.ID)}))

	// A router in the project's own Workspace is fine.
	require.NoError(t, f.db.Model(f.prod).UpdateColumn("workspace_id", wa).Error)
	assert.NoError(t, f.svc.ValidateProjectAssets(ctx, wa, []projects.Asset{assetOf(models.ProjectAssetModelRouter, f.prod.ID)}))

	// From another Workspace it is refused, naming the router.
	err := f.svc.ValidateProjectAssets(ctx, wb, []projects.Asset{assetOf(models.ProjectAssetModelRouter, f.prod.ID)})
	require.ErrorIs(t, err, projects.ErrValidation)
	assert.Contains(t, err.Error(), `Model router "Prod" is in another Workspace`)

	// A project in the Default workspace (workspace_id 0 or the Default's
	// id) cannot take a router from A either.
	for _, ws := range []uint{0, def} {
		err = f.svc.ValidateProjectAssets(ctx, ws, []projects.Asset{assetOf(models.ProjectAssetModelRouter, f.prod.ID)})
		assert.ErrorIs(t, err, projects.ErrValidation, "project workspace %d", ws)
	}
}

func TestValidateProjectAssets_InactiveRouter(t *testing.T) {
	f := newRouterFixture(t)
	require.NoError(t, f.db.Model(f.prod).Update("active", false).Error)
	err := f.svc.ValidateProjectAssets(context.Background(), 0, []projects.Asset{assetOf(models.ProjectAssetModelRouter, f.prod.ID)})
	require.ErrorIs(t, err, projects.ErrValidation)
	assert.ErrorIs(t, err, ErrModelRouterNotVisible)
}

func TestValidateProjectAssets_Privacy(t *testing.T) {
	f := newRouterFixture(t)
	ctx := context.Background()

	// A privacy-50 datasource with the privacy-80 LLM: allowed.
	assert.NoError(t, f.svc.ValidateProjectAssets(ctx, 0, []projects.Asset{
		assetOf(models.ProjectAssetDatasource, f.datasource.ID),
		assetOf(models.ProjectAssetLLM, f.private.ID),
	}))

	// With the privacy-10 LLM in the set: refused, as on an App.
	err := f.svc.ValidateProjectAssets(ctx, 0, []projects.Asset{
		assetOf(models.ProjectAssetDatasource, f.datasource.ID),
		assetOf(models.ProjectAssetLLM, f.public.ID),
	})
	require.ErrorIs(t, err, projects.ErrValidation)
	assert.ErrorIs(t, err, ERRPrivacyScoreMismatch)

	// A router is a provider scored by its least private LLM (10).
	err = f.svc.ValidateProjectAssets(ctx, 0, []projects.Asset{
		assetOf(models.ProjectAssetDatasource, f.datasource.ID),
		assetOf(models.ProjectAssetModelRouter, f.prod.ID),
	})
	require.ErrorIs(t, err, projects.ErrValidation)
	assert.ErrorIs(t, err, ERRPrivacyScoreMismatch)
}

func TestValidateProjectAssets_Refusals(t *testing.T) {
	f := newRouterFixture(t)
	ctx := context.Background()
	cases := []struct {
		name  string
		asset projects.Asset
		msg   string
	}{
		{"unknown LLM", assetOf(models.ProjectAssetLLM, 99999), "unknown llm 99999"},
		{"unknown datasource", assetOf(models.ProjectAssetDatasource, 99999), "unknown datasource 99999"},
		{"unknown model router", assetOf(models.ProjectAssetModelRouter, 99999), "unknown model_router 99999"},
		{"unknown type", projects.Asset{Type: "spaceship", ID: "1"}, `unknown asset type "spaceship"`},
		{"non-numeric id", projects.Asset{Type: models.ProjectAssetLLM, ID: "abc"}, "is not an id"},
		{"malformed plugin id", projects.Asset{Type: models.ProjectAssetPluginResource, ID: "nope"}, "is not <plugin id>:<resource type>:<instance id>"},
		{"unknown plugin resource type", projects.Asset{Type: models.ProjectAssetPluginResource, ID: "42:widgets:1"}, `unknown plugin resource type "widgets" of plugin 42`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := f.svc.ValidateProjectAssets(ctx, 0, []projects.Asset{tc.asset})
			require.ErrorIs(t, err, projects.ErrValidation)
			assert.Contains(t, err.Error(), tc.msg)
		})
	}
}
