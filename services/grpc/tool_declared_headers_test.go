package grpc

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	pb "github.com/TykTechnologies/midsommar/v2/proto/ai_studio_management"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Plugins' CallToolOperation can carry model output in headers_json, so
// only the headers the operation declares reach the tool (TAS-91, C-L4).
func TestPluginCallToolOperation_OnlyDeclaredHeaders(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"%s"}],
"paths":{"/items":{"get":{"operationId":"listItems","parameters":[
  {"name":"X-Request-Id","in":"header","schema":{"type":"string"}}],
  "responses":{"200":{"description":"ok"}}}}}}`, upstream.URL)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, studiodb.Migrate(db))
	service := services.NewService(db)
	tool, err := service.CreateTool("Header tool", "d", "REST", base64.StdEncoding.EncodeToString([]byte(spec)), 0, "", "")
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", tool.ID).Update("allow_internal_host", true).Error)

	resp, err := NewToolsServer(service).CallToolOperation(context.Background(), &pb.CallToolOperationRequest{
		ToolId:      uint32(tool.ID),
		OperationId: "listItems",
		HeadersJson: `{"x-request-id":["r1"],"X-Forwarded-For":["10.0.0.1"],"X-User-Email":["admin@example.com"]}`,
	})
	require.NoError(t, err)
	require.True(t, resp.GetSuccess(), resp.GetErrorMessage())

	mu.Lock()
	defer mu.Unlock()
	require.NotNil(t, got)
	assert.Equal(t, "r1", got.Get("X-Request-Id"))
	assert.Empty(t, got.Get("X-Forwarded-For"))
	assert.Empty(t, got.Get("X-User-Email"))
}
