//go:build !enterprise

package studio

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/services/licensing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// readerService stands in for the Enterprise agent tracing service: like it,
// it builds its core_metrics reader in Start.
type readerService struct {
	agenttracing.Service // queries are not called here
	reader               sdkmetric.Reader
	started, stopped     bool
	studio               *Studio
}

func (s *readerService) Start(context.Context) error {
	s.started = true
	s.reader = sdkmetric.NewManualReader()
	return nil
}
func (s *readerService) Stop()                       { s.stopped = true }
func (s *readerService) Running() bool               { return s.started && !s.stopped }
func (s *readerService) IsEnterpriseAvailable() bool { return true }
func (s *readerService) CoreMetricReaders() []sdkmetric.Reader {
	if s.reader == nil {
		return nil
	}
	return []sdkmetric.Reader{s.reader}
}

// validLicense is a licensing service whose license validates.
type validLicense struct{ refusedLicense }

func (validLicense) Start() error      { return nil }
func (validLicense) Revalidate() error { return nil }
func (validLicense) IsValid() bool     { return true }

// New sets up metrics after the agent tracing service started, so the
// readers its Start built (exporters-file entries with core_metrics: true)
// are on the core MeterProvider: the core instruments reach them, and Stop
// shuts them down. A reorder of New that set up metrics first would leave
// them out and fail here.
func TestCoreMetricReadersJoinTheCoreProvider(t *testing.T) {
	svc := startWithReaderService(t, nil)
	s := svc.studio

	metrics.RecordRequest(context.Background(), "app", "openai", "gpt-4o", 200)
	var rm metricdata.ResourceMetrics
	require.NoError(t, svc.reader.Collect(context.Background(), &rm), "the reader is registered on the core provider")
	var names []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names = append(names, m.Name)
		}
	}
	assert.Contains(t, names, "aistudio_llm_requests_total")

	stopStudio(t, s)
	err := svc.reader.Collect(context.Background(), &rm)
	assert.True(t, errors.Is(err, sdkmetric.ErrReaderShutdown), "Stop shut the reader down through the core provider, got %v", err)
}

// With a host's own MeterProvider the core_metrics readers are not used, so
// New shuts them down at once instead of leaving them running unregistered.
func TestCoreMetricReadersShutWithAHostMeterProvider(t *testing.T) {
	svc := startWithReaderService(t, sdkmetric.NewMeterProvider())
	defer stopStudio(t, svc.studio)
	var rm metricdata.ResourceMetrics
	err := svc.reader.Collect(context.Background(), &rm)
	assert.True(t, errors.Is(err, sdkmetric.ErrReaderShutdown), "got %v", err)
}

// startWithReaderService starts a Studio whose agent tracing service builds
// a core_metrics reader in Start, with the host MeterProvider mp (nil: none).
func startWithReaderService(t *testing.T, mp *sdkmetric.MeterProvider) *readerService {
	t.Helper()
	prevLicense := newLicensingService
	t.Cleanup(func() {
		newLicensingService = prevLicense
		agenttracing.RegisterEnterpriseFactory(nil) // Community build: none registered
		metrics.Init()
	})
	newLicensingService = func(licensing.Config, *gorm.DB) licensing.Service { return validLicense{} }
	svc := &readerService{}
	agenttracing.RegisterEnterpriseFactory(func(agenttracing.Deps) agenttracing.Service { return svc })
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")

	opts := newTestOptions(t)
	opts.Config.AgentTracing.Enabled = true
	if mp != nil {
		opts.MeterProvider = mp
	}
	s, err := New(opts)
	require.NoError(t, err)
	require.True(t, svc.started, "the agent tracing service started")
	require.NotNil(t, svc.reader)
	svc.studio = s
	return svc
}
