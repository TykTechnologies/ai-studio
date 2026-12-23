package studio

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// anyLicense lets an Enterprise build start without a license.
type anyLicense struct{}

func (anyLicense) Start() error                                 { return nil }
func (anyLicense) Revalidate() error                            { return nil }
func (anyLicense) Stop()                                        {}
func (anyLicense) IsValid() bool                                { return true }
func (anyLicense) Entitlement(string) (licensing.Feature, bool) { return licensing.Feature{}, false }
func (anyLicense) DaysLeft() int                                { return 30 }
func (anyLicense) TelemetryMiddleware() gin.HandlerFunc         { return func(*gin.Context) {} }
func (anyLicense) SendTelemetry() error                         { return nil }
func (anyLicense) GetLicenseInfo() *licensing.LicenseInfo       { return nil }

// A running Studio keeps the raw context ledger within its retention: on
// SQLite it deletes, on Postgres it makes the partitions rows go in.
func TestStudioRunsTheLedgerRetention_Postgres(t *testing.T) {
	prev := newLicensingService
	t.Cleanup(func() { newLicensingService = prev })
	newLicensingService = func(licensing.Config, *gorm.DB) licensing.Service {
		return anyLicense{}
	}
	forEachStudioDatabase(t, func(t *testing.T, opts Options) {
		require.NoError(t, models.InitModels(opts.DB))
		postgres := opts.DB.Dialector.Name() == "postgres"
		done := func() bool {
			var n int64
			if postgres {
				require.NoError(t, opts.DB.Raw("SELECT COUNT(*) FROM pg_inherits WHERE inhparent = to_regclass('ledger_calls')").Scan(&n).Error)
				return n >= 8
			}
			require.NoError(t, opts.DB.Model(&models.LedgerBlock{}).Count(&n).Error)
			return n == 0
		}
		if !postgres {
			require.NoError(t, opts.DB.Create(&models.LedgerBlock{CallID: []byte("0123456789abcdef"), CalledAt: time.Now().UTC().AddDate(0, 0, -9),
				Fingerprint: []byte("0123456789abcdef"), ChainHash: []byte("0123456789abcdef")}).Error)
		}
		s, err := New(opts)
		require.NoError(t, err)
		defer stopStudio(t, s)
		if !config.IsEnterprise() {
			time.Sleep(200 * time.Millisecond)
			assert.False(t, done(), "Community Edition has no ledger")
			return
		}
		assert.Eventually(t, done, 15*time.Second, 50*time.Millisecond)
	})
}
