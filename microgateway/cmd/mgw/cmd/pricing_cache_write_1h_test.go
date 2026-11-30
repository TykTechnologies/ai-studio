package cmd

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/api/handlers"
	"github.com/TykTechnologies/midsommar/microgateway/internal/cli"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// mgw pricing create and update set the 1 hour cache write price, per
// million on the command line and per token in the edge's price table, and
// an update that leaves the flag out keeps it (TAS-47).
func TestPricingCLI_CacheWrite1hPrice(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	repo := database.NewRepository(db)
	container := &services.ServiceContainer{Management: services.NewManagementService(db, repo, services.NewCryptoService("12345678901234567890123456789012"))}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.POST("/api/v1/pricing", handlers.CreateModelPrice(container))
	router.PUT("/api/v1/pricing/:id", handlers.UpdateModelPrice(container))
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	require.NoError(t, cli.Initialize(srv.URL, "token", "json", false))

	require.NoError(t, pricingCreateCmd.ParseFlags([]string{"--vendor", "anthropic", "--model", "claude-sonnet-5", "--input-price", "3",
		"--output-price", "15", "--cache-write-price", "3.75", "--cache-write-1h-price", "6"}))
	require.NoError(t, pricingCreateCmd.RunE(pricingCreateCmd, nil))
	var price database.ModelPrice
	require.NoError(t, db.First(&price).Error)
	assert.InDelta(t, 6e-6, price.CacheWrite1hPT, 1e-18)
	assert.InDelta(t, 3.75e-6, price.CacheWritePT, 1e-18)

	require.NoError(t, pricingUpdateCmd.ParseFlags([]string{"--output-price", "16"}))
	require.NoError(t, pricingUpdateCmd.RunE(pricingUpdateCmd, []string{"1"}))
	require.NoError(t, db.First(&price).Error)
	assert.InDelta(t, 6e-6, price.CacheWrite1hPT, 1e-18, "an update without the flag keeps it")

	require.NoError(t, pricingUpdateCmd.ParseFlags([]string{"--cache-write-1h-price", "7.5"}))
	require.NoError(t, pricingUpdateCmd.RunE(pricingUpdateCmd, []string{"1"}))
	require.NoError(t, db.First(&price).Error)
	assert.InDelta(t, 7.5e-6, price.CacheWrite1hPT, 1e-18)
}
