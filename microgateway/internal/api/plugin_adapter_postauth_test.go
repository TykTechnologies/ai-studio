package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
)

// chainRecorder is a plugin manager that records whether a chain ran.
type chainRecorder struct {
	pluginManagerFull // other methods are not called here
	called            bool
}

func (c *chainRecorder) ExecutePluginChain(uint, interfaces.HookType, interface{}, *interfaces.PluginContext) (interface{}, error) {
	c.called = true
	return nil, nil
}

// A post-auth input without the nested request map makes the adapter return
// an error, without running the plugin chain, instead of log.Fatal exiting the
// gateway; the error line carries no input values.
func TestPostAuthInputWithoutNestedRequestFailsTheRequest(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"missing":    {"user_id": "user-1", "auth_claims": map[string]string{"sub": canaryClaim}},
		"wrong type": {"request": "CANARY-REQUEST-VALUE " + canaryCredential},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			buf := captureDebugLogs(t)

			got, err := convertMapToPluginRequest(input, "post_auth")
			if !errors.Is(err, errPostAuthNoRequest) || got != nil {
				t.Fatalf("convertMapToPluginRequest = %v, %v; want nil, errPostAuthNoRequest", got, err)
			}

			mgr := &chainRecorder{}
			adapter := &PluginManagerAdapter{manager: mgr}
			if _, err := adapter.ExecutePluginChain(1, "post_auth", input, nil); !errors.Is(err, errPostAuthNoRequest) {
				t.Fatalf("ExecutePluginChain error = %v, want errPostAuthNoRequest", err)
			}
			if mgr.called {
				t.Error("the plugin chain ran on a malformed input")
			}

			out := buf.String()
			if !strings.Contains(out, `"level":"error"`) || !strings.Contains(out, `"request_type"`) || !strings.Contains(out, `"hook_type":"post_auth"`) {
				t.Errorf("no metadata error line for the malformed input:\n%s", out)
			}
			if strings.Contains(out, "CANARY") {
				t.Errorf("the error line carries input values:\n%s", out)
			}
		})
	}
}
