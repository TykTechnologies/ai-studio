package services

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An App edit is one transaction with the App's row locked. These changes
// overlap with one and take the same rows, in the same order: on another one
// Postgres ends either change with a deadlock. SQLite has one writer.

const lockOrderRounds = 2

// overlap runs the changes at the same time, each pausing after it wrote to
// one of tables, so that every one holds its first lock before the next.
func overlap(t *testing.T, db *gorm.DB, tables []string, changes ...func() error) {
	t.Helper()
	pause := func(tx *gorm.DB) {
		for _, table := range tables {
			if tx.Statement.Table == table {
				time.Sleep(40 * time.Millisecond)
			}
		}
	}
	cb := db.Callback()
	require.NoError(t, cb.Create().After("gorm:create").Register("test:pause", pause))
	require.NoError(t, cb.Delete().After("gorm:delete").Register("test:pause", pause))
	require.NoError(t, cb.Raw().After("gorm:raw").Register("test:pause", func(*gorm.DB) { time.Sleep(40 * time.Millisecond) }))
	defer func() {
		_ = cb.Create().Remove("test:pause")
		_ = cb.Delete().Remove("test:pause")
		_ = cb.Raw().Remove("test:pause")
	}()
	start, errs := make(chan struct{}), make(chan error, len(changes))
	for _, change := range changes {
		go func() {
			<-start
			errs <- change()
		}()
	}
	close(start)
	for range changes {
		select {
		case err := <-errs:
			assert.NoError(t, err)
		case <-time.After(20 * time.Second):
			t.Fatal("a change did not return within 20s")
		}
	}
}

func TestAppEditLockOrder_Postgres(t *testing.T) {
	svc := setupIsolatedPostgresService(t)
	t.Run("two edits", func(t *testing.T) { oppositeAppEdits(t, svc) })
	t.Run("a project change", func(t *testing.T) { projectChangeDuringAppEdits(t, svc) })
	t.Run("a change that moves the Apps' updated_at", func(t *testing.T) { touchDuringAppEdits(t, svc) })
}

// touchDuringAppEdits deletes a router, and refreshes a plugin instance, that
// Apps being edited hold: both write to all of those Apps.
func touchDuringAppEdits(t *testing.T, svc *Service) {
	user := createTestAppUser(t, svc, "touch@example.test", "T")
	plugin := createTestPlugin(t, svc.DB, "touch-kb")
	prt := &models.PluginResourceType{PluginID: plugin.ID, Slug: "touch-kb", Name: "KB", AccessGrantedViaApp: true, IsActive: true}
	require.NoError(t, svc.DB.Create(prt).Error)
	client := withLoadedResourcePlugin(svc, plugin.ID, map[string][]*pb.ResourceInstanceProto{"touch-kb": {{Id: "a", Name: "0", IsActive: true}}})
	defer func() { svc.AIStudioPluginManager = nil }()
	var apps []uint
	for range 2 {
		app, err := svc.CreateApp("touch", "", user.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		apps = append(apps, app.ID)
	}
	for i := range lockOrderRounds {
		router := &models.ModelRouter{Name: fmt.Sprintf("touch-%d", i), Slug: fmt.Sprintf("touch-%d", i)}
		require.NoError(t, svc.DB.Create(router).Error)
		for _, id := range slices.Backward(apps) {
			_, err := svc.UpdateApp(id, "touch", "", user.ID, nil, nil, nil, nil, nil, nil, WithModelRouters([]uint{router.ID}))
			require.NoError(t, err)
			require.NoError(t, svc.SetAppPluginResources(id, prt.ID, []string{"a"}))
		}
		client.instances["touch-kb"][0].Name = fmt.Sprint(i + 1)
		edit := func(id uint) func() error {
			return func() error {
				if _, err := svc.UpdateApp(id, "touch", "", user.ID, nil, nil, nil, nil, nil, nil, WithModelRouters(nil)); err != nil {
					return err
				}
				return svc.SetAppPluginResources(id, prt.ID, nil)
			}
		}
		overlap(t, svc.DB, []string{"app_model_routers", "app_plugin_resources", "apps"}, edit(apps[0]), edit(apps[1]),
			func() error { return router.Delete(svc.DB) },
			func() error {
				_, err := svc.updateAppInstanceDetails(prt.ID, client.instances["touch-kb"][0])
				return err
			})
	}
}

// oppositeAppEdits edits two Apps with the same assets, named in opposite orders.
func oppositeAppEdits(t *testing.T, svc *Service) {
	user := createTestAppUser(t, svc, "o@example.test", "O")
	var llms, tools, sources []uint
	for i := range 2 {
		llm := createTestAppLLM(t, svc, fmt.Sprintf("llm-%d", i), 10)
		require.NoError(t, svc.DB.Model(llm).Update("api_key", fmt.Sprintf("$SECRET/llm-%d", i)).Error)
		tool := &models.Tool{Name: fmt.Sprintf("tool-%d", i), ToolType: models.ToolTypeREST, AuthKey: fmt.Sprintf("$SECRET/tool-%d", i)}
		require.NoError(t, tool.Create(svc.DB))
		ds := &models.Datasource{Name: fmt.Sprintf("ds-%d", i), UserID: user.ID, DBConnAPIKey: fmt.Sprintf("$SECRET/ds-%d", i)}
		require.NoError(t, ds.Create(svc.DB))
		llms, tools, sources = append(llms, llm.ID), append(tools, tool.ID), append(sources, ds.ID)
	}
	var refs int64
	require.NoError(t, svc.DB.Model(&models.SecretReference{}).Count(&refs).Error)
	require.EqualValues(t, 6, refs)
	var apps []uint
	for range 2 {
		app, err := svc.CreateApp("bot", "", user.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		apps = append(apps, app.ID)
	}
	reversed := func(ids []uint) []uint { ids = slices.Clone(ids); slices.Reverse(ids); return ids }
	for name, set := range map[string][3][]uint{"datasources": {sources, llms[:1], nil}, "llms": {nil, llms, nil}, "tools": {nil, nil, tools}} {
		t.Run(name, func(t *testing.T) {
			for range lockOrderRounds {
				edit := func(app uint, order func([]uint) []uint) func() error {
					ids := [3][]uint{}
					for i := range set {
						if set[i] != nil {
							ids[i] = order(set[i])
						}
					}
					return func() error {
						_, err := svc.UpdateApp(app, "bot", "", user.ID, ids[0], ids[1], ids[2], nil, nil, nil)
						return err
					}
				}
				overlap(t, svc.DB, []string{"secret_references"},
					edit(apps[0], func(ids []uint) []uint { return ids }), edit(apps[1], reversed))
			}
		})
	}
}

func projectChangeDuringAppEdits(t *testing.T, svc *Service) {
	ctx := context.Background()
	p, appIDs, llm, tool := fanOutOn(t, svc, 2)
	assets := []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), assetOf(models.ProjectAssetTool, tool.ID)}
	for _, a := range assets {
		require.NoError(t, svc.DB.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: a.Type, AssetID: a.ID}).Error)
	}
	for _, id := range appIDs {
		require.NoError(t, svc.DB.Create(&models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent,
			Status: models.ProjectMemberActive, AppID: &id, JoinedAt: time.Now()}).Error)
	}
	edit := func(id uint, tools ...uint) func() error {
		var app models.App
		require.NoError(t, svc.DB.First(&app, id).Error)
		return func() error {
			_, err := svc.UpdateApp(id, app.Name, "", app.UserID, nil, []uint{llm.ID}, tools, nil, nil, nil, asProjectHost())
			return err
		}
	}
	grants := []string{"app_llms", "app_tools"}
	t.Run("the project's assets", func(t *testing.T) {
		for range lockOrderRounds {
			overlap(t, svc.DB, grants, edit(appIDs[0], tool.ID), edit(appIDs[1], tool.ID), func() error {
				return svc.DB.Transaction(func(tx *gorm.DB) error {
					_, err := svc.ApplyMemberAppAssets(ctx, tx, []uint{appIDs[1], appIDs[0]}, assets, 0)
					return err
				})
			})
		}
	})
	t.Run("a tool's access", func(t *testing.T) {
		for i := range 2 * lockOrderRounds {
			// Out of line: the Apps hold the tool and it is chat only, or the
			// other way round.
			grant := i%2 == 1
			require.NoError(t, svc.DB.Exec("DELETE FROM app_tools").Error)
			if !grant {
				for _, id := range appIDs {
					require.NoError(t, svc.DB.Exec("INSERT INTO app_tools (app_id, tool_id) VALUES (?, ?)", id, tool.ID).Error)
				}
			}
			setToolAccess(t, svc, tool.ID, grant)
			var edited []uint
			if grant {
				edited = []uint{tool.ID}
			}
			overlap(t, svc.DB, grants, edit(appIDs[0], edited...), edit(appIDs[1], edited...),
				func() error { return svc.syncMemberAppTool(ctx, tool.ID, 0) })
		}
	})
}
