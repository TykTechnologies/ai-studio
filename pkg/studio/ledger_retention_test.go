package studio

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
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
		started := time.Now().UTC()
		// partitions are those of both tables from the day before now to 7
		// days after it.
		partitions := func(now time.Time) (out []string) {
			for _, table := range []string{"ledger_blocks", "ledger_calls"} {
				for d := -1; d <= 7; d++ {
					out = append(out, table+"_p"+now.AddDate(0, 0, d).Format("20060102"))
				}
			}
			return out
		}
		// done runs on a goroutine of assert.Eventually, so it must not stop
		// the test.
		done := func() bool {
			if postgres {
				var have []string
				err := opts.DB.Raw(`SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
					WHERE i.inhparent IN (to_regclass('ledger_calls'), to_regclass('ledger_blocks')) ORDER BY c.relname`).Scan(&have).Error
				// The day can change while Studio starts.
				return err == nil && (slices.Equal(have, partitions(started)) || slices.Equal(have, partitions(time.Now().UTC())))
			}
			var calls, blocks int64
			err := errors.Join(opts.DB.Model(&models.LedgerCall{}).Count(&calls).Error, opts.DB.Model(&models.LedgerBlock{}).Count(&blocks).Error)
			return err == nil && calls == 0 && blocks == 0
		}
		if !postgres {
			id, at := []byte("0123456789abcdef"), started.AddDate(0, 0, -9)
			refused, why, err := models.StoreLedgerCalls(opts.DB, []*models.LedgerCallRows{{
				Call: &models.LedgerCall{CallID: id, CalledAt: at, RequestID: "r", SessionID: "s", Vendor: "v", Model: "m", WireFormat: "f",
					StaticCallID: id, StaticSet: id, StaticDigest: id, ChainHash: id, SettingsDigest: id},
				Blocks: []*models.LedgerBlock{{CallID: id, CalledAt: at, Fingerprint: id, ChainHash: id}},
			}})
			require.NoError(t, err)
			require.Zero(t, refused, "%v", why)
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

// A full Studio and a headless control plane request the ledger's rollups of the
// records they store.
func TestLedgerRollupsAreRequested_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("Community Edition has no ledger")
	}
	prev := newLicensingService
	t.Cleanup(func() { newLicensingService = prev })
	newLicensingService = func(licensing.Config, *gorm.DB) licensing.Service {
		return anyLicense{}
	}
	forEachStudioDatabase(t, func(t *testing.T, opts Options) {
		s, err := New(opts)
		require.NoError(t, err)
		func() {
			defer stopStudio(t, s)
			requireLedgerRollRequest(t, opts.DB, "studio")
		}()
		if opts.DB.Dialector.Name() != "postgres" {
			return
		}
		conf := *opts.Config
		conf.GatewayMode, conf.GRPCTLSEnabled = "control", false
		conf.MicrogatewayEncryptionKey = "0123456789abcdef0123456789abcdef"
		conf.GRPCAuthToken = "a-token-for-the-edges-of-this-test"
		c, err := NewControlPlane(ControlPlaneOptions{Config: &conf, DB: opts.DB, Version: "test"})
		require.NoError(t, err)
		defer func() { assert.NoError(t, c.Stop(context.Background())) }()
		requireLedgerRollRequest(t, opts.DB, "headless")
	})
}

// requireLedgerRollRequest checks that this process's analytics request the
// rollups of a stored record.
func requireLedgerRollRequest(t *testing.T, db *gorm.DB, session string) {
	t.Helper()
	require.NoError(t, db.Save(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 1}).Error)
	analytics.RecordChatRecord(context.Background(), &models.LLMChatRecord{AppID: 1, Name: "m", TimeStamp: time.Now(),
		AnalyticsIdentity: models.AnalyticsIdentity{SessionID: session}})
	require.Eventually(t, func() bool {
		var n int64
		return db.Model(&models.LedgerRollRequest{}).Where("session_id = ?", session).Count(&n).Error == nil && n == 1
	}, 10*time.Second, 50*time.Millisecond)
}
