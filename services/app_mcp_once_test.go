package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hungTyk never answers: a sync ends with its limit. It records, for each
// sync, the App, the limit and how many keys of the watched Apps were on.
type hungTyk struct {
	tykmcp.Service
	db      *gorm.DB
	watched []uint
	apps    []uint
	limits  []time.Time
	on      []int64
}

func (h *hungTyk) SyncAppGrants(ctx context.Context, appID uint) error {
	var on int64
	if err := h.db.Model(&models.Credential{}).Where("active = ? AND id IN (?)", true,
		h.db.Model(&models.App{}).Select("credential_id").Where("id IN ?", h.watched)).Count(&on).Error; err != nil {
		return err
	}
	limit, _ := ctx.Deadline()
	h.apps, h.limits, h.on = append(h.apps, appID), append(h.limits, limit), append(h.on, on)
	<-ctx.Done()
	return ctx.Err()
}

// syncedOnce checks that each of want was synced once, within one limit.
func (h *hungTyk) syncedOnce(t *testing.T, want []uint) {
	t.Helper()
	require.ElementsMatch(t, want, h.apps)
	for _, l := range h.limits {
		assert.False(t, l.IsZero())
		assert.Equal(t, h.limits[0], l, "one limit for all Apps")
	}
}

func hangTyk(t *testing.T, svc *Service, watched []uint) *hungTyk {
	t.Helper()
	old := mcpGrantSyncTimeout
	mcpGrantSyncTimeout = 50 * time.Millisecond
	t.Cleanup(func() { mcpGrantSyncTimeout = old })
	h := &hungTyk{db: svc.DB, watched: watched}
	svc.TykMCP = h
	return h
}

// endsMemberships switches the keys of appIDs off one by one, as the projects
// service (Enterprise) does.
type endsMemberships struct {
	projects.Service
	svc    *Service
	appIDs []uint
}

func (e endsMemberships) UserDeactivated(ctx context.Context, _ uint) error {
	var errs []error
	for _, id := range e.appIDs {
		errs = append(errs, e.svc.SetMemberAppActive(context.WithoutCancel(ctx), id, false, models.CredentialSuspendedMembershipRemoved))
	}
	return errors.Join(errs...)
}

// However many member Apps a request switches off, all their keys are off
// before the first wait for Tyk, and it waits once. A member that fails does
// not keep the others from either.
func TestSeveralMemberApps_WaitForTykOnce(t *testing.T) {
	for name, change := range map[string]func(*Service, *models.User, projects.Service) error{
		"user disabled": func(s *Service, u *models.User, _ projects.Service) error {
			_, err := s.SetUserDisabled(u.ID+1000, u.ID, true)
			return err
		},
		"user deleted": func(s *Service, u *models.User, _ projects.Service) error { return s.DeleteUser(u) },
		"request cancelled": func(s *Service, _ *models.User, p projects.Service) error {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err := s.SyncMCPGrantsOnce(ctx, func(ctx context.Context) error { return p.UserDeactivated(ctx, 0) })
			if err == nil {
				return errors.New("the member that failed is not reported")
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, appIDs, _, _ := fanOutFixture(t, 3)
			first, err := svc.GetAppByID(appIDs[0])
			require.NoError(t, err)
			owner, err := svc.GetUserByID(first.UserID)
			require.NoError(t, err)
			const missing = 999999
			svc.Projects = endsMemberships{svc.ProjectsService(), svc, []uint{appIDs[0], missing, appIDs[1], appIDs[2]}}
			tyk := hangTyk(t, svc, appIDs)

			require.NoError(t, change(svc, owner, svc.Projects))
			tyk.syncedOnce(t, appIDs)
			assert.Zero(t, tyk.on[0], "every key is off before the first wait")
		})
	}
}

// A change of a project's assets, or of a tool that several projects hold,
// waits for Tyk once too.
func TestMemberAppAssetChanges_WaitForTykOnce(t *testing.T) {
	svc, p, appIDs, llm, tool := fanOutFixture(t, 3)
	ctx, db := context.Background(), svc.DB
	tyk := hangTyk(t, svc, appIDs)
	var after func()
	require.NoError(t, db.Transaction(func(tx *gorm.DB) (err error) {
		after, err = svc.ApplyMemberAppAssets(ctx, tx, appIDs, []projects.Asset{assetOf(models.ProjectAssetTool, tool.ID)}, 1)
		return err
	}))
	assert.Empty(t, tyk.apps, "not before the change is committed")
	after()
	tyk.syncedOnce(t, appIDs)
	llms, tools := appAssetIDs(t, svc, appIDs[0])
	assert.NotContains(t, llms, llm.ID)
	assert.Equal(t, []uint{tool.ID}, tools)

	// The last App belongs to another project that holds the tool.
	second := &models.Project{Name: "Gemini", BudgetCode: "GEM-" + p.BudgetCode, Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(second).Error)
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", appIDs[2]).UpdateColumn("project_id", second.ID).Error)
	for i, id := range []uint{p.ID, p.ID, second.ID} {
		require.NoError(t, db.Create(&models.ProjectMember{ProjectID: id, UserID: uint(i + 1), Status: models.ProjectMemberActive, AppID: &appIDs[i], JoinedAt: time.Now()}).Error)
	}
	for _, id := range []uint{p.ID, second.ID} {
		require.NoError(t, db.Create(&models.ProjectAsset{ProjectID: id, AssetType: models.ProjectAssetTool, AssetID: assetOf(models.ProjectAssetTool, tool.ID).ID}).Error)
	}
	tyk.apps, tyk.limits = nil, nil
	setToolAccess(t, svc, tool.ID, false)
	svc.ToolUpdated(ctx, tool.ID, 1)
	tyk.syncedOnce(t, appIDs)
}

// One SyncMCPGrantsOnce inside another leaves the sync to the outer one, a
// panic does not skip it, and a context that outlives it syncs by itself.
func TestSyncMCPGrantsOnce(t *testing.T) {
	svc, _, appIDs, _, _ := fanOutFixture(t, 2)
	tyk := hangTyk(t, svc, appIDs)
	var kept context.Context
	assert.Panics(t, func() {
		_ = svc.SyncMCPGrantsOnce(context.Background(), func(ctx context.Context) error {
			kept = ctx
			_ = svc.SyncMCPGrantsOnce(ctx, func(ctx context.Context) error {
				svc.syncAppMCPGrantsIn(ctx, appIDs[0], appIDs[1], appIDs[0])
				return nil
			})
			assert.Empty(t, tyk.apps)
			panic("change")
		})
	})
	tyk.syncedOnce(t, appIDs)

	svc.syncAppMCPGrantsIn(kept, appIDs[0])
	assert.Len(t, tyk.apps, 3)
}

// Apps of their own switched off or deleted by one request, with a Tyk that
// does not answer. One that fails does not keep the others from either.
func TestSeveralApps_WaitForTykOnce(t *testing.T) {
	for name, change := range map[string]func(context.Context, *Service, uint) error{
		"switched off": func(ctx context.Context, s *Service, id uint) error {
			_, err := s.SetAppActiveIn(ctx, id, false, 1)
			return err
		},
		"deleted": func(ctx context.Context, s *Service, id uint) error { return s.DeleteAppIn(ctx, id) },
	} {
		t.Run(name, func(t *testing.T) {
			s, db := setupAppTest(t)
			owner := createTestAppUser(t, s, "owner@example.com", "Owner")
			ids := make([]uint, 3)
			for i := range ids {
				app := &models.App{Name: "A", UserID: owner.ID, IsActive: true}
				require.NoError(t, app.Create(db))
				ids[i] = app.ID
			}
			tyk := hangTyk(t, s, ids)
			const missing = 999999
			require.NoError(t, s.SyncMCPGrantsOnce(context.Background(), func(ctx context.Context) error {
				for _, id := range []uint{ids[0], missing, ids[1], ids[2]} {
					assert.Equal(t, id == missing, change(ctx, s, id) != nil)
				}
				var active int64
				require.NoError(t, db.Model(&models.App{}).Where("is_active = ?", true).Count(&active).Error)
				assert.Zero(t, active)
				assert.Empty(t, tyk.apps, "no wait before the last App")
				return nil
			}))
			tyk.syncedOnce(t, ids)
		})
	}
}
