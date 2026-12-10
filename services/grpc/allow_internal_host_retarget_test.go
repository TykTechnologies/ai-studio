package grpc

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// C-M6: the plugin management API cannot set an asset's "Allow internal
// host" switch, so an update that gives an LLM, tool or datasource new
// hosts clears it; one that keeps the hosts keeps it.
func TestManagementAPI_RetargetClearsAllowInternalHost(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	svc := services.NewService(db)
	server := NewAIStudioManagementServer(svc)
	allow := func(model any, id uint) {
		require.NoError(t, db.Model(model).Where("id = ?", id).Update("allow_internal_host", true).Error)
	}

	t.Run("llm", func(t *testing.T) {
		created, err := server.CreateLLM(ctx, &pb.CreateLLMRequest{Name: "local", Vendor: string(models.OLLAMA), DefaultModel: "llama3",
			ApiEndpoint: "http://10.0.0.5:11434", Active: true})
		require.NoError(t, err)
		id := created.Llm.Id
		allow(&models.LLM{}, uint(id))
		update := func(endpoint string) {
			_, err := server.UpdateLLM(ctx, &pb.UpdateLLMRequest{LlmId: id, Name: "local", DefaultModel: "llama3",
				ApiEndpoint: endpoint, ApiKey: "[redacted]", Active: true})
			require.NoError(t, err)
		}
		stored := func() bool {
			llm, err := svc.GetLLMByID(uint(id))
			require.NoError(t, err)
			return llm.AllowInternalHost
		}
		update("http://10.0.0.5:11434/v1")
		assert.True(t, stored(), "same host")
		update("http://10.0.0.6:11434")
		assert.False(t, stored(), "new host")
	})

	t.Run("tool", func(t *testing.T) {
		spec := func(host string) string {
			return base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"http://` +
				host + `:8080"}],"paths":{"/x":{"get":{"operationId":"getX","responses":{"200":{"description":"ok"}}}}}}`))
		}
		tool, err := svc.CreateTool("Internal", "d", models.ToolTypeREST, spec("10.0.0.5"), 1, "", "")
		require.NoError(t, err)
		allow(&models.Tool{}, tool.ID)
		update := func(host, description string) {
			_, err := server.UpdateTool(ctx, &pb.UpdateToolRequest{ToolId: uint32(tool.ID), Name: "Internal", Description: description,
				ToolType: models.ToolTypeREST, OasSpec: spec(host), PrivacyScore: 1})
			require.NoError(t, err)
		}
		stored := func() bool {
			got, err := svc.GetToolByID(tool.ID)
			require.NoError(t, err)
			return got.AllowInternalHost
		}
		update("10.0.0.5", "edited")
		assert.True(t, stored(), "same host")
		update("10.0.0.6", "edited")
		assert.False(t, stored(), "new host")
	})

	t.Run("datasource", func(t *testing.T) {
		ds, err := svc.CreateDatasource("Docs", "s", "l", "", "", 1, 0, nil, "postgres://u:p@10.0.0.5:5432/vec", "pgvector", "", "db",
			services.EmbedderInput{}, true)
		require.NoError(t, err)
		allow(&models.Datasource{}, ds.ID)
		update := func(conn string) {
			_, err := server.UpdateDatasource(ctx, &pb.UpdateDatasourceRequest{DatasourceId: uint32(ds.ID), Name: "Docs",
				PrivacyScore: 1, DbConnString: conn, DbSourceType: "pgvector", DbName: "db", Active: true})
			require.NoError(t, err)
		}
		stored := func() bool {
			got, err := svc.GetDatasourceByID(ds.ID)
			require.NoError(t, err)
			return got.AllowInternalHost
		}
		update("") // keeps the stored connection
		assert.True(t, stored(), "connection kept")
		update("postgres://u:p@10.0.0.5:5432/other")
		assert.True(t, stored(), "same host")
		update("postgres://u:p@10.0.0.6:5432/vec")
		assert.False(t, stored(), "new host")
	})
}
