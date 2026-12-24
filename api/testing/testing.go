package testing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/stretchr/testify/assert"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func SetupTestDB(t *testing.T) *gorm.DB {
	// Clear signup domain filter for tests (allows any email domain)
	config.Get("").FilterSignupDomains = nil

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	assert.NoError(t, err, "Failed to open database")

	// One connection. Every pooled connection to ":memory:" is a separate,
	// empty database: a background goroutine writing while a request holds
	// the connection (the ENT audit writer, the chat v2 title and turn
	// writes while a stream is still open) made the pool open a second one,
	// and that query and later requests failed with "no such table".
	sqlDB, err := db.DB()
	assert.NoError(t, err, "Failed to get database handle")
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)
	studiodb.CloseAfter(t, db)

	// Studio's schema, copied from a template migrated once per test binary
	// (models.InitModels on every test's database cost ~300 ms under -race).
	err = studiodb.Migrate(db)
	assert.NoError(t, err, "Failed to init models")

	// Before NewAPI starts goroutines on db (the ENT audit writer), as
	// studio.New does: a test that sets an event bus later would register
	// these callbacks while they run statements.
	assert.NoError(t, services.WatchEntitlementChanges(db), "Failed to watch the entitlement tables")

	return db
}

func SetupTestService(db *gorm.DB) *services.Service {
	notificationService := services.NewTestNotificationService(db)
	
	// Initialize hub-and-spoke services
	edgeService := services.NewEdgeService(db)
	namespaceService := services.NewNamespaceService(db, edgeService)
	// Pushes are recorded and reported; with no control server nothing
	// delivers them (tests that need delivery run grpc's push tests).
	namespaceService.SetPushes(pushes.New(db, "test-node", nil, pushes.Options{}))
	pluginService := services.NewPluginService(db)
	
	svc := &services.Service{
		DB:                  db,
		NotificationService: notificationService,
		EdgeService:         edgeService,
		NamespaceService:    namespaceService,
		PluginService:       pluginService,
		SyncStatusService:   services.NewSyncStatusService(db),
		// Enterprise builds get the real service (factory registered via init), CE the stub.
		GovernedMetadataService: governed_metadata.NewService(db, governed_metadata.Deps{}),
		RBAC:                    rbac.NewService(db),
		GroupAccessService:      group_access.NewService(db),
	}
	// Budget and team budget services, wired together as in production.
	svc.InitBudgets(notificationService)
	return svc
}

func SetupTestNotificationService(db *gorm.DB) *services.NotificationService {
	return services.NewTestNotificationService(db)
}

func SetupTestAuthService(db *gorm.DB, service *services.Service) *auth.AuthService {
	config := SetupTestAuthConfig(db, service)
	notificationService := SetupTestNotificationService(db)
	return auth.NewAuthService(config, nil, service, notificationService)
}

func SetupTestAuthConfig(db *gorm.DB, service *services.Service) *auth.Config {
	return &auth.Config{
		DB:                  db,
		Service:             service,
		CookieName:          "session",
		CookieSecure:        false, // Allow cookies over HTTP in tests
		CookieHTTPOnly:      true,
		CookieSameSite:      http.SameSiteLaxMode, // Less restrictive for tests
		ResetTokenExpiry:    3600,
		FrontendURL:         "http://example.com",
		RegistrationAllowed: true,
		AdminEmail:          "admin@example.com",
		TestMode:            true,
		SyncAPIKeyTouch:     true, // no background writers against the shared test DB
	}
}

// SetupTestLicenser is deprecated - licensing has been removed
// This function is kept for backward compatibility but does nothing
func SetupTestLicenser() interface{} {
	return nil
}

func PerformRequest(r http.Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	var reqBody []byte
	if body != nil {
		reqBody, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, path, bytes.NewBuffer(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// PerformAuthRequest performs an HTTP request with authentication token
func PerformAuthRequest(r http.Handler, method, path string, body interface{}, token string) *httptest.ResponseRecorder {
	var reqBody []byte
	if body != nil {
		reqBody, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, path, bytes.NewBuffer(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// ParseID converts a string ID to an integer. In tests, we often get string IDs
// from API responses but need to convert them to integers for database operations.
func ParseID(id string) int {
	i, err := strconv.Atoi(id)
	if err != nil {
		panic(err)
	}
	return i
}
