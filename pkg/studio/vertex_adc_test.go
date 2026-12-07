package studio

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	vertexVendor "github.com/TykTechnologies/midsommar/v2/vendors/vertex"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The startup line for AI_STUDIO_VERTEX_ADC is visible at the default level
// in every state (TAS-60: "disabled" was logged at debug), and carries only
// the state, never credential material.
func TestLogADCState_Levels(t *testing.T) {
	for _, tc := range []struct {
		name, level, msg string
		st               vertexVendor.ADCState
	}{
		{"disabled", "info", "AI_STUDIO_VERTEX_ADC): disabled", vertexVendor.ADCState{}},
		{"enabled resolved", "info", "enabled, resolved (service_account)", vertexVendor.ADCState{Enabled: true, Resolved: true, Source: "service_account"}},
		{"enabled unresolved", "warn", "enabled, not resolved: no usable host Google credentials", vertexVendor.ADCState{Enabled: true, Error: "no usable host Google credentials"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logADCState(zerolog.New(&buf).Level(zerolog.TraceLevel), tc.st)
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			require.Len(t, lines, 1, "one startup line")
			var entry map[string]any
			require.NoError(t, json.Unmarshal([]byte(lines[0]), &entry))
			assert.Equal(t, tc.level, entry["level"])
			assert.Contains(t, entry["message"], tc.msg)
			assert.Len(t, entry, 2, "level and message only")
		})
	}
}
