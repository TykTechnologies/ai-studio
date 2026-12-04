package metrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

// Native token auth (TAS-51): requests a token was refused for.
var tokenAuthRefusalsTotal otelmetric.Int64Counter

func initTokenAuth(meter failSoftMeter) {
	tokenAuthRefusalsTotal, _ = meter.Int64Counter("aistudio_token_auth_refusals_total",
		otelmetric.WithDescription("Requests native token auth refused, by reason (expired, unknown_client, ...) and issuer slug (empty when no issuer matched)"),
	)
}

// RecordTokenAuthRefusal counts one request refused by native token auth.
func RecordTokenAuthRefusal(ctx context.Context, reason, issuer string) {
	if !initialized.Load() {
		return
	}
	tokenAuthRefusalsTotal.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("reason", reason),
		attribute.String("issuer", issuer),
	))
}
