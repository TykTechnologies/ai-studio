package services

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-84 znqr.25: a user's delegation entitlements are what the user's
// groups reach through their catalogues: LLMs and routers, data sources,
// tools and MCP servers. Deleted groups and catalogues reach nothing; a
// user in no group is entitled to nothing; with group filtering off every
// user is unrestricted.
func TestDelegationEntitlements(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))

	mk := func(v any) { t.Helper(); require.NoError(t, db.Create(v).Error) }
	alice := &models.User{Email: "alice@example.test", Name: "Alice"}
	bob := &models.User{Email: "bob@example.test", Name: "Bob"}
	carol := &models.User{Email: "carol@example.test", Name: "Carol"}
	mk(alice)
	mk(bob)
	mk(carol)

	llm1 := &models.LLM{Name: "One", Vendor: models.OPENAI}
	llm2 := &models.LLM{Name: "Two", Vendor: models.OPENAI}
	llm3 := &models.LLM{Name: "Three", Vendor: models.OPENAI}
	mk(llm1)
	mk(llm2)
	mk(llm3)
	mr := &models.ModelRouter{Name: "Router", Slug: "router"}
	mk(mr)
	ds := &models.Datasource{Name: "Docs"}
	mk(ds)
	tool := &models.Tool{Name: "Search"}
	mk(tool)

	cat := &models.Catalogue{Name: "Main", LLMs: []models.LLM{*llm1, *llm2}, ModelRouters: []models.ModelRouter{*mr}}
	mk(cat)
	gone := &models.Catalogue{Name: "Gone", LLMs: []models.LLM{*llm3}}
	mk(gone)
	require.NoError(t, db.Delete(gone).Error)
	dcat := &models.DataCatalogue{Name: "Data", Datasources: []models.Datasource{*ds}}
	mk(dcat)
	tcat := &models.ToolCatalogue{Name: "Tools", Tools: []models.Tool{*tool}}
	mk(tcat)

	eng := &models.Group{Name: "Engineering", Users: []models.User{*alice}, Catalogues: []models.Catalogue{*cat, *gone},
		DataCatalogues: []models.DataCatalogue{*dcat}}
	mk(eng)
	ops := &models.Group{Name: "Ops", Users: []models.User{*alice, *bob}, Catalogues: []models.Catalogue{*cat},
		ToolCatalogues: []models.ToolCatalogue{*tcat}}
	mk(ops)
	old := &models.Group{Name: "Old", Users: []models.User{*carol}, Catalogues: []models.Catalogue{*cat}}
	mk(old)
	require.NoError(t, db.Delete(old).Error)

	got, err := delegationEntitlements(db, []uint{alice.ID, bob.ID, carol.ID, 999}, true)
	require.NoError(t, err)
	assert.Equal(t, &delegation.Entitlements{
		LLMs: []uint{llm1.ID, llm2.ID}, ModelRouters: []uint{mr.ID}, Datasources: []uint{ds.ID}, Tools: []uint{tool.ID},
	}, got[alice.ID], "both groups, deduplicated; not the deleted catalogue's LLM")
	assert.Equal(t, &delegation.Entitlements{LLMs: []uint{llm1.ID, llm2.ID}, ModelRouters: []uint{mr.ID}, Tools: []uint{tool.ID}}, got[bob.ID])
	assert.Equal(t, &delegation.Entitlements{}, got[carol.ID], "a deleted group entitles to nothing")
	assert.Equal(t, &delegation.Entitlements{}, got[999], "an unknown user is entitled to nothing")
	assert.False(t, got[carol.ID].HasLLM(llm1.ID))

	got, err = delegationEntitlements(db, []uint{alice.ID, carol.ID}, false)
	require.NoError(t, err)
	assert.True(t, got[carol.ID].Unrestricted, "no group filtering: everything")
	assert.True(t, got[carol.ID].HasLLM(llm3.ID))

	one, err := UserDelegationEntitlements(db, carol.ID)
	require.NoError(t, err)
	assert.Equal(t, !group_access.IsFilteringEnabled(), one.Unrestricted, "the edition decides")
}
