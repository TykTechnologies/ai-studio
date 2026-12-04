package grpc

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	sr "github.com/TykTechnologies/midsommar/v2/pkg/semanticrouting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A router saved with an edge namespace reaches that namespace's edges only;
// a global one reaches every edge (GH #1086).
func TestSnapshot_RoutersFollowTheirNamespace(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, APIEndpoint: "https://x", APIKey: "sk", Active: true}
	require.NoError(t, db.Create(llm).Error)
	embedder := &models.Embedder{Name: "e", Vendor: models.OLLAMA, Endpoint: "http://ollama:11434", ModelName: "nomic"}
	require.NoError(t, db.Create(embedder).Error)

	for _, ns := range []string{"", "qa"} {
		slug := "global"
		if ns != "" {
			slug = ns
		}
		require.NoError(t, db.Create(&models.ModelRouter{Name: slug, Slug: slug, Active: true, Namespace: ns, Pools: []*models.ModelPool{{
			Name: "all", ModelPattern: "*",
			Vendors: []*models.PoolVendor{{LLMID: llm.ID, Weight: 1, Active: true}},
		}}}).Error)
		r := &models.SemanticRouter{Name: slug, Slug: slug, Active: true, Namespace: ns, EmbedderID: &embedder.ID,
			Settings: sr.Settings{DefaultRoute: "a"},
			Routes:   []sr.Route{{Name: "a", Utterances: []string{"hi"}, Target: sr.Target{Type: sr.TargetLLM, LLMID: llm.ID, Model: "m"}}}}
		require.NoError(t, r.Create(db))
	}

	slugs := func(namespace string) (modelRouters, semanticRouters []string) {
		snap, err := server.getConfigurationSnapshot(namespace)
		require.NoError(t, err)
		for _, r := range snap.ModelRouters {
			modelRouters = append(modelRouters, r.Slug)
		}
		for _, r := range snap.SemanticRouters {
			semanticRouters = append(semanticRouters, r.Slug)
		}
		return modelRouters, semanticRouters
	}

	mr, sem := slugs("qa")
	assert.ElementsMatch(t, []string{"global", "qa"}, mr, "qa edges get the global and the qa model router")
	assert.ElementsMatch(t, []string{"global", "qa"}, sem, "qa edges get the global and the qa semantic router")

	mr, sem = slugs("")
	assert.Equal(t, []string{"global"}, mr, "global edges do not get the qa model router")
	assert.Equal(t, []string{"global"}, sem, "global edges do not get the qa semantic router")

	mr, sem = slugs("prod")
	assert.Equal(t, []string{"global"}, mr, "another namespace does not get the qa model router")
	assert.Equal(t, []string{"global"}, sem, "another namespace does not get the qa semantic router")
}
