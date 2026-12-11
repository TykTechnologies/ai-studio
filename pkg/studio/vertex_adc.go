package studio

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	vertexVendor "github.com/TykTechnologies/midsommar/v2/vendors/vertex"
	"github.com/rs/zerolog"
)

// logVertexADCState says at startup whether key-less Vertex LLMs may use the
// host's Google credentials (AI_STUDIO_VERTEX_ADC) and whether those
// resolve. It may wait on the GCP metadata server, so it runs in the
// background. Nothing logged is credential material.
func logVertexADCState() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st := vertexVendor.CheckADC(ctx)
	logADCState(logger.Log.Logger(), st)
}

// logADCState writes the startup line for st to l: info when the setting is
// off or the credentials resolve, warn when they do not.
func logADCState(l zerolog.Logger, st vertexVendor.ADCState) {
	switch {
	case !st.Enabled:
		l.Info().Msgf("Vertex host credentials (%s): disabled; key-less Vertex LLMs are refused on gateway routes", vertexVendor.ADCSetting)
	case st.Resolved:
		l.Info().Msgf("Vertex host credentials (%s): enabled, resolved (%s)", vertexVendor.ADCSetting, st.Source)
	default:
		l.Warn().Msgf("Vertex host credentials (%s): enabled, not resolved: %s", vertexVendor.ADCSetting, st.Error)
	}
}
