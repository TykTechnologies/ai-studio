package grpc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testEncryptionKey = "12345678901234567890123456789012" // 32 characters
	testAuthToken     = "test-auth-token"
	testNextToken     = "test-next-token"
)

// setupTestDB creates an in-memory database for testing
func setupTestDB(t *testing.T) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)

	// Configure SQLite connection for concurrency
	sqlDB, err := db.DB()
	require.NoError(t, err)

	// Set connection pool parameters for concurrent access
	sqlDB.SetMaxOpenConns(1)    // SQLite works best with a single connection
	sqlDB.SetMaxIdleConns(1)    // Keep the connection alive
	sqlDB.SetConnMaxLifetime(0) // Never close the connection

	// Initialize models
	err = models.InitModels(db)
	require.NoError(t, err)

	return db
}

// setupTestServer creates a control server for testing with proper encryption key setup
func setupTestServer(t *testing.T, config *Config) (*ControlServer, *gorm.DB) {
	// Set required environment variable
	os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
	t.Cleanup(func() {
		os.Unsetenv("MICROGATEWAY_ENCRYPTION_KEY")
	})

	db := setupTestDB(t)

	if config == nil {
		config = &Config{
			GRPCPort:             0, // Use random port
			GRPCHost:             "localhost",
			TLSEnabled:           false,
			AuthToken:            testAuthToken,
			MaxConcurrentStreams: 100,
		}
	}

	server, err := NewControlServer(config, db)
	require.NoError(t, err)
	t.Cleanup(server.Stop) // or its background services go on into the next tests
	return server, db
}

// createTestLLMs creates test LLM data
func createTestLLMs(db *gorm.DB, namespace string) []models.LLM {
	// LLM names are unique by slug across namespaces, so the namespace is
	// part of the name.
	suffix := ""
	if namespace != "" {
		suffix = " " + namespace
	}
	llms := []models.LLM{
		{
			Name:         "Test OpenAI" + suffix,
			Vendor:       models.OPENAI,
			APIKey:       "test-key-1",
			APIEndpoint:  "https://api.openai.com/v1",
			DefaultModel: "gpt-4",
			Active:       true,
			Namespace:    namespace,
		},
		{
			Name:         "Test Anthropic" + suffix,
			Vendor:       models.ANTHROPIC,
			APIKey:       "test-key-2",
			APIEndpoint:  "https://api.anthropic.com/v1",
			DefaultModel: "claude-3-sonnet",
			Active:       true,
			Namespace:    namespace,
		},
	}

	for i := range llms {
		db.Create(&llms[i])
	}

	return llms
}

// createTestApps creates test app data
func createTestApps(db *gorm.DB, namespace string, llms []models.LLM) []models.App {
	apps := []models.App{
		{
			Name:        "Test App 1",
			Description: "Test application 1",
			IsActive:    true,
			Namespace:   namespace,
		},
		{
			Name:        "Test App 2",
			Description: "Test application 2",
			IsActive:    true,
			Namespace:   namespace,
		},
	}

	for i := range apps {
		db.Create(&apps[i])
		// Associate with LLMs
		for _, llm := range llms {
			apps[i].LLMs = append(apps[i].LLMs, llm)
		}
		db.Save(&apps[i])
	}

	return apps
}

// createTestCredentialAndApp creates a test credential with associated app
func createTestCredentialAndApp(db *gorm.DB, token string) (*models.Credential, *models.App) {
	credential := &models.Credential{
		KeyID:  "test-valid-key-id",
		Secret: token,
		Active: true,
	}
	db.Create(credential)

	app := &models.App{
		Name:         "Test Token App",
		Description:  "App for token testing",
		IsActive:     true,
		CredentialID: credential.ID,
		Namespace:    "",
	}
	db.Create(app)

	return credential, app
}

// TestNewControlServer tests the control server creation and configuration validation
func TestNewControlServer(t *testing.T) {
	tests := []struct {
		name      string
		setupEnv  func()
		config    *Config
		expectErr bool
		errMsg    string
	}{
		{
			name: "valid configuration",
			setupEnv: func() {
				os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
			},
			config: &Config{
				GRPCPort:             8080,
				GRPCHost:             "0.0.0.0",
				AuthToken:            testAuthToken,
				MaxConcurrentStreams: 1000,
			},
			expectErr: false,
		},
		{
			name: "missing encryption key",
			setupEnv: func() {
				os.Unsetenv("MICROGATEWAY_ENCRYPTION_KEY")
			},
			config: &Config{
				AuthToken: testAuthToken,
			},
			expectErr: true,
			errMsg:    "MICROGATEWAY_ENCRYPTION_KEY is required",
		},
		{
			name: "invalid encryption key length",
			setupEnv: func() {
				os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", "short-key")
			},
			config: &Config{
				AuthToken: testAuthToken,
			},
			expectErr: true,
			errMsg:    "must be exactly 32 characters long",
		},
		{
			name: "default insecure key",
			setupEnv: func() {
				os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", DEFAULT_ENCRYPTION_KEY)
			},
			config: &Config{
				AuthToken: testAuthToken,
			},
			expectErr: true,
			errMsg:    "cannot use the default insecure key",
		},
		{
			name: "zero max concurrent streams - should use default",
			setupEnv: func() {
				os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
			},
			config: &Config{
				AuthToken:            testAuthToken,
				MaxConcurrentStreams: 0,
			},
			expectErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Setup environment
			tt.setupEnv()
			defer func() {
				os.Unsetenv("MICROGATEWAY_ENCRYPTION_KEY")
			}()

			db := setupTestDB(t)

			server, err := NewControlServer(tt.config, db)
			if tt.expectErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
				assert.Nil(t, server)
			} else {
				require.NoError(t, err)
				assert.NotNil(t, server)
				assert.Equal(t, tt.config, server.config)
				assert.Equal(t, db, server.db)
				assert.NotNil(t, server.edgeConnections)

				// Check default max concurrent streams
				expectedMax := tt.config.MaxConcurrentStreams
				if expectedMax <= 0 {
					expectedMax = 1000
				}
				assert.Equal(t, expectedMax, server.maxConcurrentStreams)

				// Verify cleanup ticker is started
				assert.NotNil(t, server.cleanupTicker)

				// Stop the server's background services
				server.Stop()
			}
		})
	}
}

// TestControlServer_Stop tests graceful server shutdown
func TestControlServer_Stop(t *testing.T) {
	server, _ := setupTestServer(t, nil)

	// Add some mock connections
	server.edgeMutex.Lock()
	server.edgeConnections["edge1"] = &EdgeInstanceConnection{
		EdgeID:    "edge1",
		Namespace: "test",
		Status:    "connected",
		Stream:    nil, // Mock stream would go here
	}
	server.edgeMutex.Unlock()

	// Stop should not panic
	assert.NotPanics(t, func() {
		server.Stop()
	})

	// Note: Cleanup ticker is not easily testable since it's an internal timer
	// The main thing is that Stop() doesn't panic
}

// TestControlServer_authenticate tests the authentication logic
func TestControlServer_authenticate(t *testing.T) {
	tests := []struct {
		name       string
		authToken  string
		nextToken  string
		metadata   map[string]string
		expectErr  bool
		expectCode codes.Code
	}{
		{
			name:      "valid auth token",
			authToken: testAuthToken,
			metadata: map[string]string{
				"authorization": "Bearer " + testAuthToken,
			},
			expectErr: false,
		},
		{
			name:      "valid next token",
			authToken: testAuthToken,
			nextToken: testNextToken,
			metadata: map[string]string{
				"authorization": "Bearer " + testNextToken,
			},
			expectErr: false,
		},
		{
			name:       "missing metadata",
			authToken:  testAuthToken,
			metadata:   nil,
			expectErr:  true,
			expectCode: codes.Unauthenticated,
		},
		{
			name:       "missing authorization header",
			authToken:  testAuthToken,
			metadata:   map[string]string{},
			expectErr:  true,
			expectCode: codes.Unauthenticated,
		},
		{
			name:      "invalid token",
			authToken: testAuthToken,
			metadata: map[string]string{
				"authorization": "Bearer invalid-token",
			},
			expectErr:  true,
			expectCode: codes.Unauthenticated,
		},
		{
			name:      "no auth tokens configured",
			authToken: "",
			nextToken: "",
			metadata: map[string]string{
				"authorization": "Bearer some-token",
			},
			expectErr:  true,
			expectCode: codes.Unauthenticated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &Config{
				AuthToken:     tt.authToken,
				NextAuthToken: tt.nextToken,
			}
			server, _ := setupTestServer(t, config)

			// Create context with metadata
			ctx := context.Background()
			if tt.metadata != nil {
				md := metadata.New(tt.metadata)
				ctx = metadata.NewIncomingContext(ctx, md)
			}

			authCtx, err := server.authenticate(ctx)

			if tt.expectErr {
				assert.Error(t, err)
				if tt.expectCode != codes.OK {
					grpcErr, ok := status.FromError(err)
					assert.True(t, ok)
					assert.Equal(t, tt.expectCode, grpcErr.Code())
				}
			} else {
				assert.NoError(t, err)
				// The shared token authenticates the default namespace.
				assert.Equal(t, "default", edgeNamespace(authCtx))
			}
		})
	}
}

// TestControlServer_encryptForMicrogateway tests the encryption functionality
func TestControlServer_encryptForMicrogateway(t *testing.T) {
	server, _ := setupTestServer(t, nil)

	tests := []struct {
		name      string
		plaintext string
		expectErr bool
	}{
		{
			name:      "encrypt valid string",
			plaintext: "test-api-key-12345",
			expectErr: false,
		},
		{
			name:      "encrypt empty string",
			plaintext: "",
			expectErr: false,
		},
		{
			name:      "encrypt long string",
			plaintext: "very-long-api-key-with-lots-of-characters-that-should-still-work-fine",
			expectErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encrypted, err := server.encryptForMicrogateway(tt.plaintext)

			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				if tt.plaintext == "" {
					assert.Empty(t, encrypted)
				} else {
					assert.NotEmpty(t, encrypted)
					assert.NotEqual(t, tt.plaintext, encrypted)
				}
			}
		})
	}
}

// TestControlServer_encryptForMicrogateway_NoKey tests encryption without environment key
func TestControlServer_encryptForMicrogateway_NoKey(t *testing.T) {
	// Don't use setupTestServer since it requires the encryption key
	// Test the encryptForMicrogateway function directly
	server := &ControlServer{}

	// Temporarily unset the environment variable
	originalKey := os.Getenv("MICROGATEWAY_ENCRYPTION_KEY")
	os.Unsetenv("MICROGATEWAY_ENCRYPTION_KEY")
	defer func() {
		if originalKey != "" {
			os.Setenv("MICROGATEWAY_ENCRYPTION_KEY", originalKey)
		}
	}()

	_, err := server.encryptForMicrogateway("test")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "MICROGATEWAY_ENCRYPTION_KEY environment variable is required")
}

// TestControlServer_RegisterEdge tests edge registration functionality
func TestControlServer_RegisterEdge(t *testing.T) {
	server, db := setupTestServer(t, nil)
	// The namespace a token for "test-namespace" is for: CE forces
	// "default", Enterprise keeps it.
	tokenNS := server.edgeManagementService.GetNamespaceForEdge("test-namespace")

	tests := []struct {
		name       string
		request    *pb.EdgeRegistrationRequest
		expectErr  bool
		expectCode codes.Code
		setupDB    func()
		validateDB func(t *testing.T)
	}{
		{
			name: "new edge registration",
			request: &pb.EdgeRegistrationRequest{
				EdgeId:        "edge-001",
				EdgeNamespace: "test-namespace",
				Version:       "1.0.0",
				BuildHash:     "abc123",
				Metadata: map[string]string{
					"region": "us-west-1",
					"env":    "production",
				},
			},
			expectErr: false,
			validateDB: func(t *testing.T) {
				var edge models.EdgeInstance
				err := db.Where("edge_id = ?", "edge-001").First(&edge).Error
				assert.NoError(t, err)
				assert.Equal(t, "edge-001", edge.EdgeID)
				// Note: In CE, namespace is always "default" (enterprise feature)
				// In ENT, namespace respects the request value
				assert.Contains(t, []string{"default", "test-namespace"}, edge.Namespace,
					"Namespace should be 'default' (CE) or 'test-namespace' (ENT)")
				assert.Equal(t, models.EdgeStatusRegistered, edge.Status)
				assert.NotEmpty(t, edge.SessionID)
			},
		},
		{
			name: "existing edge re-registration",
			request: &pb.EdgeRegistrationRequest{
				EdgeId:        "edge-002",
				EdgeNamespace: "test-namespace",
				Version:       "1.1.0",
				BuildHash:     "def456",
			},
			expectErr: false,
			setupDB: func() {
				// Create existing edge
				edge := models.EdgeInstance{
					EdgeID:    "edge-002",
					Namespace: tokenNS,
					Version:   "1.0.0",
					Status:    models.EdgeStatusDisconnected,
				}
				db.Create(&edge)
			},
			validateDB: func(t *testing.T) {
				var edge models.EdgeInstance
				err := db.Where("edge_id = ?", "edge-002").First(&edge).Error
				assert.NoError(t, err)
				assert.Equal(t, "1.1.0", edge.Version) // Version should be updated
				assert.Equal(t, models.EdgeStatusRegistered, edge.Status)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setupDB != nil {
				tt.setupDB()
			}

			ctx := edgeCtx(tokenNS)
			response, err := server.RegisterEdge(ctx, tt.request)

			if tt.expectErr {
				assert.Error(t, err)
				if tt.expectCode != codes.OK {
					grpcErr, ok := status.FromError(err)
					assert.True(t, ok)
					assert.Equal(t, tt.expectCode, grpcErr.Code())
				}
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, response)
				assert.True(t, response.Success)
				assert.NotEmpty(t, response.SessionId)
				assert.NotNil(t, response.InitialConfig)

				if tt.validateDB != nil {
					tt.validateDB(t)
				}
			}
		})
	}
}

// TestControlServer_UnregisterEdge tests edge unregistration
func TestControlServer_UnregisterEdge(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Setup an edge connection
	server.edgeMutex.Lock()
	server.edgeConnections["edge-test"] = &EdgeInstanceConnection{
		EdgeID:    "edge-test",
		Namespace: "test",
		Status:    "connected",
	}
	server.edgeMutex.Unlock()

	// Create edge in database
	edge := models.EdgeInstance{
		EdgeID:    "edge-test",
		Namespace: "test",
		Status:    models.EdgeStatusConnected,
	}
	db.Create(&edge)

	ctx := edgeCtx("test")
	req := &pb.EdgeUnregistrationRequest{
		EdgeId: "edge-test",
		Reason: "shutdown",
	}

	_, err := server.UnregisterEdge(ctx, req)
	assert.NoError(t, err)

	// Verify connection is removed
	server.edgeMutex.RLock()
	_, exists := server.edgeConnections["edge-test"]
	server.edgeMutex.RUnlock()
	assert.False(t, exists)

	// Verify database status
	var dbEdge models.EdgeInstance
	db.Where("edge_id = ?", "edge-test").First(&dbEdge)
	assert.Equal(t, "unregistered", dbEdge.Status)
}

// TestControlServer_SendHeartbeat tests heartbeat handling
func TestControlServer_SendHeartbeat(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Setup an edge connection
	edge := &EdgeInstanceConnection{
		EdgeID:    "edge-heartbeat",
		Namespace: "test",
		Status:    "connected",
	}
	server.edgeMutex.Lock()
	server.edgeConnections["edge-heartbeat"] = edge
	server.edgeMutex.Unlock()

	// Create edge in database
	dbEdge := models.EdgeInstance{
		EdgeID:    "edge-heartbeat",
		Namespace: "test",
		Status:    models.EdgeStatusConnected,
	}
	db.Create(&dbEdge)

	tests := []struct {
		name       string
		request    *pb.HeartbeatRequest
		expectErr  bool
		expectCode codes.Code
	}{
		{
			name: "valid heartbeat",
			request: &pb.HeartbeatRequest{
				EdgeId:    "edge-heartbeat",
				SessionId: "test-session",
			},
			expectErr: false,
		},
		{
			name: "edge not found",
			request: &pb.HeartbeatRequest{
				EdgeId:    "nonexistent-edge",
				SessionId: "test-session",
			},
			expectErr:  true,
			expectCode: codes.NotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := edgeCtx("test")
			response, err := server.SendHeartbeat(ctx, tt.request)

			if tt.expectErr {
				assert.Error(t, err)
				if tt.expectCode != codes.OK {
					grpcErr, ok := status.FromError(err)
					assert.True(t, ok)
					assert.Equal(t, tt.expectCode, grpcErr.Code())
				}
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, response)
				assert.True(t, response.Acknowledged)
				assert.NotEmpty(t, response.Message)
			}
		})
	}
}

// TestControlServer_ValidateToken tests token validation functionality
func TestControlServer_ValidateToken(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Create test credential and app
	testToken := "test-valid-token-123"
	credential, app := createTestCredentialAndApp(db, testToken)

	tests := []struct {
		name       string
		request    *pb.TokenValidationRequest
		expectErr  bool
		expectCode codes.Code
		setupDB    func()
		validate   func(t *testing.T, response *pb.TokenValidationResponse)
	}{
		{
			name: "valid token",
			request: &pb.TokenValidationRequest{
				Token:         testToken,
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.True(t, response.Valid)
				assert.Equal(t, uint32(app.ID), response.AppId)
				assert.Equal(t, app.Name, response.AppName)
				assert.Empty(t, response.Scopes)  // AI Studio doesn't use scopes
				assert.Nil(t, response.ExpiresAt) // AI Studio credentials don't expire
			},
		},
		{
			name: "invalid token",
			request: &pb.TokenValidationRequest{
				Token:         "invalid-token",
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.False(t, response.Valid)
				assert.Equal(t, "Invalid token", response.ErrorMessage)
			},
		},
		{
			name: "inactive credential",
			request: &pb.TokenValidationRequest{
				Token:         "inactive-token",
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			setupDB: func() {
				// Create inactive credential
				inactiveCredential := &models.Credential{
					KeyID:  "inactive-key-id",
					Secret: "inactive-token",
					Active: false,
				}
				db.Create(inactiveCredential)
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.False(t, response.Valid)
				assert.Equal(t, "Invalid token", response.ErrorMessage)
			},
		},
		{
			name: "inactive app",
			request: &pb.TokenValidationRequest{
				Token:         "inactive-app-token",
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			setupDB: func() {
				// Create credential with inactive app
				inactiveAppCredential := &models.Credential{
					KeyID:  "inactive-app-key-id",
					Secret: "inactive-app-token",
					Active: true,
				}
				db.Create(inactiveAppCredential)

				inactiveApp := &models.App{
					Name:         "Inactive App",
					IsActive:     false, // Inactive app
					CredentialID: inactiveAppCredential.ID,
				}
				result := db.Create(inactiveApp)
				if result.Error != nil {
					t.Fatalf("Failed to create inactive app: %v", result.Error)
				}

				// Force update IsActive to false (due to GORM default behavior)
				db.Model(inactiveApp).Update("is_active", false)
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.False(t, response.Valid)
				// Named as such, so the edge can answer 403 "app is inactive" like
				// the embedded gateway instead of a 401 for a bad key.
				assert.Equal(t, services.AppInactiveMessage, response.ErrorMessage)
			},
		},
		{
			// A personal key has no App: edges resolve it only from the
			// credential sync, and an on-demand edge is told so, to refuse
			// it with 403 personal_keys_unavailable (midsommar-clean-uise.143).
			name: "personal key",
			request: &pb.TokenValidationRequest{
				Token:         "personal-token",
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			setupDB: func() {
				uid := uint(42)
				db.Create(&models.Credential{KeyID: "personal-key-id", Secret: "personal-token", Active: true,
					Kind: models.CredentialKindPersonal, UserID: &uid})
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.False(t, response.Valid)
				assert.Equal(t, projects.PersonalKeyOnDemandMessage, response.ErrorMessage)
				assert.Zero(t, response.AppId)
				assert.Nil(t, response.App)
			},
		},
		{
			name: "credential without an app",
			request: &pb.TokenValidationRequest{
				Token:         "orphan-token",
				EdgeId:        "edge-001",
				EdgeNamespace: "test",
			},
			setupDB: func() {
				db.Create(&models.Credential{KeyID: "orphan-key-id", Secret: "orphan-token", Active: true})
			},
			expectErr: false,
			validate: func(t *testing.T, response *pb.TokenValidationResponse) {
				assert.False(t, response.Valid)
				assert.Equal(t, "Associated app not found or inactive", response.ErrorMessage)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setupDB != nil {
				tt.setupDB()
			}

			ctx := requestCtx("test")
			response, err := server.ValidateToken(ctx, tt.request)

			if tt.expectErr {
				assert.Error(t, err)
				if tt.expectCode != codes.OK {
					grpcErr, ok := status.FromError(err)
					assert.True(t, ok)
					assert.Equal(t, tt.expectCode, grpcErr.Code())
				}
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, response)
				if tt.validate != nil {
					tt.validate(t, response)
				}
			}

			// Cleanup for independent tests
			_ = credential
		})
	}
}

// TestControlServer_ValidateToken_PullOnMissAppSync tests that ValidateToken includes
// the App in the response for pull-on-miss sync when namespace matches
func TestControlServer_ValidateToken_PullOnMissAppSync(t *testing.T) {
	t.Run("includes app for global namespace app", func(t *testing.T) {
		server, db := setupTestServer(t, nil)
		server.edgeManagementService = passthroughNamespaces{} // Enterprise: namespaces kept

		// Create app with global namespace (empty string)
		credential := &models.Credential{
			KeyID:  "global-app-key-id",
			Secret: "global-app-token",
			Active: true,
		}
		db.Create(credential)

		// Create LLMs for the app
		llm1 := &models.LLM{Name: "Test LLM 1", Vendor: models.OPENAI, Active: true, Namespace: ""}
		llm2 := &models.LLM{Name: "Test LLM 2", Vendor: models.ANTHROPIC, Active: true, Namespace: ""}
		db.Create(llm1)
		db.Create(llm2)

		app := &models.App{
			Name:         "Global App",
			Description:  "App with global namespace",
			IsActive:     true,
			CredentialID: credential.ID,
			Namespace:    "", // Global namespace
			LLMs:         []models.LLM{*llm1, *llm2},
		}
		db.Create(app)
		db.Save(app) // Save to persist LLM associations

		ctx := edgeCtx("any-namespace")
		response, err := server.ValidateToken(ctx, &pb.TokenValidationRequest{
			Token:         "global-app-token",
			EdgeId:        "edge-001",
			EdgeNamespace: "any-namespace", // Any namespace should get global app
		})

		require.NoError(t, err)
		assert.True(t, response.Valid)
		assert.NotNil(t, response.App, "Global namespace app should be included in response")
		assert.Equal(t, app.Name, response.App.Name)
		assert.Len(t, response.App.LlmIds, 2, "App should include LLM IDs")
	})

	t.Run("includes app when namespace matches exactly", func(t *testing.T) {
		server, db := setupTestServer(t, nil)
		server.edgeManagementService = passthroughNamespaces{} // Enterprise: namespaces kept

		// Create app with specific namespace
		credential := &models.Credential{
			KeyID:  "namespaced-app-key-id",
			Secret: "namespaced-app-token",
			Active: true,
		}
		db.Create(credential)

		llm := &models.LLM{Name: "Regional LLM", Vendor: models.OPENAI, Active: true, Namespace: "region-eu"}
		db.Create(llm)

		app := &models.App{
			Name:         "Regional App",
			Description:  "App with region-eu namespace",
			IsActive:     true,
			CredentialID: credential.ID,
			Namespace:    "region-eu",
			LLMs:         []models.LLM{*llm},
		}
		db.Create(app)
		db.Save(app)

		ctx := edgeCtx("region-eu")
		response, err := server.ValidateToken(ctx, &pb.TokenValidationRequest{
			Token:         "namespaced-app-token",
			EdgeId:        "edge-001",
			EdgeNamespace: "region-eu", // Matching namespace
		})

		require.NoError(t, err)
		assert.True(t, response.Valid)
		assert.NotNil(t, response.App, "Matching namespace app should be included in response")
		assert.Equal(t, "region-eu", response.App.Namespace)
	})

	t.Run("excludes app when namespace does not match", func(t *testing.T) {
		server, db := setupTestServer(t, nil)
		server.edgeManagementService = passthroughNamespaces{} // Enterprise: namespaces kept

		// Create app with specific namespace
		credential := &models.Credential{
			KeyID:  "mismatched-app-key-id",
			Secret: "mismatched-app-token",
			Active: true,
		}
		db.Create(credential)

		app := &models.App{
			Name:         "US Regional App",
			Description:  "App with region-us namespace",
			IsActive:     true,
			CredentialID: credential.ID,
			Namespace:    "region-us",
		}
		db.Create(app)

		ctx := edgeCtx("region-eu")
		response, err := server.ValidateToken(ctx, &pb.TokenValidationRequest{
			Token:         "mismatched-app-token",
			EdgeId:        "edge-001",
			EdgeNamespace: "region-eu", // Different namespace
		})

		// Another namespace's key is answered as an unknown one: nothing
		// about its App (E-H4, hna2).
		require.NoError(t, err)
		assert.False(t, response.Valid)
		assert.Equal(t, "Invalid token", response.ErrorMessage)
		assert.Nil(t, response.App)
		assert.Zero(t, response.AppId)
		assert.Empty(t, response.AppName)
	})

	t.Run("app includes llm ids", func(t *testing.T) {
		server, db := setupTestServer(t, nil)
		server.edgeManagementService = passthroughNamespaces{} // Enterprise: namespaces kept

		credential := &models.Credential{
			KeyID:  "llm-test-key-id",
			Secret: "llm-test-token",
			Active: true,
		}
		db.Create(credential)

		// Create multiple LLMs
		llms := []models.LLM{
			{Name: "LLM 1", Vendor: models.OPENAI, Active: true, Namespace: ""},
			{Name: "LLM 2", Vendor: models.ANTHROPIC, Active: true, Namespace: ""},
			{Name: "LLM 3", Vendor: models.GOOGLEAI, Active: true, Namespace: ""},
		}
		for i := range llms {
			db.Create(&llms[i])
		}

		app := &models.App{
			Name:         "Multi-LLM App",
			IsActive:     true,
			CredentialID: credential.ID,
			Namespace:    "",
			LLMs:         llms,
		}
		db.Create(app)
		db.Save(app)

		ctx := edgeCtx("test")
		response, err := server.ValidateToken(ctx, &pb.TokenValidationRequest{
			Token:         "llm-test-token",
			EdgeId:        "edge-001",
			EdgeNamespace: "test",
		})

		require.NoError(t, err)
		assert.True(t, response.Valid)
		require.NotNil(t, response.App)
		assert.Len(t, response.App.LlmIds, 3, "App should include all LLM IDs")

		// Verify all LLM IDs are present
		llmIDMap := make(map[uint32]bool)
		for _, id := range response.App.LlmIds {
			llmIDMap[id] = true
		}
		for _, llm := range llms {
			assert.True(t, llmIDMap[uint32(llm.ID)], "LLM %d should be in response", llm.ID)
		}
	})
}

// TestControlServer_shouldIncludeAppInResponse tests the namespace matching helper
func TestControlServer_shouldIncludeAppInResponse(t *testing.T) {
	server, _ := setupTestServer(t, nil)

	tests := []struct {
		name          string
		appNamespace  string
		edgeNamespace string
		expected      bool
	}{
		{
			name:          "global app syncs to any edge",
			appNamespace:  "",
			edgeNamespace: "any-namespace",
			expected:      true,
		},
		{
			name:          "global app syncs to global edge",
			appNamespace:  "",
			edgeNamespace: "",
			expected:      true,
		},
		{
			name:          "namespaced app syncs to matching edge",
			appNamespace:  "region-eu",
			edgeNamespace: "region-eu",
			expected:      true,
		},
		{
			name:          "namespaced app does not sync to different edge",
			appNamespace:  "region-us",
			edgeNamespace: "region-eu",
			expected:      false,
		},
		{
			name:          "namespaced app does not sync to global edge",
			appNamespace:  "region-us",
			edgeNamespace: "",
			expected:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := server.shouldIncludeAppInResponse(tt.appNamespace, tt.edgeNamespace)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestControlServer_getConfigurationSnapshot tests configuration snapshot generation
func TestControlServer_getConfigurationSnapshot(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Create test data
	namespace := "test-namespace"
	llms := createTestLLMs(db, namespace)
	apps := createTestApps(db, namespace, llms)

	// Create test filters
	filter := models.Filter{
		Name:        "Test Filter",
		Description: "Test filter description",
		Script:      []byte("console.log('test filter');"),
		Namespace:   namespace,
	}
	db.Create(&filter)

	// Associate filter with first LLM via llm_filters join table
	err := db.Table("llm_filters").Create(map[string]interface{}{
		"llm_id":    llms[0].ID,
		"filter_id": filter.ID,
	}).Error
	require.NoError(t, err)

	// Create test model price
	modelPrice := models.ModelPrice{
		Vendor:    "openai",
		ModelName: "gpt-4",
		CPT:       0.03,
		CPIT:      0.06,
		Currency:  "USD",
	}
	db.Create(&modelPrice)

	tests := []struct {
		name      string
		namespace string
		validate  func(t *testing.T, snapshot *pb.ConfigurationSnapshot)
		expectErr bool
	}{
		{
			name:      "valid namespace snapshot",
			namespace: namespace,
			validate: func(t *testing.T, snapshot *pb.ConfigurationSnapshot) {
				assert.NotEmpty(t, snapshot.Version)
				assert.Len(t, snapshot.Llms, len(llms))
				assert.Len(t, snapshot.Apps, len(apps))
				assert.Len(t, snapshot.Filters, 1)
				assert.Len(t, snapshot.ModelPrices, 1)

				// Verify LLM data
				for i, llmConfig := range snapshot.Llms {
					assert.NotEmpty(t, llmConfig.Name)
					assert.NotEmpty(t, llmConfig.Vendor)
					assert.NotEmpty(t, llmConfig.Endpoint)
					assert.True(t, llmConfig.IsActive)
					assert.Equal(t, namespace, llmConfig.Namespace)

					// First LLM should have filter association
					if i == 0 {
						assert.NotEmpty(t, llmConfig.FilterIds, "First LLM should have filter associations")
						assert.Contains(t, llmConfig.FilterIds, uint32(filter.ID), "First LLM should be associated with the test filter")
					}
				}

				// Verify App data
				for _, appConfig := range snapshot.Apps {
					assert.NotEmpty(t, appConfig.Name)
					assert.True(t, appConfig.IsActive)
					assert.Equal(t, namespace, appConfig.Namespace)
					assert.NotEmpty(t, appConfig.LlmIds)
				}

				// Verify Filter data includes LLM associations
				for _, filterConfig := range snapshot.Filters {
					assert.NotEmpty(t, filterConfig.Name)
					assert.Equal(t, namespace, filterConfig.Namespace)
					// Filter should have LlmIds populated (from llm_filters join table)
					assert.NotEmpty(t, filterConfig.LlmIds, "Filter should have LLM associations from llm_filters join table")
					assert.Contains(t, filterConfig.LlmIds, uint32(llms[0].ID), "Filter should be associated with first LLM")
				}
			},
			expectErr: false,
		},
		{
			name:      "empty namespace (global)",
			namespace: "",
			validate: func(t *testing.T, snapshot *pb.ConfigurationSnapshot) {
				// Should only include global items
				assert.NotEmpty(t, snapshot.Version)
				assert.NotNil(t, snapshot.Llms)
				assert.NotNil(t, snapshot.Apps)
				assert.NotNil(t, snapshot.Filters)
				assert.NotNil(t, snapshot.ModelPrices)
			},
			expectErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot, err := server.getConfigurationSnapshot(tt.namespace)

			if tt.expectErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, snapshot)
				if tt.validate != nil {
					tt.validate(t, snapshot)
				}
			}
		})
	}
}

// TestControlServer_getConfigurationSnapshot_BudgetUsage tests that current period usage is included in snapshot
func TestControlServer_getConfigurationSnapshot_BudgetUsage(t *testing.T) {
	server, db := setupTestServer(t, nil)

	namespace := "test-budget"

	// Create an app with a budget
	budget := 100.0
	app := models.App{
		Name:          "Budget Test App",
		Description:   "App with budget for testing",
		IsActive:      true,
		Namespace:     namespace,
		MonthlyBudget: &budget,
	}
	db.Create(&app)

	// Create LLM chat records to simulate usage
	// Cost is stored as dollars * 10000 (cents with 4 decimal places)
	now := time.Now()
	periodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())

	// Create usage records within the current period
	chatRecords := []models.LLMChatRecord{
		{
			AppID:     app.ID,
			Cost:      250000, // $25.00 (25 * 10000)
			TimeStamp: periodStart.Add(time.Hour),
		},
		{
			AppID:     app.ID,
			Cost:      150000, // $15.00 (15 * 10000)
			TimeStamp: periodStart.Add(2 * time.Hour),
		},
		{
			AppID:     app.ID,
			Cost:      100000, // $10.00 (10 * 10000)
			TimeStamp: periodStart.Add(3 * time.Hour),
		},
	}
	for _, record := range chatRecords {
		db.Create(&record)
	}

	// Create a record from last month (should NOT be included)
	lastMonth := periodStart.AddDate(0, -1, 0)
	oldRecord := models.LLMChatRecord{
		AppID:     app.ID,
		Cost:      500000, // $50.00 - should not be counted
		TimeStamp: lastMonth,
	}
	db.Create(&oldRecord)

	// The snapshot prefers the budget sync's latest figure, and the sync
	// setupTestServer started runs its first cycle in the background: if that
	// cycle landed between the inserts above, it holds a partial sum. Stop the
	// background task (Stop waits for a cycle in progress; cycles must not run
	// concurrently), then run one cycle so the figure covers every record
	// whichever path is taken.
	server.budgetSyncService.Stop()
	server.budgetSyncService.aggregateAndPublish()

	// Get configuration snapshot
	snapshot, err := server.getConfigurationSnapshot(namespace)
	require.NoError(t, err)
	require.NotNil(t, snapshot)

	// Find our test app in the snapshot
	var foundApp *pb.AppConfig
	for _, appConfig := range snapshot.Apps {
		if appConfig.Name == "Budget Test App" {
			foundApp = appConfig
			break
		}
	}

	require.NotNil(t, foundApp, "Budget Test App should be in snapshot")
	assert.Equal(t, budget, foundApp.MonthlyBudget)

	// Expected usage: $25 + $15 + $10 = $50.00
	expectedUsage := 50.0
	assert.InDelta(t, expectedUsage, foundApp.CurrentPeriodUsage, 0.01,
		"CurrentPeriodUsage should be sum of current period costs (expected $50.00)")
}

// TestControlServer_getConfigurationSnapshot_NoBudget tests apps without budget don't have usage calculated
func TestControlServer_getConfigurationSnapshot_NoBudget(t *testing.T) {
	server, db := setupTestServer(t, nil)

	namespace := "test-no-budget"

	// Create an app WITHOUT a budget
	app := models.App{
		Name:        "No Budget App",
		Description: "App without budget",
		IsActive:    true,
		Namespace:   namespace,
		// MonthlyBudget is nil
	}
	db.Create(&app)

	// Create some usage records
	now := time.Now()
	periodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())

	chatRecord := models.LLMChatRecord{
		AppID:     app.ID,
		Cost:      100000, // $10.00
		TimeStamp: periodStart.Add(time.Hour),
	}
	db.Create(&chatRecord)

	// Get configuration snapshot
	snapshot, err := server.getConfigurationSnapshot(namespace)
	require.NoError(t, err)

	// Find our test app
	var foundApp *pb.AppConfig
	for _, appConfig := range snapshot.Apps {
		if appConfig.Name == "No Budget App" {
			foundApp = appConfig
			break
		}
	}

	require.NotNil(t, foundApp, "No Budget App should be in snapshot")
	assert.Equal(t, float64(0), foundApp.MonthlyBudget, "MonthlyBudget should be 0")
	assert.Equal(t, float64(0), foundApp.CurrentPeriodUsage,
		"CurrentPeriodUsage should be 0 for apps without budget")
}

// TestControlServer_GetFullConfiguration tests the gRPC configuration endpoint
func TestControlServer_GetFullConfiguration(t *testing.T) {
	server, db := setupTestServer(t, nil)

	namespace := "test"
	createTestLLMs(db, namespace)

	ctx := requestCtx(namespace)
	req := &pb.ConfigurationRequest{
		EdgeNamespace: namespace,
	}

	response, err := server.GetFullConfiguration(ctx, req)
	assert.NoError(t, err)
	assert.NotNil(t, response)
	assert.NotEmpty(t, response.Version)
	assert.NotNil(t, response.Llms)
	assert.NotNil(t, response.Apps)
}

// TestControlServer_extractVendorFromEvent tests vendor extraction from analytics events
func TestControlServer_extractVendorFromEvent(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Create test LLM
	llm := models.LLM{
		Name:   "Test LLM",
		Vendor: models.ANTHROPIC,
	}
	db.Create(&llm)

	tests := []struct {
		name     string
		event    *pb.AnalyticsEvent
		expected string
	}{
		{
			name: "extract from database by LLM ID",
			event: &pb.AnalyticsEvent{
				LlmId: uint32(llm.ID),
			},
			expected: "anthropic",
		},
		{
			name: "extract from OpenAI endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://api.openai.com/v1/chat/completions",
			},
			expected: "openai",
		},
		{
			name: "extract from Anthropic endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://api.anthropic.com/v1/messages",
			},
			expected: "anthropic",
		},
		{
			name: "extract from vertex endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://vertex-ai.googleapis.com/v1/projects",
			},
			expected: "vertex",
		},
		{
			name: "extract from vertex regional service endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://us-central1-aiplatform.googleapis.com/v1/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent",
			},
			expected: "vertex",
		},
		{
			name: "extract from vertex multi-regional service endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://aiplatform.eu.rep.googleapis.com/v1/projects/p/locations/eu/publishers/google/models/gemini-2.5-flash:generateContent",
			},
			expected: "vertex",
		},
		{
			name: "unknown endpoint",
			event: &pb.AnalyticsEvent{
				Endpoint: "https://unknown-provider.com/api",
			},
			expected: "unknown",
		},
		{
			name:     "no information available",
			event:    &pb.AnalyticsEvent{},
			expected: "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := server.extractVendorFromEvent(tt.event)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestControlServer_isEdgeStreamActive tests edge stream activity checking
func TestControlServer_isEdgeStreamActive(t *testing.T) {
	server, _ := setupTestServer(t, nil)

	tests := []struct {
		name     string
		edge     *EdgeInstanceConnection
		expected bool
	}{
		{
			name:     "nil edge",
			edge:     nil,
			expected: false,
		},
		{
			name: "edge without stream",
			edge: &EdgeInstanceConnection{
				EdgeID: "test-edge",
				Stream: nil,
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := server.isEdgeStreamActive(tt.edge)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestControlServer_cleanupStaleConnections tests the cleanup routine
func TestControlServer_cleanupStaleConnections(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Create edge in database, owned by this server's stream session (as a
	// stream registration records it; see models.ClaimEdgeStream). The sweep
	// only marks an edge disconnected when the stale stream is still its
	// current one.
	edge := models.EdgeInstance{
		EdgeID:          "stale-edge",
		Namespace:       "test",
		Status:          models.EdgeStatusConnected,
		OwnerNodeID:     "control",
		StreamSessionID: "session-1",
	}
	db.Create(&edge)

	// Add stale connection
	server.edgeMutex.Lock()
	server.edgeConnections["stale-edge"] = &EdgeInstanceConnection{
		EdgeID:    "stale-edge",
		Namespace: "test",
		Status:    "connected",
		SessionID: "session-1",
		Stream:    nil, // No active stream
	}
	server.edgeMutex.Unlock()

	// Run cleanup
	server.cleanupStaleConnections()

	// Verify connection is removed
	server.edgeMutex.RLock()
	_, exists := server.edgeConnections["stale-edge"]
	server.edgeMutex.RUnlock()
	assert.False(t, exists, "Stale connection should be removed")

	// Verify database status is updated
	var dbEdge models.EdgeInstance
	db.Where("edge_id = ?", "stale-edge").First(&dbEdge)
	assert.Equal(t, models.EdgeStatusDisconnected, dbEdge.Status)
}

// TestControlServer_SendAnalyticsPulse tests analytics pulse processing
func TestControlServer_SendAnalyticsPulse(t *testing.T) {
	server, db := setupTestServer(t, nil)

	// Create test LLM for vendor extraction
	llm := models.LLM{
		Name:   "Test LLM",
		Vendor: models.OPENAI,
	}
	db.Create(&llm)

	// The App the analytics events are for (the hub keeps records only for
	// the edge's namespace's Apps and global ones).
	app := models.App{Name: "Pulse App"}
	require.NoError(t, db.Create(&app).Error)

	tests := []struct {
		name     string
		request  *pb.AnalyticsPulse
		validate func(t *testing.T, response *pb.AnalyticsPulseResponse)
	}{
		{
			name: "valid analytics pulse",
			request: &pb.AnalyticsPulse{
				EdgeId:         "edge-001",
				EdgeNamespace:  "test",
				SequenceNumber: 1,
				TotalRecords:   2,
				AnalyticsEvents: []*pb.AnalyticsEvent{
					{
						RequestId:      "req-001",
						AppId:          uint32(app.ID),
						LlmId:          uint32(llm.ID),
						ModelName:      "gpt-4",
						Vendor:         "openai",
						Endpoint:       "https://api.openai.com/v1/chat/completions",
						StatusCode:     200,
						TotalTokens:    100,
						RequestTokens:  80,
						ResponseTokens: 20,
						Cost:           0.002,
						Timestamp:      timestamppb.Now(),
						RequestBody:    "test request",
						ResponseBody:   "test response",
					},
				},
				BudgetEvents: []*pb.BudgetUsageEvent{
					{
						AppId:      1,
						LlmId:      uint32(llm.ID),
						TokensUsed: 100,
						Cost:       0.002,
						Timestamp:  timestamppb.Now(),
					},
				},
				ProxySummaries: []*pb.ProxyLogSummary{
					{
						AppId:        1,
						Vendor:       "openai",
						RequestCount: 1,
						TotalCost:    0.002,
					},
				},
			},
			validate: func(t *testing.T, response *pb.AnalyticsPulseResponse) {
				assert.True(t, response.Success)
				assert.Equal(t, "Analytics pulse processed successfully", response.Message)
				assert.Equal(t, uint64(3), response.ProcessedRecords) // 1 analytics + 1 budget + 1 summary
				assert.Equal(t, uint64(1), response.SequenceNumber)
				assert.NotNil(t, response.ProcessedAt)
			},
		},
		{
			name: "empty analytics pulse",
			request: &pb.AnalyticsPulse{
				EdgeId:         "edge-002",
				EdgeNamespace:  "test",
				SequenceNumber: 2,
				TotalRecords:   0,
			},
			validate: func(t *testing.T, response *pb.AnalyticsPulseResponse) {
				assert.True(t, response.Success)
				assert.Equal(t, uint64(0), response.ProcessedRecords)
				assert.Equal(t, uint64(2), response.SequenceNumber)
			},
		},
		{
			name: "analytics with vendor extraction",
			request: &pb.AnalyticsPulse{
				EdgeId:         "edge-003",
				EdgeNamespace:  "test",
				SequenceNumber: 3,
				TotalRecords:   1,
				AnalyticsEvents: []*pb.AnalyticsEvent{
					{
						RequestId:      "req-002",
						AppId:          uint32(app.ID),
						// No LLM: the vendor comes from the endpoint. (An unknown LLM ID
						// is not in the edge's namespace, so its record is dropped.)
						Endpoint:       "https://api.anthropic.com/v1/messages",
						StatusCode:     200,
						TotalTokens:    50,
						RequestTokens:  40,
						ResponseTokens: 10,
						Cost:           0.001,
						Timestamp:      timestamppb.Now(),
					},
				},
			},
			validate: func(t *testing.T, response *pb.AnalyticsPulseResponse) {
				assert.True(t, response.Success)
				assert.Equal(t, uint64(1), response.ProcessedRecords)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := requestCtx("test")
			response, err := server.SendAnalyticsPulse(ctx, tt.request)

			assert.NoError(t, err)
			assert.NotNil(t, response)
			if tt.validate != nil {
				tt.validate(t, response)
			}
		})
	}
}

// TestControlServer_ConcurrentConnections tests concurrent connection handling
func TestControlServer_ConcurrentConnections(t *testing.T) {
	config := &Config{
		GRPCPort:             0,
		GRPCHost:             "localhost",
		TLSEnabled:           false,
		AuthToken:            testAuthToken,
		MaxConcurrentStreams: 5, // Low limit for testing
	}
	server, _ := setupTestServer(t, config)

	// Test concurrent edge registrations
	numConcurrent := 10
	var wg sync.WaitGroup
	results := make([]error, numConcurrent)

	for i := 0; i < numConcurrent; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()

			ctx := requestCtx("test")
			req := &pb.EdgeRegistrationRequest{
				EdgeId:        "edge-" + string(rune(index+'A')),
				EdgeNamespace: "test",
				Version:       "1.0.0",
			}

			_, err := server.RegisterEdge(ctx, req)
			results[index] = err
		}(i)
	}

	wg.Wait()

	// All registrations should succeed (registration doesn't count against stream limit)
	for i, err := range results {
		assert.NoError(t, err, "Registration %d should succeed", i)
	}

	// Verify all edges were registered
	server.edgeMutex.RLock()
	// Note: EdgeInstanceConnection objects aren't created during RegisterEdge,
	// only during streaming connections
	server.edgeMutex.RUnlock()
}

// TestControlServer_ThreadSafety tests thread safety of edge connection management
func TestControlServer_ThreadSafety(t *testing.T) {
	server, _ := setupTestServer(t, nil)

	numGoroutines := 50
	numOperations := 10

	var wg sync.WaitGroup

	// Concurrent edge connection operations
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			edgeID := fmt.Sprintf("edge-%d", id)

			for j := 0; j < numOperations; j++ {
				// Add connection
				server.edgeMutex.Lock()
				server.edgeConnections[edgeID] = &EdgeInstanceConnection{
					EdgeID:        edgeID,
					Namespace:     "test",
					Status:        "connected",
					LastHeartbeat: time.Now(),
				}
				server.edgeMutex.Unlock()

				// Read connections
				server.edgeMutex.RLock()
				_, exists := server.edgeConnections[edgeID]
				server.edgeMutex.RUnlock()
				assert.True(t, exists)

				// Remove connection
				server.edgeMutex.Lock()
				delete(server.edgeConnections, edgeID)
				server.edgeMutex.Unlock()
			}
		}(i)
	}

	wg.Wait()

	// Verify no connections remain
	server.edgeMutex.RLock()
	assert.Empty(t, server.edgeConnections)
	server.edgeMutex.RUnlock()
}

// TestControlServer_SnapshotCarriesAccessTokenAppBinding covers the hub end of the
// OAuth tool ACL. The edge runs the same credential validator as the hub and
// authorises a token against the app it was bound to at consent, so if app_id
// does not travel in the snapshot the edge has to refuse every OAuth token.
func TestControlServer_SnapshotCarriesAccessTokenAppBinding(t *testing.T) {
	server, db := setupTestServer(t, nil)

	app := &models.App{Name: "Bound App", IsActive: true}
	require.NoError(t, db.Create(app).Error)
	boundAppID := app.ID
	tokens := []models.AccessToken{
		{
			Token:     models.HashOAuthSecret("bound-access-token"),
			ClientID:  "mcp-client",
			UserID:    7,
			Scope:     "mcp",
			ExpiresAt: time.Now().Add(time.Hour),
			AppID:     &boundAppID,
			Grant:     models.AccessTokenGrantIDJAG,
			Identity:  `{"subject":{"id":"alice-sub"}}`,
		},
		{
			Token:     models.HashOAuthSecret("unbound-access-token"),
			ClientID:  "mcp-client",
			UserID:    7,
			Scope:     "mcp",
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	for i := range tokens {
		require.NoError(t, db.Create(&tokens[i]).Error)
	}

	snapshot, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)

	// A token with no binding grants nothing (the validators refuse it on
	// the hub and on edges), so it is not sent at all (E-H4).
	require.Len(t, snapshot.AccessTokens, 1)
	bound := snapshot.AccessTokens[0]
	assert.Equal(t, uint32(boundAppID), bound.AppId)
	assert.Equal(t, models.AccessTokenGrantIDJAG, bound.Grant, "the edge applies the grant's App check (znqr.39)")
	assert.Equal(t, `{"subject":{"id":"alice-sub"}}`, bound.Identity)

	// The snapshot carries the hex SHA-256 the edge looks tokens up by, and
	// never the token: the hub no longer has it.
	sum := sha256.Sum256([]byte("bound-access-token"))
	assert.Equal(t, hex.EncodeToString(sum[:]), bound.TokenHash)
	assert.Empty(t, bound.TokenEncrypted, "no token value in the snapshot")
}

// A row still holding a raw token (written before hashing, not yet
// migrated) is left out of the snapshot rather than sent.
func TestControlServer_SnapshotSkipsUnhashedAccessToken(t *testing.T) {
	server, db := setupTestServer(t, nil)
	app := &models.App{Name: "App", IsActive: true}
	require.NoError(t, db.Create(app).Error)
	require.NoError(t, db.Create(&models.AccessToken{
		Token: "raw-legacy-token", ClientID: "c1", UserID: 1, AppID: &app.ID, ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	snapshot, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Empty(t, snapshot.AccessTokens)
}

// E-H4: an edge's snapshot carries only the OAuth access tokens of Apps it
// carries: global ones and its own namespace's, never another namespace's,
// nor those of an inactive App.
func TestControlServer_SnapshotAccessTokensStayInTheirNamespace(t *testing.T) {
	server, db := setupTestServer(t, nil)

	token := func(app *models.App, name string) {
		require.NoError(t, db.Create(&models.AccessToken{
			Token: models.HashOAuthSecret(name), ClientID: "mcp-client", UserID: 7, Scope: "mcp",
			ExpiresAt: time.Now().Add(time.Hour), AppID: &app.ID,
		}).Error)
	}
	apps := map[string]*models.App{}
	for _, a := range []struct{ name, ns string }{{"global", ""}, {"team-a", "team-a"}, {"team-b", "team-b"}, {"inactive-a", "team-a"}} {
		app := &models.App{Name: a.name, Namespace: a.ns, IsActive: true}
		require.NoError(t, db.Create(app).Error)
		apps[a.name] = app
		token(app, "token-of-"+a.name)
	}
	require.NoError(t, db.Model(apps["inactive-a"]).Update("is_active", false).Error)

	appIDs := func(ns string) []uint32 {
		snapshot, err := server.getConfigurationSnapshot(ns)
		require.NoError(t, err)
		var ids []uint32
		for _, tok := range snapshot.AccessTokens {
			ids = append(ids, tok.AppId)
		}
		return ids
	}
	id := func(name string) uint32 { return uint32(apps[name].ID) }
	assert.ElementsMatch(t, []uint32{id("global"), id("team-a")}, appIDs("team-a"))
	assert.ElementsMatch(t, []uint32{id("global"), id("team-b")}, appIDs("team-b"))
	assert.ElementsMatch(t, []uint32{id("global")}, appIDs(""))
	assert.ElementsMatch(t, []uint32{id("global")}, appIDs("team-c"))
}
