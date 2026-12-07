package studio

import (
	"testing"

	"github.com/rs/zerolog"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Only a host's own tracer or meter provider leaves the OpenTelemetry error
// handler to the host. With just a host Logger, Studio exports itself and
// installs its handler, which logs through that Logger (logger.Current).
func TestHostOwnsOTel(t *testing.T) {
	l := zerolog.Nop()
	cases := map[string]struct {
		opts Options
		want bool
	}{
		"nothing":         {Options{}, false},
		"logger only":     {Options{Logger: &l}, false},
		"tracer provider": {Options{TracerProvider: sdktrace.NewTracerProvider()}, true},
		"meter provider":  {Options{MeterProvider: sdkmetric.NewMeterProvider()}, true},
	}
	for name, tc := range cases {
		if got := hostOwnsOTel(tc.opts); got != tc.want {
			t.Errorf("%s: hostOwnsOTel = %v, want %v", name, got, tc.want)
		}
	}
}
