package grpc

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A no-op apply of an LLM by external_id (TAS-49) leaves the edge
// configuration snapshot, and so its checksum, as it was: edges are not
// marked pending by a reconcile that changed nothing.
func TestSnapshotChecksum_UnchangedByNoOpLLMApply(t *testing.T) {
	server, db := setupTestServer(t, nil)
	svc := services.NewService(db)
	apply := func(defaultModel string) services.ApplyResult[models.LLM] {
		t.Helper()
		res, err := services.Apply(context.Background(), db, svc.LLMApplyAdapter(), "llms/snapshot",
			&models.LLM{Name: "Snapshot LLM", Vendor: models.OPENAI, APIEndpoint: "https://api.openai.com/v1",
				APIKey: "sk-snapshot", Active: true, DefaultModel: defaultModel, AllowedModels: []string{"gpt-4o"}},
			services.ApplyOptions[models.LLM]{ManagedBy: "tyk-operator"})
		require.NoError(t, err)
		return res
	}
	checksum := func() string {
		t.Helper()
		// The checksum the hub computes and edges are compared with
		// (secrets normalised to digests of their plaintext).
		snapshot, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		require.NotEmpty(t, snapshot.Checksum)
		return snapshot.Checksum
	}

	require.True(t, apply("gpt-4o").Created)
	before := checksum()
	for i := 0; i < 2; i++ {
		assert.False(t, apply("gpt-4o").Changed)
		assert.Equal(t, before, checksum(), "no-op apply %d", i+1)
	}
	assert.True(t, apply("gpt-4o-mini").Changed)
	assert.NotEqual(t, before, checksum(), "a real change does change it")
}

// The same for a tool.
func TestSnapshotChecksum_UnchangedByNoOpToolApply(t *testing.T) {
	server, db := setupTestServer(t, nil)
	svc := services.NewService(db)
	spec := `{"openapi":"3.0.0","info":{"title":"T","version":"1"},"servers":[{"url":"https://api.example.com"}],` +
		`"paths":{"/items":{"get":{"operationId":"listItems","responses":{"200":{"description":"OK"}}}}}}`
	apply := func(desc string) services.ApplyResult[models.Tool] {
		t.Helper()
		tool := &models.Tool{Name: "Snapshot Tool", Description: desc, ToolType: models.ToolTypeREST,
			OASSpec: base64.StdEncoding.EncodeToString([]byte(spec)), Active: true}
		tool.AddOperation("listItems")
		res, err := services.Apply(context.Background(), db, svc.ToolApplyAdapter(), "tools/snapshot", tool,
			services.ApplyOptions[models.Tool]{ManagedBy: "tyk-operator"})
		require.NoError(t, err)
		return res
	}
	checksum := func() string {
		t.Helper()
		snapshot, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		return snapshot.Checksum
	}
	require.True(t, apply("a").Created)
	before := checksum()
	for i := 0; i < 2; i++ {
		assert.False(t, apply("a").Changed)
		assert.Equal(t, before, checksum(), "no-op apply %d", i+1)
	}
	assert.True(t, apply("b").Changed)
	assert.NotEqual(t, before, checksum())
}

// The same for a guardrail filter (its config compared as stored).
func TestSnapshotChecksum_UnchangedByNoOpFilterApply(t *testing.T) {
	server, db := setupTestServer(t, nil)
	svc := services.NewService(db)
	apply := func(action string) services.ApplyResult[models.Filter] {
		t.Helper()
		f := &models.Filter{Name: "Snapshot Guard", Description: "d", Kind: models.FilterKindGuardrail,
			Config: models.JSONMap{"provider": "builtin", "detectors": []any{map[string]any{"name": "secrets"}}, "on_detect": action}}
		res, err := services.Apply(context.Background(), db, svc.FilterApplyAdapter(), "guardrails/snapshot", f,
			services.ApplyOptions[models.Filter]{ManagedBy: "tyk-operator"})
		require.NoError(t, err)
		return res
	}
	checksum := func() string {
		t.Helper()
		snapshot, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		return snapshot.Checksum
	}
	require.True(t, apply("block").Created)
	before := checksum()
	for i := 0; i < 2; i++ {
		assert.False(t, apply("block").Changed)
		assert.Equal(t, before, checksum(), "no-op apply %d", i+1)
	}
	assert.True(t, apply("log").Changed)
	assert.NotEqual(t, before, checksum())
}

// The same for a datasource.
func TestSnapshotChecksum_UnchangedByNoOpDatasourceApply(t *testing.T) {
	server, db := setupTestServer(t, nil)
	svc := services.NewService(db)
	apply := func(desc string) services.ApplyResult[models.Datasource] {
		t.Helper()
		d := &models.Datasource{Name: "Snapshot DS", ShortDescription: desc, PrivacyScore: 10, DBSourceType: "pinecone",
			DBConnString: "https://vec.example", DBName: "idx", Active: true,
			Embedder: &models.Embedder{Vendor: models.OPENAI, Endpoint: "https://api.openai.com/v1", APIKey: "k", ModelName: "text-embedding-3-small"}}
		res, err := services.Apply(context.Background(), db, svc.DatasourceApplyAdapter(), "datasources/snapshot", d,
			services.ApplyOptions[models.Datasource]{ManagedBy: "tyk-operator"})
		require.NoError(t, err)
		return res
	}
	checksum := func() string {
		t.Helper()
		snapshot, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		return snapshot.Checksum
	}
	require.True(t, apply("a").Created)
	before := checksum()
	for i := 0; i < 2; i++ {
		assert.False(t, apply("a").Changed)
		assert.Equal(t, before, checksum(), "no-op apply %d", i+1)
	}
	assert.True(t, apply("b").Changed)
}
