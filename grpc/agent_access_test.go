package grpc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What the portal says an agent can reach (services.AgentAccessOf) is what
// some edge serves to that agent: the grants the hub sends for its App that
// name an object in the same snapshot. For an agent in every namespace and
// one in one, with objects on and off, global, in its namespace and in
// another, and under both spellings of the default namespace a row can have.
func TestAgentAccess_IsWhatTheEdgesServe(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)

	var (
		llms    []models.LLM
		tools   []models.Tool
		sources []models.Datasource
		models_ []models.ModelRouter
		sems    []models.SemanticRouter
	)
	for _, ns := range []string{"", "eu", "us", "default", "global"} {
		for _, on := range []bool{true, false} {
			n := fmt.Sprintf("x%s-%t", ns, on)
			llms = append(llms, models.LLM{Name: "LLM " + n, Vendor: models.OPENAI, APIKey: "k", APIEndpoint: "https://api.example.com/v1", DefaultModel: "m", Active: on, Namespace: ns})
			tools = append(tools, models.Tool{Name: "Tool " + n, ToolType: models.ToolTypeREST, Active: on, Namespace: ns})
			sources = append(sources, models.Datasource{Name: "DS " + n, Active: on, Namespace: ns})
			models_ = append(models_, models.ModelRouter{Name: "MR " + n, Slug: "mr-" + n, Active: on, Namespace: ns})
			sems = append(sems, models.SemanticRouter{Name: "SR " + n, Slug: "sr-" + n, Active: on, Namespace: ns})
		}
	}
	for _, rows := range []any{&llms, &tools, &sources, &models_, &sems} {
		require.NoError(t, db.Create(rows).Error)
	}
	// Create writes the column defaults over a false.
	for _, tool := range tools {
		require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", tool.ID).UpdateColumn("active", strings.HasSuffix(tool.Name, "-true")).Error)
	}

	// Routers by their embedder: its LLM in another namespace, gone, in the
	// router's own, or none (standalone).
	embedder := func(name string, llm *models.LLM) *uint {
		e := &models.Embedder{Name: name, Vendor: models.OPENAI, ModelName: "embed"}
		if llm != nil {
			e.LLMID, e.Vendor = &llm.ID, ""
		}
		require.NoError(t, db.Omit("LLM").Create(e).Error)
		return &e.ID
	}
	embedLLM := func(ns string) *models.LLM {
		l := &models.LLM{Name: "embed " + ns, Vendor: models.OPENAI, APIKey: "k", APIEndpoint: "https://api.example.com/v1", Namespace: ns}
		require.NoError(t, db.Create(l).Error)
		return l
	}
	gone := embedLLM("")
	goneID := embedder("LLM gone", gone)
	require.NoError(t, db.Delete(gone).Error)
	removed := embedder("removed", nil)
	require.NoError(t, db.Delete(&models.Embedder{}, *removed).Error)
	for name, r := range map[string]struct {
		ns       string
		embedder *uint
	}{
		"other-namespace": {"", embedder("us", embedLLM("us"))},
		"llm-gone":        {"", goneID},
		"embedder-gone":   {"", removed},
		"own-namespace":   {"eu", embedder("eu", embedLLM("eu"))},
		"standalone":      {"eu", embedder("standalone", nil)},
	} {
		row := models.SemanticRouter{Name: "SR " + name, Slug: "sr-" + name, Active: true, Namespace: r.ns, EmbedderID: r.embedder}
		require.NoError(t, db.Omit("Embedder").Create(&row).Error)
		sems = append(sems, row)
	}
	extraRouters := map[string]int{"": 2, "eu": 2}

	// How many of each kind: a row under "global" is sent to no edge.
	for ns, want := range map[string]int{"": 4, "eu": 2, "default": 2, "global": 0} {
		t.Run("agent in namespace "+fmt.Sprintf("%q", ns), func(t *testing.T) {
			app := &models.App{Name: "agent " + ns, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive, IsActive: true, Namespace: ns,
				LLMs: llms, Tools: tools, Datasources: sources, ModelRouters: models_, SemanticRouters: sems}
			require.NoError(t, db.Omit("LLMs.*", "Tools.*", "Datasources.*", "ModelRouters.*", "SemanticRouters.*").Create(app).Error)

			served := map[string][]uint32{}
			for _, edge := range []string{"default", "eu", "us"} {
				snap, err := server.getConfigurationSnapshot(edge)
				require.NoError(t, err)
				i := slices.IndexFunc(snap.Apps, func(a *pb.AppConfig) bool { return a.Id == uint32(app.ID) })
				if i < 0 {
					continue
				}
				a := snap.Apps[i]
				add := func(kind string, granted []uint32, present func(uint32) bool) {
					for _, id := range granted {
						if present(id) && !slices.Contains(served[kind], id) {
							served[kind] = append(served[kind], id)
						}
					}
				}
				add("llm", a.LlmIds, func(id uint32) bool {
					return slices.ContainsFunc(snap.Llms, func(o *pb.LLMConfig) bool { return o.Id == id })
				})
				add("tool", a.ToolIds, func(id uint32) bool {
					return slices.ContainsFunc(snap.Tools, func(o *pb.ToolConfig) bool { return o.Id == id })
				})
				add("datasource", a.DatasourceIds, func(id uint32) bool {
					return slices.ContainsFunc(snap.Datasources, func(o *pb.DatasourceConfig) bool { return o.Id == id })
				})
				add("model_router", a.ModelRouterIds, func(id uint32) bool {
					return slices.ContainsFunc(snap.ModelRouters, func(o *pb.ModelRouterConfig) bool { return o.Id == id })
				})
				add("semantic_router", a.SemanticRouterIds, func(id uint32) bool {
					return slices.ContainsFunc(snap.SemanticRouters, func(o *pb.SemanticRouterConfig) bool { return o.Id == id })
				})
			}

			access, err := services.AgentAccessOf(db, app.ID)
			require.NoError(t, err)
			said := map[string][]uint32{}
			for _, m := range access.Models {
				said[m.Kind] = append(said[m.Kind], uint32(m.ID))
			}
			for _, o := range access.Tools {
				said["tool"] = append(said["tool"], uint32(o.ID))
			}
			for _, o := range access.Datasources {
				said["datasource"] = append(said["datasource"], uint32(o.ID))
			}
			for _, kind := range []string{"llm", "tool", "datasource", "model_router", "semantic_router"} {
				n := want
				if kind == "semantic_router" {
					n += extraRouters[ns]
				}
				assert.Len(t, served[kind], n, kind)
				assert.ElementsMatch(t, served[kind], said[kind], kind)
			}
		})
	}
}
