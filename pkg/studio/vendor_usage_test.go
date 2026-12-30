package studio

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A running Studio runs the vendor usage connectors. This one names a vendor
// that no release has, so nothing is sent.
func TestStudioRunsTheVendorUsageImport(t *testing.T) {
	prev := newLicensingService
	t.Cleanup(func() { newLicensingService = prev })
	newLicensingService = func(licensing.Config, *gorm.DB) licensing.Service {
		return anyLicense{}
	}
	opts := newTestOptions(t)
	require.NoError(t, models.InitModels(opts.DB))
	c := models.VendorConnector{Vendor: "none", Name: "None", APIKeyEncrypted: "$ENC/not-a-key"}
	require.NoError(t, opts.DB.Create(&c).Error)
	// ran runs on a goroutine of assert.Eventually, so it must not stop the
	// test.
	ran := func() bool {
		var now models.VendorConnector
		return opts.DB.Take(&now, c.ID).Error == nil && now.LastRunAt != nil && now.LastError != ""
	}
	s, err := New(opts)
	require.NoError(t, err)
	defer stopStudio(t, s)
	if !config.IsEnterprise() {
		time.Sleep(200 * time.Millisecond)
		assert.False(t, ran(), "Community Edition has no connectors")
		return
	}
	assert.Eventually(t, ran, 15*time.Second, 50*time.Millisecond)
}
