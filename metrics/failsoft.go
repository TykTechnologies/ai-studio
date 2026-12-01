package metrics

import (
	"github.com/rs/zerolog/log"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// failSoftMeter wraps the meter Studio's instruments are created on so that an
// instrument that cannot be created never stops the process: the error is
// logged as a warning and the instrument is a no-op, so every Record* stays
// safe and the other instruments keep recording. Its methods never return an
// error, which is why the init* helpers take it instead of a plain Meter.
type failSoftMeter struct {
	otelmetric.Meter
}

// instrumentOrNoop returns inst, or fallback (a no-op instrument) with a
// warning when creating inst failed. Any error counts, including the SDK's
// name-validation error, which comes with a working instrument: that
// instrument is dropped too.
func instrumentOrNoop[T any](name string, inst T, err error, fallback T) T {
	if err == nil {
		return inst
	}
	log.Warn().Err(err).Str("instrument", name).Msg("metrics: instrument not created; it records nothing")
	return fallback
}

func (m failSoftMeter) Int64Counter(name string, opts ...otelmetric.Int64CounterOption) (otelmetric.Int64Counter, error) {
	i, err := m.Meter.Int64Counter(name, opts...)
	return instrumentOrNoop[otelmetric.Int64Counter](name, i, err, noop.Int64Counter{}), nil
}

func (m failSoftMeter) Int64UpDownCounter(name string, opts ...otelmetric.Int64UpDownCounterOption) (otelmetric.Int64UpDownCounter, error) {
	i, err := m.Meter.Int64UpDownCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Int64UpDownCounter](name, i, err, noop.Int64UpDownCounter{}), nil
}

func (m failSoftMeter) Int64Histogram(name string, opts ...otelmetric.Int64HistogramOption) (otelmetric.Int64Histogram, error) {
	i, err := m.Meter.Int64Histogram(name, opts...)
	return instrumentOrNoop[otelmetric.Int64Histogram](name, i, err, noop.Int64Histogram{}), nil
}

func (m failSoftMeter) Int64Gauge(name string, opts ...otelmetric.Int64GaugeOption) (otelmetric.Int64Gauge, error) {
	i, err := m.Meter.Int64Gauge(name, opts...)
	return instrumentOrNoop[otelmetric.Int64Gauge](name, i, err, noop.Int64Gauge{}), nil
}

func (m failSoftMeter) Int64ObservableCounter(name string, opts ...otelmetric.Int64ObservableCounterOption) (otelmetric.Int64ObservableCounter, error) {
	i, err := m.Meter.Int64ObservableCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Int64ObservableCounter](name, i, err, noop.Int64ObservableCounter{}), nil
}

func (m failSoftMeter) Int64ObservableUpDownCounter(name string, opts ...otelmetric.Int64ObservableUpDownCounterOption) (otelmetric.Int64ObservableUpDownCounter, error) {
	i, err := m.Meter.Int64ObservableUpDownCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Int64ObservableUpDownCounter](name, i, err, noop.Int64ObservableUpDownCounter{}), nil
}

func (m failSoftMeter) Int64ObservableGauge(name string, opts ...otelmetric.Int64ObservableGaugeOption) (otelmetric.Int64ObservableGauge, error) {
	i, err := m.Meter.Int64ObservableGauge(name, opts...)
	return instrumentOrNoop[otelmetric.Int64ObservableGauge](name, i, err, noop.Int64ObservableGauge{}), nil
}

func (m failSoftMeter) Float64Counter(name string, opts ...otelmetric.Float64CounterOption) (otelmetric.Float64Counter, error) {
	i, err := m.Meter.Float64Counter(name, opts...)
	return instrumentOrNoop[otelmetric.Float64Counter](name, i, err, noop.Float64Counter{}), nil
}

func (m failSoftMeter) Float64UpDownCounter(name string, opts ...otelmetric.Float64UpDownCounterOption) (otelmetric.Float64UpDownCounter, error) {
	i, err := m.Meter.Float64UpDownCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Float64UpDownCounter](name, i, err, noop.Float64UpDownCounter{}), nil
}

func (m failSoftMeter) Float64Histogram(name string, opts ...otelmetric.Float64HistogramOption) (otelmetric.Float64Histogram, error) {
	i, err := m.Meter.Float64Histogram(name, opts...)
	return instrumentOrNoop[otelmetric.Float64Histogram](name, i, err, noop.Float64Histogram{}), nil
}

func (m failSoftMeter) Float64Gauge(name string, opts ...otelmetric.Float64GaugeOption) (otelmetric.Float64Gauge, error) {
	i, err := m.Meter.Float64Gauge(name, opts...)
	return instrumentOrNoop[otelmetric.Float64Gauge](name, i, err, noop.Float64Gauge{}), nil
}

func (m failSoftMeter) Float64ObservableCounter(name string, opts ...otelmetric.Float64ObservableCounterOption) (otelmetric.Float64ObservableCounter, error) {
	i, err := m.Meter.Float64ObservableCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Float64ObservableCounter](name, i, err, noop.Float64ObservableCounter{}), nil
}

func (m failSoftMeter) Float64ObservableUpDownCounter(name string, opts ...otelmetric.Float64ObservableUpDownCounterOption) (otelmetric.Float64ObservableUpDownCounter, error) {
	i, err := m.Meter.Float64ObservableUpDownCounter(name, opts...)
	return instrumentOrNoop[otelmetric.Float64ObservableUpDownCounter](name, i, err, noop.Float64ObservableUpDownCounter{}), nil
}

func (m failSoftMeter) Float64ObservableGauge(name string, opts ...otelmetric.Float64ObservableGaugeOption) (otelmetric.Float64ObservableGauge, error) {
	i, err := m.Meter.Float64ObservableGauge(name, opts...)
	return instrumentOrNoop[otelmetric.Float64ObservableGauge](name, i, err, noop.Float64ObservableGauge{}), nil
}
