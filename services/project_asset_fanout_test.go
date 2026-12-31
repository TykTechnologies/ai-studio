package services

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Asset fan-out (midsommar-clean-uise.7): a project's asset change reaches
// every member App in one transaction.

// fanOutFixture makes n member Apps of one project holding llm and tool.
func fanOutFixture(t *testing.T, n int) (svc *Service, p *models.Project, appIDs []uint, llm *models.LLM, tool *models.Tool) {
	t.Helper()
	svc, _ = setupAppTest(t)
	p, appIDs, llm, tool = fanOutOn(t, svc, n)
	return svc, p, appIDs, llm, tool
}

// fanOutOn is fanOutFixture on a given service.
func fanOutOn(t *testing.T, svc *Service, n int) (p *models.Project, appIDs []uint, llm *models.LLM, tool *models.Tool) {
	t.Helper()
	db := svc.DB
	run := fmt.Sprint(time.Now().UnixNano()) // a shared Postgres keeps earlier runs
	llm = createTestAppLLM(t, svc, "fan-llm-"+run, 10)
	tool = createTestAppToolWithPrivacy(t, svc, "fan-tool-"+run, 5)
	p = &models.Project{Name: "Apollo", BudgetCode: "APL-" + run, Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	for i := 0; i < n; i++ {
		owner := createTestAppUser(t, svc, fmt.Sprintf("m%d-%s@example.test", i, run), fmt.Sprintf("M%d", i))
		app, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{
			ProjectID: p.ID, OwnerID: owner.ID, Name: fmt.Sprintf("Apollo: M%d", i),
			Assets: []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), assetOf(models.ProjectAssetTool, tool.ID)},
		})
		require.NoError(t, err)
		appIDs = append(appIDs, app.ID)
	}
	return p, appIDs, llm, tool
}

// appAssetIDs lists an App's LLM and tool ids.
func appAssetIDs(t *testing.T, svc *Service, appID uint) (llms, tools []uint) {
	t.Helper()
	require.NoError(t, svc.DB.Table("app_llms").Where("app_id = ?", appID).Order("llm_id").Pluck("llm_id", &llms).Error)
	require.NoError(t, svc.DB.Table("app_tools").Where("app_id = ?", appID).Order("tool_id").Pluck("tool_id", &tools).Error)
	return llms, tools
}

func TestApplyMemberAppAssets(t *testing.T) {
	svc, _, appIDs, llm, _ := fanOutFixture(t, 50)
	extra := createTestAppLLM(t, svc, "fan-llm-2", 10)
	// One App's guardrail capability was attested: a change to its
	// resources clears it.
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id = ?", appIDs[3]).UpdateColumn("guardrail_capability", "attested").Error)
	before := time.Now().Add(-time.Second)
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id IN ?", appIDs).UpdateColumn("updated_at", before).Error)

	set := []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID), assetOf(models.ProjectAssetLLM, extra.ID)}
	var after func()
	err := svc.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		after, err = svc.ApplyMemberAppAssets(context.Background(), tx, appIDs, set, 1)
		return err
	})
	require.NoError(t, err)
	require.NotNil(t, after)
	after()

	for _, id := range appIDs {
		llms, tools := appAssetIDs(t, svc, id)
		assert.Equal(t, []uint{llm.ID, extra.ID}, llms, "App %d", id)
		assert.Empty(t, tools, "App %d: the tool left the set", id)
	}
	var moved int64
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id IN ? AND updated_at > ?", appIDs, before).Count(&moved).Error)
	assert.EqualValues(t, 50, moved, "every App's updated_at moves")
	var cap models.App
	require.NoError(t, svc.DB.First(&cap, appIDs[3]).Error)
	assert.Empty(t, cap.GuardrailCapability)
	require.NotNil(t, cap.GuardrailCapabilityResetBy)
	assert.EqualValues(t, 1, *cap.GuardrailCapabilityResetBy)
	// Of all this only the capability waits for a push, and it is listed.
	require.NoError(t, models.MarkNamespacePushed(svc.DB, "default", before))
	pending, err := NewSyncStatusService(svc.DB).GetPendingChanges("default")
	require.NoError(t, err)
	listed := map[string][]uint{}
	for _, c := range pending.Changes {
		listed[c.Type] = append(listed[c.Type], c.ID)
	}
	assert.Equal(t, []uint{appIDs[3]}, listed["guardrail_capability"])
	assert.NotContains(t, listed, "app")
}

// An App attested after the change read it is cleared too: the attestation
// did not see the new resources.
func TestApplyMemberAppAssets_ClearsAnAttestationMadeMeanwhile(t *testing.T) {
	svc, _, appIDs, llm, _ := fanOutFixture(t, 2)
	attested := false
	require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register("test:attest_meanwhile", func(tx *gorm.DB) {
		if !attested && tx.Statement.Table == "app_llms" {
			attested = true
			require.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE apps SET guardrail_capability = 'read_only' WHERE id = ?", appIDs[1]).Error)
		}
	}))
	t.Cleanup(func() { _ = svc.DB.Callback().Create().Remove("test:attest_meanwhile") })
	require.NoError(t, svc.DB.Transaction(func(tx *gorm.DB) error {
		_, err := svc.ApplyMemberAppAssets(context.Background(), tx, appIDs, []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID)}, 1)
		return err
	}))
	require.True(t, attested)
	var app models.App
	require.NoError(t, svc.DB.First(&app, appIDs[1]).Error)
	assert.Empty(t, app.GuardrailCapability)
	assert.NotNil(t, app.GuardrailCapabilityResetAt)
	var other models.App
	require.NoError(t, svc.DB.First(&other, appIDs[0]).Error)
	assert.Nil(t, other.GuardrailCapabilityResetAt, "it had no attestation to clear")
}

// A failure part-way leaves every App as it was.
func TestApplyMemberAppAssets_FailureChangesNoApp(t *testing.T) {
	svc, _, appIDs, llm, tool := fanOutFixture(t, 50)
	extra := createTestAppLLM(t, svc, "fan-llm-2", 10)
	fail := errors.New("injected failure")
	require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register("test:fail_app_tools", func(db *gorm.DB) {
		if db.Statement.Table == "app_tools" {
			db.AddError(fail)
		}
	}))
	t.Cleanup(func() { _ = svc.DB.Callback().Create().Remove("test:fail_app_tools") })

	// LLMs are written before tools: the failure lands after the first
	// table changed for every App.
	set := []projects.Asset{assetOf(models.ProjectAssetLLM, extra.ID), assetOf(models.ProjectAssetTool, tool.ID)}
	err := svc.DB.Transaction(func(tx *gorm.DB) error {
		_, err := svc.ApplyMemberAppAssets(context.Background(), tx, appIDs, set, 1)
		return err
	})
	require.ErrorIs(t, err, fail)
	for _, id := range appIDs {
		llms, tools := appAssetIDs(t, svc, id)
		assert.Equal(t, []uint{llm.ID}, llms, "App %d unchanged", id)
		assert.Equal(t, []uint{tool.ID}, tools, "App %d unchanged", id)
	}
}

func TestApplyMemberAppAssets_Refusals(t *testing.T) {
	svc, _, appIDs, llm, _ := fanOutFixture(t, 1)
	run := func(ids []uint, set []projects.Asset) error {
		return svc.DB.Transaction(func(tx *gorm.DB) error {
			_, err := svc.ApplyMemberAppAssets(context.Background(), tx, ids, set, 0)
			return err
		})
	}
	// An asset deleted since the validation.
	gone := createTestAppLLM(t, svc, "gone", 10)
	require.NoError(t, svc.DB.Delete(gone).Error)
	assert.ErrorIs(t, run(appIDs, []projects.Asset{assetOf(models.ProjectAssetLLM, gone.ID)}), projects.ErrValidation)
	// An ordinary App is never fanned out to.
	plain := &models.App{Name: "plain", UserID: 1}
	require.NoError(t, svc.DB.Create(plain).Error)
	assert.ErrorIs(t, run([]uint{appIDs[0], plain.ID}, []projects.Asset{assetOf(models.ProjectAssetLLM, llm.ID)}), projects.ErrConflict)
	// Nothing to do.
	assert.NoError(t, run(nil, nil))
}

func TestEdgeReach(t *testing.T) {
	svc, _, appIDs, _, _ := fanOutFixture(t, 2)
	ctx := context.Background()

	// No edges: nothing reaches one.
	n, ns, err := svc.EdgeReach(ctx, appIDs)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Empty(t, ns)

	require.NoError(t, svc.DB.Create(&models.EdgeInstance{EdgeID: "e-default", Namespace: ""}).Error)
	require.NoError(t, svc.DB.Create(&models.EdgeInstance{EdgeID: "e-eu", Namespace: "eu"}).Error)
	// One member App filed under "us" reaches no edge; the global one
	// reaches both namespaces.
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id = ?", appIDs[1]).UpdateColumn("namespace", "us").Error)
	n, ns, err = svc.EdgeReach(ctx, appIDs)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, []string{"default", "eu"}, ns)
}
