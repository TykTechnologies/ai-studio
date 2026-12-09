//go:build !enterprise

package services

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/marketplace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Community Edition does not verify plugin signatures, so a marketplace
// entry the index does not pin to a digest is not installed, and an entry
// that is pinned installs as an @digest command.
func TestInstallFromMarketplace_CERequiresDigest(t *testing.T) {
	ms, db := setupMarketplaceTest(t)
	require.NoError(t, db.Create(&models.MarketplacePlugin{
		PluginID: "com.tyk.tagged", Version: "1.0.0", Name: "Tagged", Category: "agents", Publisher: "tyk-official",
		OCIRegistry: "ghcr.io", OCIRepository: "tyk/tagged", OCITag: "1.0.0", PrimaryHook: "post_auth",
	}).Error)
	require.NoError(t, db.Create(&models.MarketplacePlugin{
		PluginID: "com.tyk.pinned", Version: "1.0.0", Name: "Pinned", Category: "agents", Publisher: "tyk-official",
		OCIRegistry: "ghcr.io", OCIRepository: "tyk/pinned", OCITag: "1.0.0", OCIDigest: "sha256:pinned123", PrimaryHook: "post_auth",
	}).Error)

	_, err := ms.InstallFromMarketplace(context.Background(), &marketplace.InstallRequest{PluginID: "com.tyk.tagged", Version: "1.0.0"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has no OCI digest")
	var count int64
	db.Model(&models.Plugin{}).Count(&count)
	assert.Zero(t, count, "no plugin row is created")

	resp, err := ms.InstallFromMarketplace(context.Background(), &marketplace.InstallRequest{PluginID: "com.tyk.pinned", Version: "1.0.0"})
	require.NoError(t, err)
	var plugin models.Plugin
	require.NoError(t, db.First(&plugin, resp.PluginID).Error)
	assert.Equal(t, "oci://ghcr.io/tyk/pinned@sha256:pinned123", plugin.Command)
}
