package api

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Canary values that must never reach the plugin adapter's logs (TAS-67).
const (
	canaryCredential = "CANARY-CRED-9d41c7"
	canaryHeaderName = "X-Canary-Hdr-Name"
	canaryHeaderVal  = "CANARY-HDR-VAL-52be"
	canaryReqBody    = "CANARY-REQ-BODY-a83f"
	canaryRespBody   = "CANARY-RESP-BODY-61d0"
	canaryClaim      = "CANARY-CLAIM-0c7e"
)

// canaries also holds the base64 form of the bodies: zerolog's Interface()
// marshals a []byte body as base64, so a plain-text check alone would miss it.
var canaries = []string{
	canaryCredential, canaryHeaderName, canaryHeaderVal, canaryReqBody, canaryRespBody, canaryClaim,
	base64.StdEncoding.EncodeToString([]byte(canaryReqBody)),
	base64.StdEncoding.EncodeToString([]byte(canaryRespBody)),
}

// captureDebugLogs swaps the global logger for a debug-level buffer logger and
// restores it when the test ends. Not safe with t.Parallel.
func captureDebugLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	prevLogger, prevLevel := log.Logger, zerolog.GlobalLevel()
	log.Logger = zerolog.New(buf).Level(zerolog.DebugLevel)
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	t.Cleanup(func() {
		log.Logger = prevLogger
		zerolog.SetGlobalLevel(prevLevel)
	})
	return buf
}

func canaryHeaders() map[string]string {
	return map[string]string{canaryHeaderName: canaryHeaderVal, "Authorization": "Bearer " + canaryCredential}
}

func canaryRequestMap() map[string]interface{} {
	return map[string]interface{}{
		"method":  "POST",
		"path":    "/llm/rest/canary/v1/chat/completions",
		"headers": canaryHeaders(),
		"body":    []byte(canaryReqBody),
		"context": map[string]interface{}{"request_id": "req-123"},
	}
}

func canaryPluginRequest() *interfaces.PluginRequest {
	return &interfaces.PluginRequest{
		Method:  "POST",
		Path:    "/llm/rest/canary/v1/chat/completions",
		Headers: canaryHeaders(),
		Body:    []byte(canaryReqBody),
		Context: &interfaces.PluginContext{RequestID: "req-123"},
	}
}

func TestConvertMapToPluginRequest_LogsMetadataOnly(t *testing.T) {
	reqBodyLen := `"body_len":` + strconv.Itoa(len(canaryReqBody))
	respBodyLen := `"body_len":` + strconv.Itoa(len(canaryRespBody))

	cases := []struct {
		name     string
		hookType string
		input    interface{}
		want     []string
	}{
		{
			name:     "pre_auth map",
			hookType: "pre_auth",
			input:    canaryRequestMap(),
			want:     []string{`"hook_type":"pre_auth"`, reqBodyLen, `"header_count":2`, `"request_id":"req-123"`, `"method":"POST"`},
		},
		{
			name:     "pre_auth typed",
			hookType: "pre_auth",
			input:    canaryPluginRequest(),
			want:     []string{`"hook_type":"pre_auth"`, reqBodyLen, `"header_count":2`, `"request_id":"req-123"`},
		},
		{
			name:     "post_auth map",
			hookType: "post_auth",
			input: map[string]interface{}{
				"user_id":       "user-1",
				"app_id":        "7",
				"authenticated": true,
				"auth_claims":   map[string]string{"sub": canaryClaim},
				"request":       canaryRequestMap(),
			},
			want: []string{`"hook_type":"post_auth"`, reqBodyLen, `"header_count":2`, `"authenticated":true`},
		},
		{
			name:     "post_auth typed",
			hookType: "post_auth",
			input: &interfaces.EnrichedRequest{
				PluginRequest: canaryPluginRequest(),
				AuthClaims:    map[string]string{"sub": canaryClaim},
				Authenticated: true,
			},
			want: []string{`"hook_type":"post_auth"`, reqBodyLen, `"authenticated":true`},
		},
		{
			name:     "post_auth body of the wrong type",
			hookType: "post_auth",
			input: map[string]interface{}{
				"request": map[string]interface{}{
					"method":  "POST",
					"headers": canaryHeaders(),
					"body":    canaryReqBody, // string, not []byte
				},
			},
			want: []string{`"level":"error"`, `"body_type":"string"`, `"hook_type":"post_auth"`, `"body_len":0`},
		},
		{
			name:     "auth map",
			hookType: "auth",
			input: map[string]interface{}{
				"credential": canaryCredential,
				"auth_type":  "bearer",
				"request":    canaryRequestMap(),
			},
			want: []string{`"hook_type":"auth"`, `"has_credential":true`, `"auth_type":"bearer"`, reqBodyLen},
		},
		{
			name:     "auth typed",
			hookType: "auth",
			input: &interfaces.AuthRequest{
				Credential: canaryCredential,
				AuthType:   "bearer",
				Request:    canaryPluginRequest(),
			},
			want: []string{`"hook_type":"auth"`, `"has_credential":true`, reqBodyLen},
		},
		{
			name:     "on_response map",
			hookType: "on_response",
			input: map[string]interface{}{
				"request_id":  "req-123",
				"status_code": 200,
				"headers":     canaryHeaders(),
				"body":        []byte(canaryRespBody),
			},
			want: []string{`"hook_type":"on_response"`, respBodyLen, `"status_code":200`, `"request_id":"req-123"`},
		},
		{
			name:     "on_response typed",
			hookType: "on_response",
			input: &interfaces.ResponseData{
				RequestID:  "req-123",
				StatusCode: 200,
				Headers:    canaryHeaders(),
				Body:       []byte(canaryRespBody),
			},
			want: []string{`"hook_type":"on_response"`, respBodyLen, `"header_count":2`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureDebugLogs(t)

			if got, err := convertMapToPluginRequest(tc.input, tc.hookType); err != nil || got == nil {
				t.Fatalf("convertMapToPluginRequest = %v, %v", got, err)
			}

			out := buf.String()
			for _, c := range canaries {
				if strings.Contains(out, c) {
					t.Errorf("log output contains canary %q:\n%s", c, out)
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("log output is missing %s:\n%s", w, out)
				}
			}
		})
	}
}
