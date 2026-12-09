package studio

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The example plugin examples/plugins/studio/cost-anomaly-subscriber,
// loaded the way Studio loads any plugin, receives cost.anomaly.opened for
// an anomaly the lifecycle opens and stores its summary in plugin KV
// (TAS-64 AC6). CI runs it in CE and, with -tags enterprise, in ENT.
func TestSpendAnomalyExamplePluginSubscriber(t *testing.T) {
	bin := buildExamplePlugin(t, "studio/cost-anomaly-subscriber/server")
	t.Setenv("AI_STUDIO_PLUGIN_ALLOWED_DIRS", filepath.Dir(bin))

	// Studio's wiring (wireEventBus) without New, which an Enterprise
	// build refuses to run without a license.
	db := pgtest.OpenSQLite(t)
	service := services.NewService(db)
	manager := service.AIStudioPluginManager
	require.NotNil(t, manager)
	defer manager.Shutdown()
	bus := eventbridge.NewBus()
	manager.SetEventBus(bus, "node-1")
	a := startSpendAnomalies(config.SpendAnomaliesConfig{Enabled: true}, db, bus, "node-1", spendAnomalySubscribers{})
	require.NotNil(t, a)
	defer a.stop()

	plugin := models.Plugin{
		Name: "Cost Anomaly Subscriber", Command: bin,
		HookType: models.HookTypeStudioUI, HookTypes: []string{models.HookTypeStudioUI}, IsActive: true,
		ServiceAccessAuthorized: true, ServiceScopes: []string{models.ServiceScopeKVReadWrite},
	}
	require.NoError(t, db.Create(&plugin).Error)
	_, err := manager.LoadPlugin(plugin.ID)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return manager.GetEventServer().GetActiveSubscriptionCount() > 0 },
		30*time.Second, 50*time.Millisecond, "the plugin did not subscribe")

	require.NoError(t, a.store.Apply(context.Background(), oneBreach(5)))
	var row models.SpendAnomalyOutbox
	require.NoError(t, db.Where("topic = ?", "cost.anomaly.opened").Take(&row).Error)

	kv := services.NewPluginKVService(db)
	var value []byte
	require.Eventually(t, func() bool {
		value, err = kv.ReadKV(plugin.ID, "anomaly/"+row.EventID)
		return err == nil
	}, 30*time.Second, 50*time.Millisecond, "the plugin did not store the anomaly")

	var got struct {
		AnomalyID uint    `json:"anomaly_id"`
		Scope     string  `json:"scope"`
		Metric    string  `json:"metric"`
		Actual    float64 `json:"actual"`
		Severity  string  `json:"severity"`
	}
	require.NoError(t, json.Unmarshal(value, &got))
	var sent struct {
		Actual float64 `json:"actual"`
	}
	require.NoError(t, json.Unmarshal([]byte(row.Payload), &sent))
	assert.Equal(t, row.AnomalyID, got.AnomalyID)
	assert.Equal(t, "cost", got.Metric)
	assert.Equal(t, sent.Actual, got.Actual)
	assert.Equal(t, "high", got.Severity)
}

// buildExamplePlugin builds the plugin module at examples/plugins/<dir> (its
// own go.mod, replacing this module with the checkout) and returns the
// binary's path.
func buildExamplePlugin(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), filepath.Base(filepath.Dir(dir)))
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = filepath.Join("..", "..", "examples", "plugins", dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0")
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, string(b))
	return out
}
