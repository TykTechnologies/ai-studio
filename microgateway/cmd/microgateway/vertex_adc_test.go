package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	vertexVendor "github.com/TykTechnologies/midsommar/v2/vendors/vertex"
	"github.com/rs/zerolog"
)

// The edge reads the host-credential opt-in through the same vendor code,
// under the same variable name, as AI Studio.
func TestVertexADCSettingSharedWithStudio(t *testing.T) {
	if vertexVendor.ADCSetting != "AI_STUDIO_VERTEX_ADC" {
		t.Fatalf("setting renamed to %q: update the edge docs", vertexVendor.ADCSetting)
	}
	t.Setenv(vertexVendor.ADCSetting, "true")
	if !vertexVendor.ADCEnabled() {
		t.Fatal("AI_STUDIO_VERTEX_ADC=true not seen on the edge")
	}
	t.Setenv(vertexVendor.ADCSetting, "")
	if vertexVendor.ADCEnabled() {
		t.Fatal("ADC must be off by default")
	}
}

// The startup line for AI_STUDIO_VERTEX_ADC is visible at the default level
// in every state (TAS-60: "disabled" was logged at debug), and carries only
// the state, never credential material.
func TestLogADCState_Levels(t *testing.T) {
	for _, tc := range []struct {
		name, level string
		st          vertexVendor.ADCState
	}{
		{"disabled", "info", vertexVendor.ADCState{}},
		{"enabled resolved", "info", vertexVendor.ADCState{Enabled: true, Resolved: true, Source: "service_account"}},
		{"enabled unresolved", "warn", vertexVendor.ADCState{Enabled: true, Error: "no usable host Google credentials"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logADCState(zerolog.New(&buf).Level(zerolog.TraceLevel), tc.st)
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			if len(lines) != 1 {
				t.Fatalf("want one startup line, got %q", buf.String())
			}
			var entry map[string]any
			if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{
				"level": tc.level, "message": "Vertex host credentials", "setting": vertexVendor.ADCSetting,
				"enabled": tc.st.Enabled, "resolved": tc.st.Resolved, "source": tc.st.Source, "error": tc.st.Error,
			}
			if !reflect.DeepEqual(entry, want) {
				t.Fatalf("got %v, want %v", entry, want)
			}
		})
	}
}
