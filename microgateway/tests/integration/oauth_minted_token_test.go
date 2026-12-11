// tests/integration/oauth_minted_token_test.go
//
// An MCP OAuth access token minted on the hub after the edge's last
// configuration snapshot (C-H1) works on the edge's tool route on the first
// request: the edge asks the control plane about it by hash and stores it
// with its App and OAuth client. The control plane is a fake that answers
// as Studio's ValidateAccessToken does (grpc/access_token_validation_test.go
// covers the hub's side).
package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

const (
	mintedAppID  = 61
	mintedToolID = 62
)

// mintedTokenHub answers ValidateAccessToken for the tokens it was given.
type mintedTokenHub struct {
	mu     sync.Mutex
	tokens map[string]*pb.AccessTokenValidationResponse // by hash
	calls  atomic.Int64
}

func (h *mintedTokenHub) mint(token string) {
	sum := sha256.Sum256([]byte(token))
	hash := fmt.Sprintf("%x", sum[:])
	now := timestamppb.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tokens[hash] = &pb.AccessTokenValidationResponse{
		Valid: true,
		Token: &pb.AccessTokenConfig{Id: 900, TokenHash: hash, ClientId: "minted-client", UserId: 5, AppId: mintedAppID,
			Scope: "mcp", ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), CreatedAt: now, UpdatedAt: now},
		App:    &pb.AppConfig{Id: mintedAppID, Name: "minted", UserId: 5, IsActive: true, ToolIds: []uint32{mintedToolID}, CreatedAt: now, UpdatedAt: now},
		Client: &pb.OAuthClientConfig{Id: 77, ClientId: "minted-client", ClientName: "MCP client", ClientSecretHash: "x", UserId: 5, Scope: "mcp", CreatedAt: now, UpdatedAt: now},
	}
}

func (h *mintedTokenHub) ValidateAccessToken(_ context.Context, req *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error) {
	h.calls.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if resp, ok := h.tokens[req.TokenHash]; ok {
		return resp, nil
	}
	return &pb.AccessTokenValidationResponse{NotFound: true, ErrorMessage: "invalid or expired access token"}, nil
}

func TestEdge_FreshlyMintedOAuthTokenWorksOnFirstRequest(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the tool upstream is on 127.0.0.1

	var toolHits atomic.Int64
	toolSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		toolHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"forecast":"sunny"}`)
	}))
	t.Cleanup(toolSrv.Close)

	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{
		Type: "sqlite", DSN: filepath.Join(t.TempDir(), "minted.db"),
		MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, mgwdb.Migrate(db))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: lkgTrafficKey, JWTSecret: "test-secret-key"},
		Analytics:     config.AnalyticsConfig{Enabled: true, BufferSize: 1, FlushInterval: 100 * time.Millisecond},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
	}
	container, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)

	// The last snapshot has the tool, but neither the App the token is
	// bound to, nor the token, nor its client.
	created := timestamppb.New(time.Now().Add(-time.Hour))
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Weather","version":"1.0.0"},"servers":[{"url":"%s"}],"paths":{"/forecast":{"get":{"operationId":"getForecast","responses":{"200":{"description":"ok"}}}}}}`, toolSrv.URL)
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: "1", Checksum: "minted-token", SnapshotTime: timestamppb.Now(),
		Tools: []*pb.ToolConfig{{
			Id: mintedToolID, Name: "Weather", Slug: "minted-tool", ToolType: "REST", IsActive: true,
			OasSpec: base64.StdEncoding.EncodeToString([]byte(spec)), AvailableOperations: "getForecast",
			CreatedAt: created, UpdatedAt: created,
		}},
	}))

	hub := &mintedTokenHub{tokens: map[string]*pb.AccessTokenValidationResponse{}}
	container.AccessTokens = hub

	srv, err := server.New(cfg, container, "test", "test", "test")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("server exited: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	waitForHealthy(t, baseURL)

	const token = "mcpat_0123456789abcdef0123456789abcdef0123456789abcdef0123456789ab"
	hub.mint(token) // on the hub, after the snapshot

	// The token works on the tool's MCP transport.
	status, body := mcpInitializePost(t, baseURL+"/tools/minted-tool/mcp", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.EqualValues(t, 1, hub.calls.Load())

	// Stored: the next request needs no lookup.
	status, body = mcpInitializePost(t, baseURL+"/tools/minted-tool/mcp", token)
	require.Equal(t, http.StatusOK, status, string(body))
	assert.EqualValues(t, 1, hub.calls.Load())

	// The token is for MCP only: not the REST tool route
	// (midsommar-clean-vhgj.185), not the LLM routes.
	status, body = gatewayPost(t, baseURL+"/tools/minted-tool", token, `{"operation_id":"getForecast"}`)
	assert.Equal(t, http.StatusUnauthorized, status, string(body))
	assert.EqualValues(t, 0, toolHits.Load(), "the REST call never reached the tool")
	status, _ = gatewayPost(t, baseURL+"/llm/call/some-llm/v1/chat/completions", token, `{"model":"gpt-4"}`)
	assert.Equal(t, http.StatusUnauthorized, status)

	// An unknown minted token is refused, and the hub's answer kept.
	const unknown = "mcpat_ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	before := hub.calls.Load()
	for i := 0; i < 3; i++ {
		status, _ = mcpInitializePost(t, baseURL+"/tools/minted-tool/mcp", unknown)
		assert.Equal(t, http.StatusUnauthorized, status)
	}
	assert.EqualValues(t, before+1, hub.calls.Load(), "a not-found answer is kept")

	// A bearer credential that is not a minted token never reaches the hub.
	before = hub.calls.Load()
	status, _ = mcpInitializePost(t, baseURL+"/tools/minted-tool/mcp", "some-app-key")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.EqualValues(t, before, hub.calls.Load())
}

// mcpInitializePost sends an MCP initialize over the streamable transport.
func mcpInitializePost(t *testing.T, url, token string) (int, []byte) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"edge-test","version":"1"}}}`
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, respBody
}
